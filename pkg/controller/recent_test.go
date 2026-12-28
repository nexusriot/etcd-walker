package controller

import (
	"strings"
	"testing"

	"github.com/rivo/tview"

	"github.com/nexusriot/etcd-walker/pkg/model"
)

// Rows of the pickers come from keys-only reads: the key has to be read on
// arrival, or it shows (and copies) as empty.
func TestRecentAndFindReadTheKeyOnArrival(t *testing.T) {
	f := &fakeModel{
		nodes:      map[string][]*model.Node{"/app/": {{Name: "/app/x"}}},
		gets:       map[string]*model.Node{"/app/x": {Name: "/app/x", Value: "real"}},
		recent:     []*model.Node{{Name: "/app/x", ModRev: 9, CreateRev: 9}},
		recentMore: true,
	}
	for name, open := range map[string]func(c *Controller){
		"recent": func(c *Controller) { c.showRecent() },
		"find":   func(c *Controller) { c.showFindResults("x", f.recent, false) },
	} {
		c := newTestController(f)
		c.updateList()
		open(c)
		list, ok := frontPage(c).(*tview.List)
		if !ok {
			t.Fatalf("%s: front page is %T", name, frontPage(c))
		}
		pressEnter(list)
		if c.currentDir != "/app/" || !strings.Contains(c.view.Details.GetText(true), "real") {
			t.Errorf("%s: at %s, details:\n%s", name, c.currentDir, c.view.Details.GetText(true))
		}
		if v := c.currentNodes["x|file"].node.Value; v != "real" {
			t.Errorf("%s: cached value %q", name, v)
		}
	}
}

func TestPutCommand(t *testing.T) {
	nd := &model.Node{Name: "/k", Value: "it's"}
	if got := putCommand("v3", nd); got != `etcdctl put '/k' 'it'\''s'` {
		t.Error(got)
	}
	if got := putCommand("v2", nd); got != `ETCDCTL_API=2 etcdctl set -- '/k' 'it'\''s'` {
		t.Error(got)
	}
	nd.Value = "-1"
	if got := putCommand("v3", nd); got != `etcdctl put '/k' -- '-1'` {
		t.Error(got)
	}
}
