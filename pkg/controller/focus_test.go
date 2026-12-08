package controller

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/nexusriot/etcd-walker/pkg/model"
)

// countingGets wraps fakeModel to count the on-focus key reads.
type countingGets struct {
	*fakeModel
	gets int
}

func (c *countingGets) GetAt(key string, rev int64) (*model.Node, error) {
	c.gets++
	return c.fakeModel.GetAt(key, rev)
}

// burstController lists 30 keys at / (keys-only, as v3 lists them) and
// queues UI work onto a channel the test drains, the way tview runs it on
// the UI goroutine.
func burstController(t *testing.T) (*Controller, *countingGets, chan func()) {
	t.Helper()
	fm := &fakeModel{nodes: map[string][]*model.Node{}, gets: map[string]*model.Node{}}
	for i := 0; i < 30; i++ {
		k := fmt.Sprintf("/k%02d", i)
		fm.nodes["/"] = append(fm.nodes["/"], &model.Node{Name: k})
		fm.gets[k] = &model.Node{Name: k, Value: "value-of-" + k, ModRev: int64(100 + i)}
	}
	cm := &countingGets{fakeModel: fm}
	c := newTestController(cm)
	q := make(chan func(), 16)
	c.queue = func(f func()) { q <- f }
	c.currentDir = "/"
	c.updateList()
	return c, cm, q
}

// moveTo puts the cursor on row i (0 = [..]) and fires the changed func the
// way the list does.
func moveTo(c *Controller, i int) {
	c.quietDetails = true
	c.view.List.SetCurrentItem(i)
	c.quietDetails = false
	c.onFocus(currentMapKeyOf(c.view.List))
}

// VPS round: holding an arrow key over 20 keys made 20 synchronous reads on
// the UI thread (~3 s frozen over a 140 ms link). A burst now costs the
// first read and one when the cursor comes to rest.
func TestCursorBurstCoalescesDetailReads(t *testing.T) {
	c, cm, q := burstController(t)
	c.lastFocus = time.Time{}
	for i := 1; i <= 20; i++ {
		moveTo(c, i)
	}
	if cm.gets != 1 {
		t.Fatalf("burst of 20 moves made %d reads before settling, want 1 (the first)", cm.gets)
	}
	d := c.view.Details.GetText(true)
	if !strings.Contains(d, "Full path: /k19") || !strings.Contains(d, "refreshing") {
		t.Errorf("placeholder does not name the focused key:\n%s", d)
	}
	if strings.Contains(d, "value-of-") || strings.Contains(d, "Size:") {
		t.Errorf("placeholder shows value info that was never read:\n%s", d)
	}
	select {
	case f := <-q:
		f()
	case <-time.After(time.Second):
		t.Fatal("no trailing refresh after the burst")
	}
	if cm.gets != 2 {
		t.Errorf("trailing refresh made %d reads in total, want 2", cm.gets)
	}
	if d := c.view.Details.GetText(true); !strings.Contains(d, "/k19") || strings.Contains(d, "refreshing") {
		t.Errorf("details after settling:\n%s", d)
	}
}

// Moves far enough apart are not a burst: each refreshes at once, exactly
// as before.
func TestSeparateMovesRefreshImmediately(t *testing.T) {
	c, cm, _ := burstController(t)
	for i := 1; i <= 3; i++ {
		c.lastFocus = time.Now().Add(-time.Second)
		moveTo(c, i)
		if cm.gets != i {
			t.Fatalf("move %d: %d reads, want %d", i, cm.gets, i)
		}
		if d := c.view.Details.GetText(true); !strings.Contains(d, fmt.Sprintf("/k%02d", i-1)) || strings.Contains(d, "refreshing") {
			t.Fatalf("move %d details:\n%s", i, d)
		}
	}
}

// An action right after a burst must not act on the keys-only listing node:
// Ctrl+Y copied an empty value on v3. Any non-navigation key settles the
// deferred refresh first.
func TestActionAfterBurstSeesFreshNode(t *testing.T) {
	c, cm, q := burstController(t)
	c.lastFocus = time.Time{}
	for i := 1; i <= 5; i++ {
		moveTo(c, i)
	}
	val, _ := c.focusedNode()
	if val.node.Value != "" {
		t.Fatalf("precondition: focused node already fresh: %+v", val.node)
	}
	c.settleDetails()
	val, _ = c.focusedNode()
	if val.node.Value != "value-of-/k04" || val.node.ModRev != 104 {
		t.Fatalf("after settling the focused node is %+v, want the fresh read", val.node)
	}
	before := cm.gets
	// The timer may still fire; its queued run must be a no-op now.
	select {
	case f := <-q:
		f()
	case <-time.After(3 * focusBurstWindow):
	}
	if cm.gets != before {
		t.Errorf("an overtaken trailing refresh still read (%d -> %d)", before, cm.gets)
	}
	c.settleDetails() // nothing pending: no read
	if cm.gets != before {
		t.Errorf("settleDetails with nothing pending read anyway")
	}
}

// A live refresh (or anything else) drawing the details after a burst
// overtakes the deferred refresh, which must then not read again.
func TestLaterRenderingOvertakesDeferredRefresh(t *testing.T) {
	c, cm, q := burstController(t)
	c.lastFocus = time.Time{}
	moveTo(c, 1)
	moveTo(c, 2)
	c.fillDetails(currentMapKeyOf(c.view.List)) // e.g. refreshActive
	n := cm.gets
	select {
	case f := <-q:
		f()
	case <-time.After(3 * focusBurstWindow):
	}
	if cm.gets != n {
		t.Errorf("deferred refresh ran after being overtaken")
	}
}

// Directories cost no read, so they are always drawn at once, burst or not.
func TestBurstOverDirectoryDrawsItAtOnce(t *testing.T) {
	c, _, _ := burstController(t)
	c.currentNodes["d|dir"] = &Node{node: &model.Node{Name: "/d", IsDir: true}}
	c.lastFocus = time.Now()
	c.onFocus("d|dir")
	if d := c.view.Details.GetText(true); !strings.Contains(d, "Directory") || strings.Contains(d, "refreshing") {
		t.Errorf("directory details during a burst:\n%s", d)
	}
}

// The settle is wired into the key bindings themselves: an action key (here
// Ctrl+V, history) right after a burst sees the refreshed node, while plain
// navigation keys leave the refresh deferred.
func TestBindingsSettleDeferredRefresh(t *testing.T) {
	c, cm, _ := burstController(t)
	c.setInput()
	c.lastFocus = time.Time{}
	moveTo(c, 1)
	moveTo(c, 2)
	n := cm.gets
	pressKeyOn(c.view.List, key(tcell.KeyDown))
	if cm.gets != n || !c.detailsPending {
		// (the list's own Down handling is not wired to onFocus here; the
		// point is that the capture did not settle for a navigation key)
		t.Fatalf("a navigation key settled the deferred refresh (%d -> %d reads)", n, cm.gets)
	}
	pressKeyOn(c.view.List, key(tcell.KeyCtrlV))
	if cm.gets != n+1 || c.detailsPending {
		t.Errorf("an action key did not settle first (%d -> %d reads, pending %t)", n, cm.gets, c.detailsPending)
	}
}
