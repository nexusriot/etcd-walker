package controller

import (
	"sort"
	"time"

	"github.com/nexusriot/etcd-walker/pkg/model"
)

// Expiry marks and warnings (N-12, N-24).
//
// A listing says which keys have a lease but not how long it has left, and a
// lease that is kept alive changes without any event reaching a watch. So the
// remaining time is asked for separately, off the UI goroutine, and asked for
// again when it matters: a comfortable lease only when it could have entered
// the warning window, one inside the window every leaseRecheck, so a key whose
// owner renews it stops being red. Nothing is asked for panes that show no
// leased keys, that are pinned to a past revision, or when warnings are off.

const (
	// leaseSettle delays the first question after a listing, so walking
	// through directories does not ask about each one passed.
	leaseSettle = 300 * time.Millisecond
	// leaseRecheck is how often a lease inside the window is asked about, and
	// how long a failed question waits before it is repeated.
	leaseRecheck = 10 * time.Second
	// leaseBatch is how many leases one background round asks about, and
	// leaseMax how many per pane are followed at all. Keys beyond it keep the
	// plain mark.
	leaseBatch = 50
	leaseMax   = 200
)

type expiry int

const (
	expiryNone expiry = iota // no TTL
	expirySet                // has one, not about to run out (or not known)
	expirySoon               // inside the warning window
	expiryGone               // ran out since the listing was made
)

// leaseInfo is what was last learnt about a lease.
type leaseInfo struct {
	known   bool // false: the server would not say
	gone    bool
	expires time.Time
	recheck time.Time // zero: never
}

// leaseState is owned by the UI goroutine, like liveState.
type leaseState struct {
	ttlWarn time.Duration // 0 = warnings off
	leases  map[int64]leaseInfo
	// By physical pane. leaseGen tells an answer to an outdated listing apart.
	leaseGen   [2]int
	leaseTimer [2]*time.Timer
}

// SetTTLWarning sets how close to expiry a key is highlighted; 0 turns the
// highlighting (and the requests behind it) off.
func (c *Controller) SetTTLWarning(d time.Duration) { c.ttlWarn = d }

func (c *Controller) stopLeases() {
	for p := range c.leaseTimer {
		c.leaseGen[p]++
		if t := c.leaseTimer[p]; t != nil {
			t.Stop()
		}
	}
}

// noteTTL stamps the expiry of a key whose TTL came with the read itself.
func (n *Node) noteTTL(now time.Time) {
	n.expires = time.Time{}
	if !n.node.IsDir && n.node.LeaseID == 0 && n.node.TTL > 0 {
		n.expires = now.Add(time.Duration(n.node.TTL) * time.Second)
	}
}

// noteFreshTTL records the TTL of a key that has just been read.
func (c *Controller) noteFreshTTL(entry *Node) {
	now := time.Now()
	entry.noteTTL(now)
	// TTL 0 on a leased key means the lookup failed, not that it expired.
	if n := entry.node; n.LeaseID != 0 && n.TTL > 0 && !c.atRevision() {
		c.learnLease(n.LeaseID, n.TTL, now)
	}
}

func (c *Controller) learnLease(id, ttl int64, now time.Time) {
	if c.leases == nil || len(c.leases) > 10000 {
		c.leases = map[int64]leaseInfo{}
	}
	if ttl == model.LeaseGone {
		c.leases[id] = leaseInfo{known: true, gone: true}
		return
	}
	left := time.Duration(ttl) * time.Second
	wait := left - c.ttlWarn
	if wait < leaseRecheck {
		wait = leaseRecheck
		// Do not sit on a lease that crosses into the window (or runs out)
		// before then.
		if left > c.ttlWarn {
			wait = max(left-c.ttlWarn, time.Second)
		} else if left < wait {
			wait = left + time.Second
		}
	}
	c.leases[id] = leaseInfo{known: true, expires: now.Add(left), recheck: now.Add(wait)}
}

// expiryOf classifies a row of the active pane.
func (c *Controller) expiryOf(entry *Node) expiry { return c.expiryAt(entry, c.rev, time.Now()) }

func (c *Controller) expiryAt(entry *Node, rev int64, now time.Time) expiry {
	n := entry.node
	if n.IsDir || (n.LeaseID == 0 && n.TTL <= 0) {
		return expiryNone
	}
	if rev > 0 || c.ttlWarn <= 0 {
		return expirySet // the past does not expire
	}
	expires := entry.expires
	if n.LeaseID != 0 {
		info := c.leases[n.LeaseID]
		if info.gone {
			return expiryGone
		}
		// A lease counted down to zero locally may have been renewed; only
		// the server's word makes it "expired".
		if !info.known || info.expires.Sub(now) > c.ttlWarn {
			return expirySet
		}
		return expirySoon
	}
	switch {
	case expires.IsZero() || expires.Sub(now) > c.ttlWarn:
		return expirySet
	case !expires.After(now):
		return expiryGone
	}
	return expirySoon
}

// watchLeases (re)starts the expiry checks for physical pane p. Called after
// every rebuild of its list.
func (c *Controller) watchLeases(p int) {
	c.leaseGen[p]++
	c.scheduleLeases(p, leaseSettle)
}

// scheduleLeases arms the timer for whatever pane p needs next, but no sooner
// than after wait.
func (c *Controller) scheduleLeases(p int, wait time.Duration) {
	if t := c.leaseTimer[p]; t != nil {
		t.Stop()
		c.leaseTimer[p] = nil
	}
	st := c.paneOf(p)
	if c.ttlWarn <= 0 || c.model == nil || st.rev > 0 || (p != c.active && !c.dual) {
		return
	}
	now := time.Now()
	var next time.Time
	sooner := func(t time.Time) {
		if next.IsZero() || t.Before(next) {
			next = t
		}
	}
	for _, id := range leasesOf(st.currentNodes) {
		info, asked := c.leases[id]
		switch {
		case !asked:
			sooner(now)
		case !info.recheck.IsZero():
			sooner(info.recheck)
		}
	}
	for _, entry := range st.currentNodes {
		if entry.expires.IsZero() {
			continue
		}
		// v2: nothing to ask, but the row changes colour at these moments.
		for _, at := range []time.Time{entry.expires.Add(-c.ttlWarn), entry.expires} {
			if at.After(now) {
				sooner(at)
			}
		}
	}
	if next.IsZero() {
		return
	}
	gen, queue := c.leaseGen[p], c.queue
	c.leaseTimer[p] = time.AfterFunc(max(next.Sub(now), wait), func() {
		queue(func() { c.checkLeases(p, gen) })
	})
}

// leasesOf returns the distinct leases of a listing, in a stable order and at
// most leaseMax of them.
func leasesOf(nodes map[string]*Node) []int64 {
	seen := map[int64]bool{}
	var ids []int64
	for _, entry := range nodes {
		if id := entry.node.LeaseID; id != 0 && !entry.node.IsDir && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	if len(ids) > leaseMax {
		ids = ids[:leaseMax]
	}
	return ids
}

// checkLeases asks about the leases that are due, then redraws the pane.
func (c *Controller) checkLeases(p, gen int) {
	if gen != c.leaseGen[p] {
		return
	}
	now := time.Now()
	var due []int64
	for _, id := range leasesOf(c.paneOf(p).currentNodes) {
		info, asked := c.leases[id]
		if !asked || (!info.recheck.IsZero() && !info.recheck.After(now)) {
			due = append(due, id)
		}
	}
	if len(due) == 0 {
		c.redrawExpiry(p)
		c.scheduleLeases(p, leaseSettle)
		return
	}
	if len(due) > leaseBatch {
		due = due[:leaseBatch]
	}
	m, queue := c.model, c.queue
	go func() {
		ttls, err := m.LeaseTTLs(due)
		queue(func() { c.onLeases(p, gen, due, ttls, err) })
	}()
}

// onLeases takes in the answer to checkLeases.
func (c *Controller) onLeases(p, gen int, asked []int64, ttls map[int64]int64, err error) {
	wait := leaseSettle
	if err != nil {
		// Keep what is on screen: connection trouble is the header's to report.
		wait = leaseRecheck
	} else {
		now := time.Now()
		for _, id := range asked {
			if ttl, ok := ttls[id]; ok {
				c.learnLease(id, ttl, now)
			} else {
				if c.leases == nil {
					c.leases = map[int64]leaseInfo{}
				}
				c.leases[id] = leaseInfo{}
			}
		}
	}
	if gen != c.leaseGen[p] {
		return // the pane was listed again and has its own timer
	}
	c.redrawExpiry(p)
	c.scheduleLeases(p, wait)
}

// redrawExpiry updates the marks in pane p's rows in place.
func (c *Controller) redrawExpiry(p int) {
	redraw := func() {
		for i := 0; i < c.view.List.GetItemCount(); i++ {
			old, mk := c.view.List.GetItemText(i)
			entry, ok := c.currentNodes[mk]
			if !ok {
				continue
			}
			if label := c.rowLabel(entry, displayName(baseOf(entry.node.Name), entry.node.IsDir)); label != old {
				c.view.List.SetItemText(i, label, mk)
			}
		}
	}
	if p == c.active {
		redraw()
		return
	}
	c.withOtherPane(redraw)
}
