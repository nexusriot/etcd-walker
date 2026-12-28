package controller

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"github.com/nexusriot/etcd-walker/pkg/model"
)

func TestSizeGuard(t *testing.T) {
	f := &fakeModel{}
	j := newJournaling(f, &Journal{}, true) // a rehearsal must refuse as well
	j.maxRequest = 10
	big := strings.Repeat("x", 9)
	for name, err := range map[string]error{
		"Set":        j.Set("/k", big),
		"SetKeepTTL": j.SetKeepTTL("/k", big, 0, 0, 0),
		"Create":     j.Create("/k", big, false),
		"Import":     func() error { _, _, err := j.Import(map[string]string{"/a": "", "/k": big}, true); return err }(),
	} {
		if err == nil || !strings.Contains(err.Error(), "request limit") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if j.j.Len() != 0 || len(f.calls) != 0 {
		t.Error("a refused write was recorded or sent")
	}
	if err := j.Set("/k", big[:8]); err != nil {
		t.Errorf("exactly at the limit: %v", err)
	}

	c := newTestController(f)
	c.maxRequest = 100
	for size, want := range map[int]string{50: "", 85: "87%", 200: "over"} {
		if got := c.sizeNote("/k", size); (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("sizeNote(%d) = %q", size, got)
		}
	}
}

func TestBrokenJSON(t *testing.T) {
	for _, tc := range []struct {
		before, after string
		warn          bool
	}{
		{`{"a":1}`, `{"a":1,}`, true},
		{`{"a":1}`, `{"a":2}`, false},
		{`{"a":1}`, ``, true},
		{``, `{"a":`, true},
		{``, `plain`, false},
		{"[section]\nk=v", "[section]\nk=w", false}, // never was JSON
		{`plain`, `{x`, false},
	} {
		if got := brokenJSON(tc.before, tc.after) != nil; got != tc.warn {
			t.Errorf("%q -> %q: warned = %v", tc.before, tc.after, got)
		}
	}
	if err := checkJSON("{\n  \"é\": x\n}"); err == nil || !strings.Contains(err.Error(), "line 2, column 8") {
		t.Errorf("position: %v", err)
	}
}

func TestReformatJSONKeepsContent(t *testing.T) {
	in := "{\"b\":1.10,\"a\":\"<&>\",\"b\":12345678901234567890}\n"
	pretty, err := reformatJSON(in, true)
	if err != nil || !strings.Contains(pretty, "\n  \"b\": 1.10,") {
		t.Fatalf("%q, %v", pretty, err)
	}
	if back, err := reformatJSON(pretty, false); err != nil || back != in {
		t.Errorf("%q, %v", back, err)
	}
	if _, err := reformatJSON("nope", true); err == nil {
		t.Error("accepted non-JSON")
	}
}

func TestEditorWarnsOnBrokenJSON(t *testing.T) {
	f := &fakeModel{}
	c := newTestController(f)
	c.updateList()
	node := &model.Node{Name: "/k", Value: `{"a":1}`, ModRev: 3}
	press := func(ta *tview.TextArea, k tcell.Key) { ta.GetInputCapture()(tcell.NewEventKey(k, 0, 0)) }
	editor := func(text string) *tview.TextArea {
		c.openValueEditor(&Node{node: node}, node, text)
		return c.view.App.GetFocus().(*tview.TextArea)
	}

	press(editor(`{"a":}`), tcell.KeyCtrlS)
	q, ok := frontPage(c).(*tview.Modal)
	if !ok || len(f.setKeepCalls) != 0 {
		t.Fatalf("front page %T, writes %v", frontPage(c), f.setKeepCalls)
	}
	c.view.App.SetFocus(q)
	pressEnter(q) // the default: keep editing
	ta, ok := c.view.App.GetFocus().(*tview.TextArea)
	if !ok || ta.GetText() != `{"a":}` {
		t.Fatal("the text was lost")
	}
	press(ta, tcell.KeyCtrlP)
	if !strings.Contains(ta.GetTitle(), "not JSON") {
		t.Errorf("title = %q", ta.GetTitle())
	}

	ta = editor(`{"a":2}`)
	press(ta, tcell.KeyCtrlP)
	if ta.GetText() != "{\n  \"a\": 2\n}" {
		t.Errorf("pretty = %q", ta.GetText())
	}
	press(ta, tcell.KeyCtrlT)
	press(ta, tcell.KeyCtrlS)
	if len(f.setKeepCalls) != 1 || f.setKeepCalls[0].value != `{"a":2}` {
		t.Errorf("writes = %v", f.setKeepCalls)
	}
}
