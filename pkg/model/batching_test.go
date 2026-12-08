package model

// Request-count and corner-case tests for the batched write paths and the
// one-round-trip reads (VPS end-to-end round, 2026-12): over a 140 ms link a
// request per key turned a 300-key import into two minutes and failed a
// 300-key directory copy on its deadline half-way through.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	clientv2 "github.com/coreos/etcd/client"
	"go.etcd.io/etcd/api/v3/mvccpb"
	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
	clientv3 "go.etcd.io/etcd/client/v3"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func nKeys(prefix string, n int) map[string]string {
	out := make(map[string]string, n)
	for i := 0; i < n; i++ {
		out[fmt.Sprintf("%s/k%04d", prefix, i)] = fmt.Sprintf("v%d", i)
	}
	return out
}

func TestModelImportBatchesWrites(t *testing.T) {
	b, kv := newTestBackend(nil)
	m := &Model{backend: b}
	w, s, err := m.Import(nKeys("/imp", 300), false)
	if err != nil || w != 300 || s != 0 {
		t.Fatalf("import = %d/%d, %v; want 300/0", w, s, err)
	}
	if kv.calls["Txn"] != 3 || kv.calls["Get"] != 0 || kv.calls["Put"] != 0 {
		t.Errorf("300 new keys cost %v; want 3 transactions and nothing else", kv.calls)
	}
	if kv.store["/imp/k0299"] != "v299" {
		t.Errorf("last key not written: %q", kv.store["/imp/k0299"])
	}
}

func TestModelImportSkipsExistingWithoutOverwrite(t *testing.T) {
	seed := map[string]string{}
	for i := 0; i < 300; i += 2 {
		seed[fmt.Sprintf("/imp/k%04d", i)] = "old"
	}
	b, kv := newTestBackend(seed)
	m := &Model{backend: b}
	w, s, err := m.Import(nKeys("/imp", 300), false)
	if err != nil || w != 150 || s != 150 {
		t.Fatalf("import = %d/%d, %v; want 150 written, 150 skipped", w, s, err)
	}
	if kv.store["/imp/k0000"] != "old" || kv.store["/imp/k0001"] != "v1" {
		t.Errorf("existing key overwritten or new key missing: %q %q", kv.store["/imp/k0000"], kv.store["/imp/k0001"])
	}
	// Each batch: one guarded attempt that finds the existing keys, one
	// retry for the rest.
	if kv.calls["Txn"] > 6 || kv.calls["Get"]+kv.calls["Put"] != 0 {
		t.Errorf("cost %v; want at most two transactions per batch", kv.calls)
	}
}

// A key created by someone else between the guard's failure and the retry
// must be skipped, never clobbered: the retry is guarded too.
func TestModelImportNeverClobbersAConcurrentCreate(t *testing.T) {
	b, kv := newTestBackend(map[string]string{"/imp/k0000": "old"})
	kv.beforeTxn = func() {
		// Arms a second hook for the retry, after the first attempt.
		kv.beforeTxn = func() { kv.store["/imp/k0002"] = "theirs" }
	}
	m := &Model{backend: b}
	w, s, err := m.Import(nKeys("/imp", 3), false)
	if err != nil {
		t.Fatal(err)
	}
	if kv.store["/imp/k0002"] != "theirs" {
		t.Errorf("concurrently created key was overwritten: %q", kv.store["/imp/k0002"])
	}
	if w != 1 || s != 2 {
		t.Errorf("import = %d written / %d skipped; want 1/2", w, s)
	}
}

// "a" and "/a/" are the same key once normalized; a transaction naming one
// key twice is refused by etcd ("duplicate key given in txn request").
func TestModelImportDedupesNormalizedKeys(t *testing.T) {
	b, kv := newTestBackend(nil)
	m := &Model{backend: b}
	w, s, err := m.Import(map[string]string{"/a/": "first", "a": "second", "//b": "x"}, true)
	if err != nil || w != 2 || s != 1 {
		t.Fatalf("import = %d/%d, %v; want 2 written, 1 skipped", w, s, err)
	}
	if kv.store["/a"] != "first" { // sorted: "/a/" < "a"
		t.Errorf("/a = %q, want the first in sorted order", kv.store["/a"])
	}
}

func TestModelImportEmptyAndAllReserved(t *testing.T) {
	b, kv := newTestBackend(nil)
	m := &Model{backend: b}
	w, s, err := m.Import(map[string]string{}, false)
	if err != nil || w != 0 || s != 0 || kv.calls["Txn"] != 0 {
		t.Fatalf("empty import = %d/%d, %v, calls %v", w, s, err, kv.calls)
	}
	w, s, err = m.Import(map[string]string{"/": "x", "/d/.dir": ""}, false)
	if err != nil || w != 0 || s != 2 || kv.calls["Txn"] != 0 {
		t.Fatalf("reserved-only import = %d/%d, %v, calls %v", w, s, err, kv.calls)
	}
}

// A cluster running with a --max-txn-ops below etcd's default refuses our
// batches; the backend must shrink them and carry on, not fail the import.
func TestV3BatchesShrinkWhenServerRefusesSize(t *testing.T) {
	b, kv := newTestBackend(nil)
	kv.txnErr = func(ops int) error {
		if ops > 32 {
			return rpctypes.ErrTooManyOps
		}
		return nil
	}
	m := &Model{backend: b}
	w, _, err := m.Import(nKeys("/imp", 100), false)
	if err != nil || w != 100 {
		t.Fatalf("import = %d, %v; want all 100 written in smaller batches", w, err)
	}
	if b.maxOps() > 32 {
		t.Errorf("batch size stayed at %d after the server refused it", b.maxOps())
	}
	if err := b.copyDir("/imp", "/copy"); err != nil || kv.store["/copy/k0099"] != "v99" {
		t.Fatalf("copy with shrunk batches: %v", err)
	}
}

func TestV3ImportErrorReportsWholeBatches(t *testing.T) {
	b, kv := newTestBackend(nil)
	boom := errors.New("etcdserver: request timed out")
	kv.txnErr = func(int) error { return boom }
	w, s, err := (&Model{backend: b}).Import(nKeys("/imp", 5), true)
	if !errors.Is(err, boom) || w != 0 || s != 0 {
		t.Fatalf("import = %d/%d, %v; want the error and nothing counted", w, s, err)
	}
	if len(kv.store) != 0 {
		t.Errorf("failed batch left writes behind: %v", kv.store)
	}
}

func TestBatchLenRespectsOpsAndBytes(t *testing.T) {
	small := func(int) int { return 100 }
	if got := batchLen(300, 128, small); got != 128 {
		t.Errorf("by count: %d, want 128", got)
	}
	if got := batchLen(5, 128, small); got != 5 {
		t.Errorf("short tail: %d, want 5", got)
	}
	big := func(int) int { return 400 << 10 } // 400 KiB values
	if got := batchLen(10, 128, big); got != 2 {
		t.Errorf("by bytes: %d, want 2 (third would pass 1 MiB)", got)
	}
	huge := func(int) int { return 3 << 20 }
	if got := batchLen(4, 128, huge); got != 1 {
		t.Errorf("oversized single op must still go alone: %d", got)
	}
}

func TestV3CopyDirBatches(t *testing.T) {
	b, kv := newTestBackend(nKeys("/src", 300))
	if err := b.copyDir("/src", "/dst"); err != nil {
		t.Fatal(err)
	}
	if kv.calls["Get"] != 1 || kv.calls["Txn"] != 3 || kv.calls["Put"] != 0 {
		t.Errorf("copy of 300 keys cost %v; want 1 read + 3 transactions", kv.calls)
	}
	if kv.store["/dst/k0123"] != "v123" || kv.store["/src/k0123"] != "v123" {
		t.Error("copy incomplete or source touched")
	}
}

func TestV3RenameDirSmallTreeIsOneTransaction(t *testing.T) {
	b, kv := newTestBackend(nKeys("/src", 20))
	if err := b.renameDir("/src", "/dst"); err != nil {
		t.Fatal(err)
	}
	if kv.calls["Get"] != 1 || kv.calls["Txn"] != 1 || kv.calls["Delete"] != 0 {
		t.Errorf("rename of 20 keys cost %v; want 1 read + 1 atomic transaction", kv.calls)
	}
	for k := range kv.store {
		if strings.HasPrefix(k, "/src/") {
			t.Fatalf("source key %s left behind", k)
		}
	}
	if len(kv.store) != 20 {
		t.Errorf("store has %d keys after rename, want 20", len(kv.store))
	}
}

func TestV3RenameDirLargeTreeMovesEverything(t *testing.T) {
	b, kv := newTestBackend(nKeys("/src", 300))
	if err := b.renameDir("/src", "/dst"); err != nil {
		t.Fatal(err)
	}
	if len(kv.store) != 300 || kv.store["/dst/k0299"] != "v299" {
		t.Fatalf("after rename: %d keys", len(kv.store))
	}
	if kv.calls["Txn"] != 3 {
		t.Errorf("rename of 300 keys used %d transactions, want 3 (the delete rides in the last)", kv.calls["Txn"])
	}
}

// A write landing in the source after it was read must not be deleted with
// it: it would be in neither tree.
func TestV3RenameDirKeepsSourceWhenItChangesMidway(t *testing.T) {
	b, kv := newTestBackend(nKeys("/src", 5))
	kv.beforeTxn = func() {
		kv.store["/src/k0001"] = "edited"
		kv.modRevs["/src/k0001"] = fakeStoreRev + 5
	}
	err := b.renameDir("/src", "/dst")
	if err == nil || !strings.Contains(err.Error(), "changed while") {
		t.Fatalf("rename over a concurrent edit = %v; want a refusal", err)
	}
	if kv.store["/src/k0001"] != "edited" || len(kv.store) != 5 {
		t.Errorf("source not left intact: %v", kv.store)
	}
}

func TestV3RenameKeyIsAtomicAndGuarded(t *testing.T) {
	b, kv := newTestBackend(map[string]string{"/a": "1"})
	if err := b.renameKey("/a", "/b"); err != nil {
		t.Fatal(err)
	}
	if _, ok := kv.store["/a"]; ok || kv.store["/b"] != "1" {
		t.Fatalf("rename result: %v", kv.store)
	}
	if kv.calls["Get"] != 1 || kv.calls["Txn"] != 1 || kv.calls["Put"]+kv.calls["Delete"] != 0 {
		t.Errorf("rename cost %v; want 1 read + 1 transaction", kv.calls)
	}

	kv.beforeTxn = func() { kv.store["/b"] = "edited"; kv.modRevs["/b"] = fakeStoreRev + 1 }
	if err := b.renameKey("/b", "/c"); err == nil {
		t.Fatal("rename over a concurrent edit succeeded")
	}
	if kv.store["/b"] != "edited" {
		t.Errorf("concurrent edit lost: %v", kv.store)
	}
	if _, ok := kv.store["/c"]; ok {
		t.Error("half-done rename: target written")
	}
}

// Renaming a key onto itself used to Put and then Delete the very same key.
func TestRenameKeyOntoItselfIsRefused(t *testing.T) {
	b, kv := newTestBackend(map[string]string{"/a": "1"})
	if err := b.renameKey("/a", "/a/"); err == nil {
		t.Error("v3: rename onto itself accepted")
	}
	if kv.store["/a"] != "1" {
		t.Errorf("v3: key lost: %v", kv.store)
	}
	api := &fakeKeysAPI{gets: map[string]*clientv2.Response{"/a": {Node: &clientv2.Node{Key: "/a", Value: "1"}}}}
	b2 := &v2Backend{api: api, timeout: time.Second}
	if err := b2.renameKey("/a", "a"); err == nil {
		t.Error("v2: rename onto itself accepted")
	}
	if len(api.deletes) != 0 {
		t.Errorf("v2: deleted %v", api.deletes)
	}
}

func TestV3GetIsOneRoundTrip(t *testing.T) {
	b, kv := newTestBackend(map[string]string{"/k": "v", "/d/x": "1"})
	for _, tc := range []struct {
		key    string
		dir    bool
		absent bool
	}{{"/k", false, false}, {"/d", true, false}, {"/nope", false, true}} {
		kv.calls = map[string]int{}
		n, err := b.get(tc.key, 0)
		if tc.absent {
			if err == nil {
				t.Errorf("%s: found %+v", tc.key, n)
			}
		} else if err != nil || n.IsDir != tc.dir || n.ClusterId != "42" {
			t.Errorf("%s: %+v, %v", tc.key, n, err)
		}
		if kv.calls["Txn"] != 1 || kv.calls["Get"] != 0 {
			t.Errorf("%s cost %v; want a single transaction", tc.key, kv.calls)
		}
	}
	if n, _ := b.get("/k", 0); n.Value != "v" || n.ModRev != fakeModRev {
		t.Errorf("key read lost its value or metadata: %+v", n)
	}
}

// A role that may read the key but not the prefix below it is refused the
// combined read; it must still be able to read the key.
func TestV3GetFallsBackWhenThePrefixIsForbidden(t *testing.T) {
	b, kv := newTestBackend(map[string]string{"/k": "v", "/d/x": "1"})
	kv.txnErr = func(int) error { return rpctypes.ErrPermissionDenied }
	n, err := b.get("/k", 0)
	if err != nil || n.Value != "v" {
		t.Fatalf("get with prefix denied = %+v, %v", n, err)
	}
	if n, err := b.get("/d", 0); err != nil || !n.IsDir {
		t.Fatalf("dir get with prefix denied = %+v, %v", n, err)
	}
	kv.txnErr = func(int) error { return errors.New("connection refused") }
	if _, err := b.get("/k", 0); err == nil {
		t.Error("a transport error must not be papered over by the fallback")
	}
}

// ---- history via a replaying watch ---------------------------------------

// replayWatcher serves a key's writes from a revision on, like etcd's
// watch with WithRev; below compactRev it answers with CompactRevision.
type replayWatcher struct {
	events     []*mvccpb.KeyValue // ascending ModRevision
	compactRev int64
	starts     []int64
	failWith   error
}

func (w *replayWatcher) Watch(ctx context.Context, key string, opts ...clientv3.OpOption) clientv3.WatchChan {
	start := clientv3.OpGet(key, opts...).Rev()
	w.starts = append(w.starts, start)
	out := make(chan clientv3.WatchResponse, 1)
	go func() {
		defer close(out)
		var resp clientv3.WatchResponse
		switch {
		case w.failWith != nil:
			resp.Canceled = true
		case start < w.compactRev:
			resp.CompactRevision = w.compactRev
		default:
			for _, kv := range w.events {
				if kv.ModRevision >= start {
					resp.Events = append(resp.Events, &clientv3.Event{Type: clientv3.EventTypePut, Kv: kv})
				}
			}
		}
		select {
		case out <- resp:
		case <-ctx.Done():
			return
		}
		<-ctx.Done() // a watch stays open until cancelled
	}()
	return out
}
func (w *replayWatcher) RequestProgress(context.Context) error { return nil }
func (w *replayWatcher) Close() error                          { return nil }

// historyBackend seeds n versions of /h at revisions 10, 20, ... and a
// watcher able to replay them.
func historyBackend(n int) (*v3Backend, *fakeKV, *replayWatcher) {
	b, kv := newTestBackend(nil)
	var entries []fakeRev
	w := &replayWatcher{}
	for i := 1; i <= n; i++ {
		e := fakeRev{rev: int64(10 * i), version: int64(i), value: fmt.Sprintf("v%d", i)}
		entries = append(entries, e)
		w.events = append(w.events, &mvccpb.KeyValue{Key: []byte("/h"), Value: []byte(e.value),
			CreateRevision: 10, ModRevision: e.rev, Version: e.version})
	}
	seedHistory(kv, "/h", entries...)
	b.watcher = w
	return b, kv, w
}

func TestV3HistoryByReplayIsOneReadAndOneWatch(t *testing.T) {
	b, kv, w := historyBackend(60)
	revs, trunc, err := b.history("/h", 100)
	if err != nil || trunc || len(revs) != 60 {
		t.Fatalf("history = %d entries (trunc %t), %v", len(revs), trunc, err)
	}
	if revs[0].Value != "v60" || revs[59].Value != "v1" || revs[59].Version != 1 {
		t.Errorf("order wrong: newest %q oldest %q", revs[0].Value, revs[59].Value)
	}
	if kv.calls["Get"] != 1 || len(w.starts) != 1 || w.starts[0] != 10 {
		t.Errorf("cost %v Gets + watches from %v; want 1 read and 1 watch from the creation", kv.calls["Get"], w.starts)
	}
}

func TestV3HistoryByReplayHonorsLimit(t *testing.T) {
	b, kv, _ := historyBackend(60)
	revs, trunc, err := b.history("/h", 10)
	if err != nil || !trunc || len(revs) != 10 || revs[0].Value != "v60" || revs[9].Value != "v51" {
		t.Fatalf("limited history = %d entries (trunc %t), %v", len(revs), trunc, err)
	}
	if kv.calls["Get"] != 1 {
		t.Errorf("limited replay walked anyway: %d reads", kv.calls["Get"])
	}
}

// Compacted past the creation: replay from the compaction point, then walk
// once more for the value that was live at it — the same history the
// revision-by-revision walk returns.
func TestV3HistoryByReplayAfterCompaction(t *testing.T) {
	b, kv, w := historyBackend(10) // revisions 10..100
	kv.compactRev = 55
	w.compactRev = 55
	revs, _, err := b.history("/h", 100)
	if err != nil {
		t.Fatal(err)
	}
	// Replay gives v6..v10 (revs 60..100); the walk adds v5 (live at 55),
	// then hits compaction.
	if len(revs) != 6 || revs[0].Value != "v10" || revs[5].Value != "v5" {
		var got []string
		for _, r := range revs {
			got = append(got, r.Value)
		}
		t.Fatalf("history after compaction = %v", got)
	}
	if len(w.starts) != 2 || w.starts[1] != 55 {
		t.Errorf("watch starts = %v; want a restart at the compaction point", w.starts)
	}
}

func TestV3HistoryFallsBackToWalk(t *testing.T) {
	// A failing watch.
	b, kv, w := historyBackend(5)
	w.failWith = errors.New("watch canceled")
	revs, _, err := b.history("/h", 100)
	if err != nil || len(revs) != 5 || revs[4].Value != "v1" {
		t.Fatalf("fallback history = %d, %v", len(revs), err)
	}
	if kv.calls["Get"] != 5 {
		t.Errorf("fallback walk made %d reads, want 5", kv.calls["Get"])
	}

	// A span too long to make the server replay: the key was created long
	// before the current store revision.
	b, kv, w = historyBackend(3)
	for _, e := range w.events {
		e.CreateRevision = 1
	}
	kv.hist["/h"][0].rev = 1
	b.cli = &spanKV{fakeKV: kv, rev: historyWatchSpan + 100}
	revs, _, err = b.history("/h", 100)
	if err != nil || len(revs) != 3 {
		t.Fatalf("long-span history = %d, %v", len(revs), err)
	}
	if len(w.starts) != 0 {
		t.Errorf("replayed a span of %d revisions", historyWatchSpan+100)
	}
}

// spanKV reports a store revision far past the key's creation.
type spanKV struct {
	*fakeKV
	rev int64
}

func (s *spanKV) Get(ctx context.Context, key string, opts ...clientv3.OpOption) (*clientv3.GetResponse, error) {
	r, err := s.fakeKV.Get(ctx, key, opts...)
	if r != nil {
		h := *r.Header
		h.Revision = s.rev
		r.Header = &h
	}
	return r, err
}

// ---- v2 ------------------------------------------------------------------

// importKeysAPI refuses creates of keys it already holds, like the v2
// server's prevExist=false.
type importKeysAPI struct {
	*fakeKeysAPI
	existing map[string]bool
}

func (f *importKeysAPI) Set(ctx context.Context, key, value string, opts *clientv2.SetOptions) (*clientv2.Response, error) {
	if opts != nil && opts.PrevExist == clientv2.PrevNoExist && f.existing[key] {
		return nil, clientv2.Error{Code: clientv2.ErrorCodeNodeExist, Message: "Key already exists"}
	}
	return f.fakeKeysAPI.Set(ctx, key, value, opts)
}

func (f *importKeysAPI) Get(ctx context.Context, key string, opts *clientv2.GetOptions) (*clientv2.Response, error) {
	panic("import must not read before writing: " + key)
}

func TestV2ImportUsesCreateInsteadOfReadThenWrite(t *testing.T) {
	api := &importKeysAPI{fakeKeysAPI: &fakeKeysAPI{}, existing: map[string]bool{"/b": true}}
	m := &Model{backend: &v2Backend{api: api, timeout: time.Second}}
	w, s, err := m.Import(map[string]string{"/a": "1", "/b": "2", "/c": "3"}, false)
	if err != nil || w != 2 || s != 1 {
		t.Fatalf("import = %d/%d, %v; want 2 written, 1 skipped", w, s, err)
	}
	if len(api.sets) != 2 {
		t.Errorf("sets = %+v", api.sets)
	}
	w, s, err = m.Import(map[string]string{"/b": "2"}, true)
	if err != nil || w != 1 || s != 0 || api.sets[len(api.sets)-1].opts != nil {
		t.Fatalf("overwrite import = %d/%d, %v, opts %+v", w, s, err, api.sets[len(api.sets)-1].opts)
	}
}

// slowKeysAPI makes every request take d, like a high-latency link, and
// records the longest deadline a write was given.
type slowKeysAPI struct {
	*fakeKeysAPI
	d           time.Duration
	maxDeadline time.Duration
}

func (f *slowKeysAPI) Set(ctx context.Context, key, value string, opts *clientv2.SetOptions) (*clientv2.Response, error) {
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) > f.maxDeadline {
		f.maxDeadline = time.Until(dl)
	}
	select {
	case <-time.After(f.d):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return f.fakeKeysAPI.Set(ctx, key, value, opts)
}

// v2 copies a tree one node per request; the whole copy may take far longer
// than any single request's timeout and must still finish. It used to run
// every write under one shared 20 s deadline, which a 300-node tree over a
// 140 ms link exhausted half-way: each write now gets its own timeout.
func TestV2CopyDirOutlastsThePerRequestTimeout(t *testing.T) {
	nodes := clientv2.Nodes{}
	for i := 0; i < 30; i++ {
		nodes = append(nodes, &clientv2.Node{Key: fmt.Sprintf("/src/k%02d", i), Value: "v"})
	}
	api := &slowKeysAPI{d: 5 * time.Millisecond, fakeKeysAPI: &fakeKeysAPI{gets: map[string]*clientv2.Response{
		"/src": {Node: &clientv2.Node{Key: "/src", Dir: true, Nodes: nodes}},
	}}}
	// Per-request timeout 50 ms; the copy takes ~155 ms in total.
	b := &v2Backend{api: api, timeout: 50 * time.Millisecond}
	if err := b.copyDir("/src", "/dst"); err != nil {
		t.Fatalf("copy failed: %v", err)
	}
	if len(api.sets) != 31 || api.setFor("/dst/k29") == nil {
		t.Errorf("copied %d nodes", len(api.sets))
	}
	if api.maxDeadline > b.timeout {
		t.Errorf("a write ran under a %s deadline; want its own %s", api.maxDeadline, b.timeout)
	}
}

// A batch refused for its byte size (a cluster with a low
// --max-request-bytes) shrinks like one refused for its op count.
func TestV3BatchesShrinkWhenRequestTooLarge(t *testing.T) {
	b, kv := newTestBackend(nil)
	kv.txnErr = func(ops int) error {
		if ops > 10 {
			return rpctypes.ErrRequestTooLarge
		}
		return nil
	}
	w, _, err := (&Model{backend: b}).Import(nKeys("/imp", 50), true)
	if err != nil || w != 50 {
		t.Fatalf("import = %d, %v; want all 50 in smaller batches", w, err)
	}
}

// Guarded imports repeat each key three times in the request; long keys
// must make the batches smaller.
func TestV3GuardedImportBudgetsKeysThrice(t *testing.T) {
	b, kv := newTestBackend(nil)
	long := strings.Repeat("x", 4000)
	items := map[string]string{}
	for i := 0; i < 128; i++ {
		items[fmt.Sprintf("/imp/%s%04d", long, i)] = "v"
	}
	if _, _, err := (&Model{backend: b}).Import(items, false); err != nil {
		t.Fatal(err)
	}
	// 128 × (3 × ~4 KiB) ≈ 1.5 MiB: must not fit one 1 MiB batch.
	if kv.calls["Txn"] < 2 {
		t.Errorf("a ~1.5 MiB guarded import went out as %d transaction(s)", kv.calls["Txn"])
	}
}

// ---- scoped roles ----------------------------------------------------------

// errGetKV fails every Get with err.
type errGetKV struct {
	*fakeKV
	err error
}

func (k *errGetKV) Get(context.Context, string, ...clientv3.OpOption) (*clientv3.GetResponse, error) {
	return nil, k.err
}

// A role scoped to a prefix (readwrite /app/) may not read "/". The probe
// used to treat that as a failed connection, so such users could not start
// the walker at all. A refusal of the credentials themselves must still fail.
func TestV3ProbeAcceptsAScopedRole(t *testing.T) {
	b := &v3Backend{cli: &errGetKV{fakeKV: newFakeKV(), err: rpctypes.ErrPermissionDenied}, timeout: time.Second}
	if err := b.probe(); err != nil {
		t.Errorf("probe with a role that cannot read / = %v; want reachable", err)
	}
	for _, refused := range []error{rpctypes.ErrUserEmpty, rpctypes.ErrAuthFailed, errors.New("connection refused")} {
		b.cli = &errGetKV{fakeKV: newFakeKV(), err: refused}
		if err := b.probe(); err == nil {
			t.Errorf("probe accepted %v", refused)
		}
	}
}

// scopedKV denies every read outside allowed (a prefix), like etcd's RBAC.
type scopedKV struct {
	*fakeKV
	allowed string
}

func (k *scopedKV) Get(ctx context.Context, key string, opts ...clientv3.OpOption) (*clientv3.GetResponse, error) {
	if !strings.HasPrefix(key, k.allowed) {
		return nil, rpctypes.ErrPermissionDenied
	}
	return k.fakeKV.Get(ctx, key, opts...)
}

func (k *scopedKV) Txn(ctx context.Context) clientv3.Txn {
	return &deniedTxn{}
}

type deniedTxn struct{}

func (t *deniedTxn) If(...clientv3.Cmp) clientv3.Txn  { return t }
func (t *deniedTxn) Then(...clientv3.Op) clientv3.Txn { return t }
func (t *deniedTxn) Else(...clientv3.Op) clientv3.Txn { return t }
func (t *deniedTxn) Commit() (*clientv3.TxnResponse, error) {
	return nil, rpctypes.ErrPermissionDenied
}

// A role on "/app/" may not read the key "/app", yet "/app" is its own
// directory: jumping there must resolve it rather than report "not found".
func TestV3GetResolvesTheScopedDirectory(t *testing.T) {
	kv := newFakeKV()
	kv.store["/app/a"] = "1"
	b := &v3Backend{cli: &scopedKV{fakeKV: kv, allowed: "/app/"}, timeout: time.Second}
	n, err := b.get("/app", 0)
	if err != nil || !n.IsDir {
		t.Fatalf("get /app = %+v, %v; want the directory", n, err)
	}
	if _, err := b.get("/other", 0); !isPermissionDenied(err) {
		t.Errorf("get outside the scope = %v; want the permission error", err)
	}
	if n, err := b.get("/app/a", 0); err != nil || n.Value != "1" {
		t.Errorf("key inside the scope = %+v, %v", n, err)
	}
}

// Review finding: compaction past the key's live version left nothing to
// replay, yet the replay restarted at the compaction point and sat on a
// silent watch until its 2×timeout expired — a ~10 s stall on History.
func TestV3HistoryReplayGivesUpWhenCompactedPastTheKey(t *testing.T) {
	b, kv, w := historyBackend(10) // revisions 10..100
	b.timeout = 2 * time.Second
	kv.compactRev = 150
	w.compactRev = 150
	start := time.Now()
	revs, _, err := b.history("/h", 100)
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > b.timeout {
		t.Errorf("history took %v: the replay waited on a watch that cannot deliver", took)
	}
	if len(w.starts) != 1 {
		t.Errorf("watch starts = %v; want no restart past the live version", w.starts)
	}
	if len(revs) != 1 || revs[0].Value != "v10" {
		t.Errorf("history = %d entries; want just the live version", len(revs))
	}
}

// VPS round 5, low-limit server (--max-request-bytes=65536): a batch past
// the server's gRPC receive limit is refused before etcd sees it, with a
// ResourceExhausted error the shrinking did not recognise — the whole
// import failed. It must shrink, and a single value too big for the server
// must fail naming that key, not its batch's first.
func TestV3BatchesShrinkWhenGRPCRefusesTheMessage(t *testing.T) {
	b, kv := newTestBackend(nil)
	tooBig := status.Error(codes.ResourceExhausted, "grpc: received message larger than max (922479 vs. 589824)")
	kv.txnErr = func(ops int) error {
		if ops > 4 {
			return tooBig
		}
		return nil
	}
	w, _, err := (&Model{backend: b}).Import(nKeys("/imp", 20), false)
	if err != nil || w != 20 {
		t.Fatalf("import = %d, %v; want all 20 in smaller batches", w, err)
	}

	b, kv = newTestBackend(nil)
	kv.txnErr = func(int) error { return tooBig }
	_, _, err = (&Model{backend: b}).Import(nKeys("/imp", 3), true)
	if err == nil || !strings.Contains(err.Error(), "/imp/k0000:") {
		t.Fatalf("err = %v; want the single refused key named", err)
	}
}
