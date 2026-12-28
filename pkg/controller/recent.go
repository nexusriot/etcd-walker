package controller

import (
	"fmt"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/nexusriot/etcd-walker/pkg/model"
	"github.com/nexusriot/etcd-walker/pkg/util/clip"
)

// recentLimit is how many keys the recently-modified view shows.
const recentLimit = 100

// showRecent lists the most recently modified keys anywhere under the current
// directory (N-18), as of the pane's revision; Enter goes to the key.
func (c *Controller) showRecent() *tcell.EventKey {
	nodes, more, err := c.model.RecentAt(c.currentDir, recentLimit, c.rev)
	if err != nil {
		c.error("Cannot list recent changes", err, false)
		return nil
	}
	if len(nodes) == 0 {
		c.info("Recently modified", fmt.Sprintf("No keys under %s", c.currentDir))
		return nil
	}
	title := fmt.Sprintf(" recently modified under %s — all %d keys ", titlePath(c.currentDir), len(nodes))
	if more {
		title = fmt.Sprintf(" recently modified under %s — newest %d ", titlePath(c.currentDir), len(nodes))
	}
	results := c.view.NewResultsList(title)
	for _, nd := range nodes {
		results.AddItem(recentLabel(nd), "", 0, func() {
			c.view.Pages.RemovePage("modal")
			c.visit(nd, nil)
		})
	}
	results.SetInputCapture(func(ev *tcell.EventKey) *tcell.EventKey {
		if ev.Key() == tcell.KeyEsc {
			c.view.Pages.RemovePage("modal")
			return nil
		}
		return ev
	})
	c.view.Pages.AddPage("modal", c.view.ModalEdit(results, 84, 22), true, true)
	return nil
}

func recentLabel(nd *model.Node) string {
	how := ""
	if nd.ModRev == nd.CreateRev {
		how = " (new)"
	}
	return fmt.Sprintf("rev %-10d %s%s", nd.ModRev, tview.Escape(nd.Name), how)
}

// copyAsPut copies the focused key as the etcdctl command that would write it.
func (c *Controller) copyAsPut() *tcell.EventKey {
	val, ok := c.focusedNode()
	if !ok {
		return nil
	}
	if val.node.IsDir {
		c.error("Copy as etcdctl", fmt.Errorf("selected item is a directory"), false)
		return nil
	}
	// Read it: the cached node of a listing has no value, and a command that
	// writes an empty string would look perfectly plausible.
	nd, err := c.paneGet(val.node.Name)
	if err != nil {
		c.error("Copy as etcdctl", fmt.Errorf("reading %s: %w", val.node.Name, err), false)
		return nil
	}
	if nd == nil || nd.IsDir {
		c.error("Copy as etcdctl", fmt.Errorf("%s is no longer a key", val.node.Name), false)
		return nil
	}
	if !scriptSafe(nd.Name) || !scriptSafe(nd.Value) {
		c.error("Copy as etcdctl", fmt.Errorf("the key or its value holds binary or control characters a shell command cannot carry"), false)
		return nil
	}
	if err := clip.Copy(putCommand(c.model.ProtocolVersion(), nd)); err != nil {
		c.error("Clipboard error", err, false)
		return nil
	}
	msg := "etcdctl command copied"
	if nd.TTL > 0 || nd.LeaseID != 0 {
		msg += " (without the key's TTL)"
	}
	c.copied(msg)
	return nil
}

func putCommand(proto string, nd *model.Node) string {
	if proto != "v2" {
		return putScript(nd.Name, nd.Value)
	}
	return fmt.Sprintf("ETCDCTL_API=2 etcdctl set -- %s %s", shellQuote(nd.Name), shellQuote(nd.Value))
}
