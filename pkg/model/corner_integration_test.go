//go:build integration

// Corner cases of the batched write paths and the replayed history, against
// a real etcd (VPS round 3): batch boundaries, values near the request
// limit, odd key bytes, leases carried through a batched move, and history
// across delete/recreate and compaction.
package model

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
)

func v3cli(t *testing.T, m *Model) *clientv3.Client {
	t.Helper()
	b, ok := m.backend.(*v3Backend)
	if !ok || b.c == nil {
		t.Skip("needs a live v3 backend")
	}
	return b.c
}

// 127 keys + the delete fill one transaction exactly (atomic move); 128 and
// 129 spill into a second. Every size must move completely.
func TestIntegrationRenameDirBatchBoundaries(t *testing.T) {
	m := integrationModel(t)
	p := scratch(t, m)
	for _, n := range []int{1, 127, 128, 129, 256, 257} {
		src, dst := fmt.Sprintf("%s/src%d", p, n), fmt.Sprintf("%s/dst%d", p, n)
		items := map[string]string{}
		for i := 0; i < n; i++ {
			items[fmt.Sprintf("%s/k%04d", src, i)] = fmt.Sprintf("v%d", i)
		}
		if w, _, err := m.Import(items, false); err != nil || w != n {
			t.Fatalf("n=%d import = %d, %v", n, w, err)
		}
		if err := m.RenameDir(src, dst); err != nil {
			t.Fatalf("n=%d rename: %v", n, err)
		}
		got, _ := m.Export(dst)
		left, _ := m.Export(src)
		if len(got) != n || len(left) != 0 {
			t.Errorf("n=%d: moved %d, left %d", n, len(got), len(left))
		}
		if got[fmt.Sprintf("%s/k%04d", dst, n-1)] != fmt.Sprintf("v%d", n-1) {
			t.Errorf("n=%d: last key wrong", n)
		}
	}
}

// Values from empty to ~900 KiB, and keys with spaces, unicode, brackets
// and control-ish bytes, all through the batched import and copy.
func TestIntegrationImportOddKeysAndBigValues(t *testing.T) {
	m := integrationModel(t)
	p := scratch(t, m)
	big := strings.Repeat("x", 900<<10)
	items := map[string]string{
		p + "/odd/with space":     "1",
		p + "/odd/ключ/юникод":    "2",
		p + "/odd/[bracket]":      "3",
		p + "/odd/tab\tand\x01":   "4",
		p + "/odd/empty":          "",
		p + "/odd/big1":           big,
		p + "/odd/big2":           big + "2",
		p + "/odd/trailing/":      "normalized away",
		p + "//odd//double":       "normalized too",
		p + "/odd/deep/a/b/c/d/e": "deep",
	}
	w, s, err := m.Import(items, false)
	if err != nil && strings.Contains(err.Error(), "/odd/big1:") && isBatchTooBig(err) {
		// A server with --max-request-bytes below the value cannot take
		// it in any batch; the import must say which key, and did.
		t.Skipf("server's request limit is below a 900 KiB value: %v", err)
	}
	if err != nil || w != len(items) || s != 0 {
		t.Fatalf("import = %d/%d, %v", w, s, err)
	}
	got, err := m.Export(p + "/odd")
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range items {
		nk := normPath(k)
		if got[nk] != v {
			t.Errorf("%q = %d bytes, want %d", nk, len(got[nk]), len(v))
		}
	}
	// The two ~900 KiB values cannot share a 1 MiB batch; skip mode must
	// still see them as existing on a second run.
	w, s, err = m.Import(items, false)
	if err != nil || w != 0 || s != len(items) {
		t.Errorf("re-import = %d written / %d skipped, %v; want all skipped", w, s, err)
	}
	if err := m.CopyDir(p+"/odd", p+"/odd-copy"); err != nil {
		t.Fatal(err)
	}
	cp, _ := m.Export(p + "/odd-copy")
	if len(cp) != len(items) || cp[p+"/odd-copy/big2"] != big+"2" || cp[p+"/odd-copy/tab\tand\x01"] != "4" {
		t.Errorf("copy has %d keys", len(cp))
	}
	// A key over the request limit fails cleanly and writes nothing.
	huge := map[string]string{p + "/huge": strings.Repeat("y", 2<<20)}
	if _, _, err := m.Import(huge, true); err == nil {
		t.Error("a 2 MiB value was accepted")
	}
	if _, err := m.Get(p + "/huge"); err == nil {
		t.Error("the refused huge value was written")
	}
}

// Keys on a lease keep it through a batched move: same lease, still ticking.
func TestIntegrationRenameDirCarriesLeases(t *testing.T) {
	m := integrationModel(t)
	p := scratch(t, m)
	cli := v3cli(t, m)
	ctx := context.Background()
	lease, err := cli.Grant(ctx, 600)
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Revoke(ctx, lease.ID)
	for i := 0; i < 200; i++ {
		var opts []clientv3.OpOption
		if i%2 == 0 {
			opts = append(opts, clientv3.WithLease(lease.ID))
		}
		if _, err := cli.Put(ctx, fmt.Sprintf("%s/src/k%03d", p, i), "v", opts...); err != nil {
			t.Fatal(err)
		}
	}
	if err := m.RenameDir(p+"/src", p+"/dst"); err != nil {
		t.Fatal(err)
	}
	for _, i := range []int{0, 1, 198, 199} {
		n, err := m.Get(fmt.Sprintf("%s/dst/k%03d", p, i))
		if err != nil {
			t.Fatal(err)
		}
		want := clientv3.LeaseID(0)
		if i%2 == 0 {
			want = lease.ID
		}
		if clientv3.LeaseID(n.LeaseID) != want || (want != 0) != (n.TTL > 0) {
			t.Errorf("k%03d: lease %x ttl %d, want lease %x", i, n.LeaseID, n.TTL, want)
		}
	}
}

// History covers the current incarnation only, also when replayed: the
// writes before a delete belong to another key.
func TestIntegrationHistoryAfterRecreate(t *testing.T) {
	m := integrationModel(t)
	p := scratch(t, m)
	for _, v := range []string{"old1", "old2", "old3"} {
		_ = m.Set(p+"/r", v)
	}
	_ = m.Del(p + "/r")
	for _, v := range []string{"new1", "new2"} {
		_ = m.Set(p+"/r", v)
	}
	revs, trunc, err := m.History(p+"/r", 100)
	if err != nil || trunc || len(revs) != 2 || revs[0].Value != "new2" || revs[1].Value != "new1" || revs[1].Version != 1 {
		var got []string
		for _, r := range revs {
			got = append(got, r.Value)
		}
		t.Fatalf("history after recreate = %v (trunc %t), %v; want [new2 new1]", got, trunc, err)
	}
}

// A compacted history ends at the value that was live at the compaction
// point, replayed or walked alike.
func TestIntegrationHistoryAcrossCompaction(t *testing.T) {
	m := integrationModel(t)
	p := scratch(t, m)
	cli := v3cli(t, m)
	for i := 1; i <= 10; i++ {
		_ = m.Set(p+"/c", fmt.Sprintf("v%d", i))
		if i == 6 {
			n, _ := m.Get(p + "/c")
			// Compact at v6: its state stays readable, v1..v5 are gone.
			if _, err := cli.Compact(context.Background(), n.ModRev); err != nil {
				t.Fatal(err)
			}
		}
	}
	revs, _, err := m.History(p+"/c", 100)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range revs {
		got = append(got, r.Value)
	}
	if strings.Join(got, ",") != "v10,v9,v8,v7,v6" {
		t.Errorf("history across compaction = %v; want v10..v6", got)
	}
}

// Import with a deadline-sized batch on a slow link must not inherit one
// shared deadline: 1000 keys go through in a handful of transactions.
func TestIntegrationImportThousandKeys(t *testing.T) {
	m := integrationModel(t)
	p := scratch(t, m)
	items := map[string]string{}
	for i := 0; i < 1000; i++ {
		items[fmt.Sprintf("%s/t/k%04d", p, i)] = strings.Repeat("v", 200)
	}
	start := time.Now()
	w, _, err := m.Import(items, false)
	if err != nil || w != 1000 {
		t.Fatalf("import of 1000 = %d, %v", w, err)
	}
	t.Logf("1000 keys imported in %s", time.Since(start).Round(time.Millisecond))
}
