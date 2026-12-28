//go:build integration

package model

import (
	"testing"
)

// Newest first across the whole subtree, markers hidden, the limit honoured,
// and a past revision answered as of then — on both protocols where it applies.
func TestIntegrationRecent(t *testing.T) {
	for _, pc := range protocols() {
		t.Run(pc.name, func(t *testing.T) {
			m := pc.m(t)
			p := scratch(t, m)
			for _, k := range []string{"/a", "/sub/b", "/c", "/a"} {
				if err := m.Set(p+k, "v"); err != nil {
					t.Fatal(err)
				}
			}
			var pinned int64
			if pc.name == "v3" {
				var err error
				if pinned, err = m.Revision(); err != nil {
					t.Fatal(err)
				}
				// Markers are the newest keys: they must not use up the limit.
				for _, d := range []string{"/d1", "/d2", "/d3", "/d4", "/d5"} {
					if err := m.MkDir(p + d); err != nil {
						t.Fatal(err)
					}
				}
			}
			got, more, err := m.RecentAt(p, 2, 0)
			if err != nil || !more || len(got) != 2 || got[0].Name != p+"/a" || got[1].Name != p+"/c" {
				t.Fatalf("limit 2: %+v, more=%v, %v", nodeNames(got), more, err)
			}
			got, more, err = m.RecentAt(p, 10, 0)
			if err != nil || more || len(got) != 3 || got[2].Name != p+"/sub/b" {
				t.Fatalf("limit 10: %+v, more=%v, %v", nodeNames(got), more, err)
			}
			if pinned == 0 {
				return
			}
			if err := m.Set(p+"/late", "v"); err != nil {
				t.Fatal(err)
			}
			if got, _, err = m.RecentAt(p, 1, pinned); err != nil || got[0].Name != p+"/a" {
				t.Errorf("pinned: %+v, %v", nodeNames(got), err)
			}
		})
	}
}

func nodeNames(nodes []*Node) (out []string) {
	for _, n := range nodes {
		out = append(out, n.Name)
	}
	return out
}

func TestIntegrationLeaseTTLs(t *testing.T) {
	m := integrationModel(t)
	p := scratch(t, m)
	if err := m.SetTTL(p+"/k", "v", 100); err != nil {
		t.Fatal(err)
	}
	n, err := m.Get(p + "/k")
	if err != nil {
		t.Fatal(err)
	}
	const never = 0x7ffffffffffffff0
	got, err := m.LeaseTTLs([]int64{n.LeaseID, never})
	if err != nil || got[n.LeaseID] < 90 || got[n.LeaseID] > 100 || got[never] != LeaseGone {
		t.Errorf("%v, %v", got, err)
	}
}
