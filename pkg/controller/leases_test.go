package controller

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nexusriot/etcd-walker/pkg/model"
)

func rowText(c *Controller, mk string) string {
	for i := 0; i < c.view.List.GetItemCount(); i++ {
		if label, sec := c.view.List.GetItemText(i); sec == mk {
			return label
		}
	}
	return ""
}

// leaseController lists one key per lease at / with a 30 s window. Queued work
// is run by the test, so nothing races with the timers.
func leaseController(f *fakeModel) (*Controller, chan func()) {
	c := newTestController(f)
	q := make(chan func(), 16)
	c.queue = func(fn func()) { q <- fn }
	c.SetTTLWarning(30 * time.Second)
	c.updateList()
	return c, q
}

func runNext(t *testing.T, q chan func()) {
	t.Helper()
	select {
	case fn := <-q:
		fn()
	case <-time.After(5 * time.Second):
		t.Fatal("nothing was queued")
	}
}

func TestTTLMarkWithoutWarnings(t *testing.T) {
	f := &fakeModel{nodes: map[string][]*model.Node{"/": {
		{Name: "/leased", LeaseID: 7}, {Name: "/v2", TTL: 5}, {Name: "/plain"}, {Name: "/d", IsDir: true, TTL: 5},
	}}}
	c := newTestController(f)
	c.updateList()
	for mk, want := range map[string]bool{"leased|file": true, "v2|file": true, "plain|file": false, "d|dir": false} {
		if got := strings.Contains(rowText(c, mk), "⏳"); got != want {
			t.Errorf("%s marked = %v", mk, got)
		}
	}
	if c.leaseTimer[0] != nil || len(f.leaseAsked) != 0 {
		t.Error("warnings are off: no lease may be asked about")
	}
}

func TestExpiryWarnings(t *testing.T) {
	f := &fakeModel{
		nodes: map[string][]*model.Node{"/": {
			{Name: "/far", LeaseID: 1}, {Name: "/near", LeaseID: 2}, {Name: "/gone", LeaseID: 3}, {Name: "/secret", LeaseID: 4},
		}},
		leaseTTLs: map[int64]int64{1: 3600, 2: 10, 3: model.LeaseGone},
	}
	c, q := leaseController(f)
	runNext(t, q) // the timer
	runNext(t, q) // the answer
	for mk, want := range map[string]string{"far|file": "⏳", "near|file": "expiring", "gone|file": "expired", "secret|file": "⏳"} {
		if !strings.Contains(rowText(c, mk), want) {
			t.Errorf("%s = %q, want %q", mk, rowText(c, mk), want)
		}
	}
	if strings.Contains(rowText(c, "far|file"), "[red]") || strings.Contains(rowText(c, "secret|file"), "[red]") {
		t.Error("only the expiring and expired keys may be red")
	}
	// A relist has the answers already.
	c.updateList()
	if !strings.Contains(rowText(c, "near|file"), "expiring") {
		t.Error("the warning was lost on relisting")
	}
	if len(f.leaseAsked) != 1 || len(f.leaseAsked[0]) != 4 {
		t.Errorf("asked %v, want one round of four", f.leaseAsked)
	}
	// Renewed: no longer red.
	c.learnLease(2, 3600, time.Now())
	c.redrawExpiry(0)
	if strings.Contains(rowText(c, "near|file"), "expiring") {
		t.Error("a renewed lease is still flagged")
	}
	// The past does not expire.
	c.rev = 5
	if got := c.expiryOf(&Node{node: &model.Node{Name: "/x", LeaseID: 3}}); got != expirySet {
		t.Errorf("pinned pane: %v", got)
	}
	c.stopLeases()
}

func TestLeaseFailureRetriesLater(t *testing.T) {
	f := &fakeModel{nodes: map[string][]*model.Node{"/": {{Name: "/k", LeaseID: 1}}}, leaseErr: errors.New("down")}
	c, q := leaseController(f)
	runNext(t, q)
	runNext(t, q)
	if c.leaseTimer[0] == nil {
		t.Error("no retry scheduled")
	}
	select {
	case <-q:
		t.Error("retried without waiting")
	case <-time.After(2 * leaseSettle):
	}
	c.stopLeases()
}

func TestV2ExpiryFromListing(t *testing.T) {
	now := time.Now()
	c := newTestController(&fakeModel{})
	c.SetTTLWarning(30 * time.Second)
	e := &Node{node: &model.Node{Name: "/k", TTL: 60}}
	e.noteTTL(now)
	for after, want := range map[time.Duration]expiry{0: expirySet, 31 * time.Second: expirySoon, 61 * time.Second: expiryGone} {
		if got := c.expiryAt(e, 0, now.Add(after)); got != want {
			t.Errorf("after %v: %v, want %v", after, got, want)
		}
	}
}
