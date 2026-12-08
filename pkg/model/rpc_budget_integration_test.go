//go:build integration

// RPC-budget tests: every model operation is run against a real etcd v3 while
// the server's own Prometheus counters (grpc_server_started_total, by method)
// are read before and after it. The difference is exactly what the operation
// cost the cluster, independent of client internals, so a regression that
// turns a bulk request back into a request-per-key loop fails here even when
// every functional test still passes.
//
//	ETCD_WALKER_TEST_ENDPOINT=127.0.0.1:2379 \
//	  go test ./pkg/model -tags=integration -run IntegrationRPCBudget -v
//
// The metrics are read from http://<endpoint>/metrics (etcd serves them on the
// client port by default); ETCD_WALKER_TEST_METRICS overrides the URL. The
// counters are cluster-wide, so run this against an etcd nothing else is
// talking to — a health-checking sidecar or a second client inflates the
// numbers. Without reachable metrics the tests skip rather than fail.
package model

import (
	"bufio"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

var startedRe = regexp.MustCompile(`^grpc_server_started_total\{[^}]*grpc_method="([^"]+)"[^}]*\} ([0-9.e+]+)$`)

func metricsURL() string {
	if u := os.Getenv("ETCD_WALKER_TEST_METRICS"); u != "" {
		return u
	}
	ep := os.Getenv("ETCD_WALKER_TEST_ENDPOINT")
	if ep == "" {
		ep = "127.0.0.1:2379"
	}
	return "http://" + ep + "/metrics"
}

// rpcCounts reads how many gRPC calls the server has started, per method.
func rpcCounts(t *testing.T) map[string]int {
	t.Helper()
	resp, err := http.Get(metricsURL())
	if err != nil {
		t.Skipf("etcd metrics unreachable (%v); RPC budgets need them", err)
	}
	defer resp.Body.Close()
	out := map[string]int{}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		if m := startedRe.FindStringSubmatch(sc.Text()); m != nil {
			v, _ := strconv.ParseFloat(m[2], 64)
			out[m[1]] += int(v)
		}
	}
	return out
}

type rpcDelta map[string]int

func (d rpcDelta) total() int {
	n := 0
	for _, v := range d {
		n += v
	}
	return n
}

func (d rpcDelta) String() string {
	var parts []string
	for _, m := range []string{"Range", "Txn", "Put", "DeleteRange", "LeaseGrant", "LeaseRevoke", "LeaseTimeToLive", "Watch"} {
		if d[m] > 0 {
			parts = append(parts, fmt.Sprintf("%s=%d", m, d[m]))
		}
	}
	for m, v := range d {
		switch m {
		case "Range", "Txn", "Put", "DeleteRange", "LeaseGrant", "LeaseRevoke", "LeaseTimeToLive", "Watch":
		default:
			if v > 0 {
				parts = append(parts, fmt.Sprintf("%s=%d", m, v))
			}
		}
	}
	return strings.Join(parts, " ")
}

// measure runs op and returns the RPCs it caused on the server.
func measure(t *testing.T, name string, op func() error) rpcDelta {
	t.Helper()
	before := rpcCounts(t)
	start := time.Now()
	if err := op(); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	took := time.Since(start)
	after := rpcCounts(t)
	d := rpcDelta{}
	for m, v := range after {
		if v-before[m] > 0 {
			d[m] = v - before[m]
		}
	}
	t.Logf("%-34s %4d RPCs  %8s  %s", name, d.total(), took.Round(time.Millisecond), d)
	return d
}

func budget(t *testing.T, name string, d rpcDelta, max int) {
	t.Helper()
	if d.total() > max {
		t.Errorf("%s cost %d RPCs (%s), budget %d", name, d.total(), d, max)
	}
}

func seedN(t *testing.T, m *Model, dir string, n int) map[string]string {
	t.Helper()
	items := make(map[string]string, n)
	for i := 0; i < n; i++ {
		items[fmt.Sprintf("%s/sub%d/k%04d", dir, i%7, i)] = fmt.Sprintf("value-%d", i)
	}
	if _, _, err := m.Import(items, true); err != nil {
		t.Fatal(err)
	}
	return items
}

func TestIntegrationRPCBudgetReads(t *testing.T) {
	m := integrationModel(t)
	p := scratch(t, m)
	seedN(t, m, p+"/tree", 300)
	if err := m.Set(p+"/plain", "v"); err != nil {
		t.Fatal(err)
	}
	if err := m.SetTTL(p+"/leased", "v", 600); err != nil {
		t.Fatal(err)
	}

	budget(t, "Get(key)", measure(t, "Get(key)", func() error { _, err := m.Get(p + "/plain"); return err }), 1)
	budget(t, "Get(leased key)", measure(t, "Get(leased key)", func() error {
		n, err := m.Get(p + "/leased")
		if err == nil && n.TTL <= 0 {
			err = fmt.Errorf("leased key lost its TTL: %+v", n)
		}
		return err
	}), 2)
	budget(t, "Get(dir)", measure(t, "Get(dir)", func() error {
		n, err := m.Get(p + "/tree")
		if err == nil && !n.IsDir {
			err = fmt.Errorf("dir read as %+v", n)
		}
		return err
	}), 1)
	budget(t, "Get(missing)", measure(t, "Get(missing)", func() error {
		if _, err := m.Get(p + "/nope"); err == nil {
			return fmt.Errorf("missing key found")
		}
		return nil
	}), 1)
	budget(t, "Ls(300-key tree)", measure(t, "Ls(300-key tree)", func() error { _, err := m.Ls(p + "/tree"); return err }), 1)
	budget(t, "Export(300 keys)", measure(t, "Export(300 keys)", func() error { _, err := m.Export(p + "/tree"); return err }), 1)
	budget(t, "Search(300 keys)", measure(t, "Search(300 keys)", func() error {
		_, _, err := m.Search(p+"/tree", "k01", true, 500)
		return err
	}), 1)
	budget(t, "Revision", measure(t, "Revision", func() error { _, err := m.Revision(); return err }), 1)
}

func TestIntegrationRPCBudgetImport(t *testing.T) {
	m := integrationModel(t)
	p := scratch(t, m)

	items := map[string]string{}
	for i := 0; i < 300; i++ {
		items[fmt.Sprintf("%s/imp/k%04d", p, i)] = fmt.Sprintf("v%d", i)
	}
	var w, s int
	d := measure(t, "Import(300 new, no overwrite)", func() (err error) { w, s, err = m.Import(items, false); return })
	if w != 300 || s != 0 {
		t.Fatalf("written=%d skipped=%d, want 300/0", w, s)
	}
	budget(t, "Import(300 new, no overwrite)", d, 6)

	// Half of these exist: they must be skipped, the rest written.
	mixed := map[string]string{}
	for i := 150; i < 450; i++ {
		mixed[fmt.Sprintf("%s/imp/k%04d", p, i)] = "new"
	}
	d = measure(t, "Import(300, 150 exist, no ow)", func() (err error) { w, s, err = m.Import(mixed, false); return })
	if w != 150 || s != 150 {
		t.Fatalf("written=%d skipped=%d, want 150/150", w, s)
	}
	budget(t, "Import(300, 150 exist, no ow)", d, 8)
	if n, _ := m.Get(fmt.Sprintf("%s/imp/k%04d", p, 200)); n == nil || n.Value != "v200" {
		t.Fatalf("an existing key was overwritten without overwrite: %+v", n)
	}

	d = measure(t, "Import(300, overwrite)", func() (err error) { w, s, err = m.Import(mixed, true); return })
	if w != 300 || s != 0 {
		t.Fatalf("written=%d skipped=%d, want 300/0", w, s)
	}
	budget(t, "Import(300, overwrite)", d, 3)
}

func TestIntegrationRPCBudgetTreeOps(t *testing.T) {
	m := integrationModel(t)
	p := scratch(t, m)
	src := seedN(t, m, p+"/src", 300)

	budget(t, "CopyDir(300)", measure(t, "CopyDir(300)", func() error { return m.CopyDir(p+"/src", p+"/copy") }), 5)
	budget(t, "RenameDir(300)", measure(t, "RenameDir(300)", func() error { return m.RenameDir(p+"/copy", p+"/moved") }), 6)
	got, err := m.Export(p + "/moved")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(src) {
		t.Fatalf("moved tree has %d keys, want %d", len(got), len(src))
	}
	if left, _ := m.Export(p + "/copy"); len(left) != 0 {
		t.Fatalf("rename left %d keys behind", len(left))
	}

	seedN(t, m, p+"/small", 20)
	budget(t, "RenameDir(20)", measure(t, "RenameDir(20)", func() error { return m.RenameDir(p+"/small", p+"/small2") }), 2)

	if err := m.Set(p+"/k", "v"); err != nil {
		t.Fatal(err)
	}
	budget(t, "RenameKey", measure(t, "RenameKey", func() error { return m.RenameKey(p+"/k", p+"/k2") }), 2)
	budget(t, "CopyKey", measure(t, "CopyKey", func() error { return m.CopyKey(p+"/k2", p+"/k3") }), 2)
	budget(t, "DelDir(300)", measure(t, "DelDir(300)", func() error { return m.DelDir(p + "/moved") }), 1)
}

func TestIntegrationRPCBudgetHistory(t *testing.T) {
	m := integrationModel(t)
	p := scratch(t, m)
	for i := 1; i <= 60; i++ {
		if err := m.Set(p+"/h", fmt.Sprintf("v%d", i)); err != nil {
			t.Fatal(err)
		}
		// Unrelated writes interleaved, as on a real cluster.
		if err := m.Set(p+"/noise", fmt.Sprintf("n%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	var revs []*Revision
	var trunc bool
	d := measure(t, "History(60 versions)", func() (err error) { revs, trunc, err = m.History(p+"/h", 100); return })
	if len(revs) != 60 || trunc || revs[0].Value != "v60" || revs[59].Value != "v1" || revs[59].Version != 1 {
		t.Fatalf("history = %d entries (trunc %t), newest %q oldest %q", len(revs), trunc, revs[0].Value, revs[len(revs)-1].Value)
	}
	budget(t, "History(60 versions)", d, 3)

	d = measure(t, "History(60 versions, limit 10)", func() (err error) { revs, trunc, err = m.History(p+"/h", 10); return })
	if len(revs) != 10 || !trunc || revs[0].Value != "v60" || revs[9].Value != "v51" {
		t.Fatalf("limited history = %d entries (trunc %t)", len(revs), trunc)
	}
	budget(t, "History(60 versions, limit 10)", d, 3)
}

func TestIntegrationRPCBudgetWrites(t *testing.T) {
	m := integrationModel(t)
	p := scratch(t, m)
	if err := m.Set(p+"/k", "v"); err != nil {
		t.Fatal(err)
	}
	n, _ := m.Get(p + "/k")
	budget(t, "SetKeepTTL(CAS)", measure(t, "SetKeepTTL(CAS)", func() error {
		return m.SetKeepTTL(p+"/k", "v2", n.LeaseID, n.TTL, n.ModRev)
	}), 1)
	budget(t, "SetTTL(new lease)", measure(t, "SetTTL(new lease)", func() error { return m.SetTTL(p+"/k", "v2", 300) }), 3)
	budget(t, "SetTTL(replace lease)", measure(t, "SetTTL(replace lease)", func() error { return m.SetTTL(p+"/k", "v2", 600) }), 5)
	budget(t, "MkDir", measure(t, "MkDir", func() error { return m.MkDir(p + "/d") }), 1)
	budget(t, "Del", measure(t, "Del", func() error { return m.Del(p + "/k") }), 1)
}

// v2 has no transactions, so its budget is about not doubling the requests:
// an import used to read every key before writing it. The server counts the
// HTTP requests it receives by method (etcd_http_received_total), which is
// what is compared here.
var v2HTTPRe = regexp.MustCompile(`^etcd_http_received_total\{method="([^"]+)"\} ([0-9.e+]+)$`)

func v2HTTPCounts(t *testing.T, endpoint string) map[string]int {
	t.Helper()
	resp, err := http.Get("http://" + endpoint + "/metrics")
	if err != nil {
		t.Skipf("v2 metrics unreachable (%v)", err)
	}
	defer resp.Body.Close()
	out := map[string]int{}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		if m := v2HTTPRe.FindStringSubmatch(sc.Text()); m != nil {
			v, _ := strconv.ParseFloat(m[2], 64)
			out[m[1]] += int(v)
		}
	}
	return out
}

func TestIntegrationRPCBudgetV2Import(t *testing.T) {
	m := integrationModelV2(t)
	ep := os.Getenv("ETCD_WALKER_TEST_V2_ENDPOINT")
	p := fmt.Sprintf("/etcd-walker-it/v2budget-%d", time.Now().UnixNano())
	t.Cleanup(func() { _ = m.DelDir(p) })
	if err := m.Set(p+"/k0000", "old"); err != nil {
		t.Fatal(err)
	}
	items := map[string]string{}
	for i := 0; i < 50; i++ {
		items[fmt.Sprintf("%s/k%04d", p, i)] = "new"
	}
	before := v2HTTPCounts(t, ep)
	start := time.Now()
	w, s, err := m.Import(items, false)
	if err != nil || w != 49 || s != 1 {
		t.Fatalf("import = %d/%d, %v; want 49 written, 1 skipped", w, s, err)
	}
	after := v2HTTPCounts(t, ep)
	gets, puts := after["GET"]-before["GET"], after["PUT"]-before["PUT"]
	t.Logf("v2 Import(50, 1 exists, no ow): GET=%d PUT=%d  %s", gets, puts, time.Since(start).Round(time.Millisecond))
	if gets != 0 || puts > 50 {
		t.Errorf("v2 import cost %d GETs + %d PUTs; want no reads and one write per key", gets, puts)
	}
	if n, _ := m.Get(p + "/k0000"); n == nil || n.Value != "old" {
		t.Errorf("existing key overwritten: %+v", n)
	}

	// A 150-node tree over a slow link outlasts any single request timeout.
	for i := 50; i < 150; i++ {
		items[fmt.Sprintf("%s/k%04d", p, i)] = "new"
	}
	if _, _, err := m.Import(items, true); err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	if err := m.CopyDir(p, p+"-copy"); err != nil {
		t.Fatalf("v2 copy of 150 keys: %v", err)
	}
	t.Cleanup(func() { _ = m.DelDir(p + "-copy") })
	t.Logf("v2 CopyDir(150): %s", time.Since(start).Round(time.Millisecond))
	got, _ := m.Export(p + "-copy")
	if len(got) != 150 {
		t.Errorf("copy has %d keys, want 150", len(got))
	}
}
