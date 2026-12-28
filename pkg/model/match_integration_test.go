//go:build integration

package model

import (
	"testing"
)

func TestIntegrationSearchModes(t *testing.T) {
	for _, pc := range protocols() {
		t.Run(pc.name, func(t *testing.T) {
			m := pc.m(t)
			p := scratch(t, m)
			for k, v := range map[string]string{"/a.json": "one", "/x/b.json": "two", "/b.txt": "three"} {
				if err := m.Set(p+k, v); err != nil {
					t.Fatal(err)
				}
			}
			for _, q := range []struct {
				query  string
				mode   MatchMode
				values bool
				want   int
			}{
				{"*.json", MatchGlob, false, 2}, {p + "/*.json", MatchGlob, false, 1},
				{`b\.(json|txt)$`, MatchRegex, false, 2}, {"^t", MatchRegex, true, 2},
			} {
				got, _, err := m.SearchAt(p, q.query, q.mode, q.values, 50, 0)
				if err != nil || len(got) != q.want {
					t.Errorf("%q: %v, %v; want %d", q.query, nodeNames(got), err, q.want)
				}
			}
		})
	}
}
