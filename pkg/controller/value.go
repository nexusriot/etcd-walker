package controller

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/nexusriot/etcd-walker/pkg/model"
)

// sizeWarnPercent is how full a request must be before the size is flagged.
const sizeWarnPercent = 80

// fits refuses a write that cannot fit in one request (N-22). It counts only
// the key and the value: the encoding adds a little more, so a write just
// under the limit may still be refused by the server, but nothing the server
// would take is refused here.
func (w *journaling) fits(key, value string) error {
	if w.maxRequest <= 0 || len(key)+len(value) <= w.maxRequest {
		return nil
	}
	return fmt.Errorf("%s: %d bytes is over the server's request limit of %d bytes, nothing was sent "+
		"(if the server runs with a higher --max-request-bytes, set -max-request-bytes to match)",
		key, len(value), w.maxRequest)
}

// explainSize puts etcd's size refusal in terms the user can act on.
func (c *Controller) explainSize(err error, size int) error {
	if !model.IsTooLarge(err) {
		return err
	}
	return fmt.Errorf("the server refused %d bytes as too large; its --max-request-bytes is lower than that (%w)", size, err)
}

// sizeNote flags a value close to, or over, the request limit; "" otherwise.
func (c *Controller) sizeNote(key string, size int) string {
	if c.maxRequest <= 0 || c.model == nil || c.model.ProtocolVersion() != "v3" {
		return ""
	}
	used := len(key) + size
	switch {
	case used > c.maxRequest:
		return fmt.Sprintf(" [red]⚠ over the %d byte request limit[-]", c.maxRequest)
	case used*100 >= c.maxRequest*sizeWarnPercent:
		return fmt.Sprintf(" [yellow]⚠ %d%% of the request limit[-]", used*100/c.maxRequest)
	}
	return ""
}

// checkJSON returns nil for valid JSON, otherwise where and why it is not.
func checkJSON(s string) error {
	var raw json.RawMessage
	err := json.Unmarshal([]byte(s), &raw)
	var se *json.SyntaxError
	if !errors.As(err, &se) {
		return err
	}
	before := s[:min(max(int(se.Offset)-1, 0), len(s))]
	line := strings.Count(before, "\n") + 1
	col := len([]rune(before[strings.LastIndex(before, "\n")+1:])) + 1
	return fmt.Errorf("line %d, column %d: %w", line, col, err)
}

func looksLikeJSON(s string) bool {
	t := strings.TrimSpace(s)
	return strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[")
}

// brokenJSON reports that saving after over before would store broken JSON. It
// only speaks up when the key held a JSON object or array, or was empty and is
// being given something that starts like one. A value that merely starts with
// a bracket (an INI file, say) was never JSON and is left alone.
func brokenJSON(before, after string) error {
	was := looksLikeJSON(before) && checkJSON(before) == nil
	starting := strings.TrimSpace(before) == "" && looksLikeJSON(after)
	if !was && !starting {
		return nil
	}
	return checkJSON(after)
}

// reformatJSON pretty-prints or minifies s. Only white space changes: numbers,
// key order and duplicate keys stay as written, and so does a final newline.
func reformatJSON(s string, pretty bool) (string, error) {
	if err := checkJSON(s); err != nil {
		return "", err
	}
	src := []byte(strings.TrimSpace(s))
	var buf bytes.Buffer
	var err error
	if pretty {
		err = json.Indent(&buf, src, "", "  ")
	} else {
		err = json.Compact(&buf, src)
	}
	if err != nil {
		return "", err
	}
	if strings.HasSuffix(s, "\n") {
		buf.WriteByte('\n')
	}
	return buf.String(), nil
}

// confirmBrokenJSON warns before a save that would store broken JSON. Anything
// but an explicit "save anyway" goes back to the editor with the text intact.
func (c *Controller) confirmBrokenJSON(why error, save, edit func()) {
	q := c.view.NewBrokenJSONQ(fmt.Sprintf("This is not valid JSON any more:\n%v\n\nNothing has been saved yet.", why))
	q.SetDoneFunc(func(_ int, label string) {
		c.view.Pages.RemovePage("modal")
		if label == "save anyway" {
			save()
			return
		}
		edit()
	})
	c.view.Pages.AddPage("modal", c.view.ModalEdit(q, 70, 11), true, true)
}
