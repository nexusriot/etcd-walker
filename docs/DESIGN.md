# Etcd-walker — Design & Architecture

This document describes how `etcd-walker` is put together: what each
package does, how they cooperate at runtime, and the rationale behind the
main design choices. It is aimed at contributors and at users who want to
understand the tool deeply enough to extend it.

For end-user documentation see [README.md](../README.md) (quick start) and
[CONFIGURE.md](CONFIGURE.md) (configuration, flags, hotkeys and feature
reference).

---

## 1. High-level overview

`etcd-walker` is a single-binary, terminal-UI application written in Go
that lets a human operator browse and edit an etcd key-value store as if
it were a hierarchical filesystem. It supports both etcd v2 (HTTP) and
etcd v3 (gRPC) clusters behind a single uniform UI.

Internally the program follows a classic **MVC** decomposition:

```
                  ┌──────────────┐
   keyboard ──►   │  Controller  │   ◄── tview events
                  └──────┬───────┘
                         │
            ┌────────────┴────────────┐
            ▼                         ▼
      ┌──────────┐               ┌─────────┐
      │  Model   │ ── etcd ─►    │  View   │ ── tview/tcell ─► terminal
      └──────────┘               └─────────┘
```

* **Model** — talks to etcd through a `backend` interface that has two
  implementations (`v2Backend`, `v3Backend`).
* **View** — owns the `tview` application, the list/details panes and the
  modal dialogs. It exposes plain `tview` widgets; it does not know
  anything about etcd.
* **Controller** — holds navigation state (current directory, cursor
  positions, injected nodes), wires keyboard events to model operations
  and refreshes the view.

Cross-cutting concerns live in small support packages: configuration
loading (`pkg/config`), the single-sourced version (`pkg/version`) and
clipboard / OSC52 handling (`pkg/util/clip`).

---

## 2. Repository layout

```
etcd-walker/
├── cmd/etcd-walker/
│   ├── main.go              entry point: flags + config → Controller
│   └── main_test.go         flag-wrapper semantics
│
├── pkg/
│   ├── config/              JSON config loader
│   │   ├── config.go
│   │   └── config_test.go
│   ├── model/               etcd abstraction (v2 / v3 behind one iface)
│   │   ├── model.go
│   │   ├── watch.go            Watch/Ping for live mode, ConflictError (§15)
│   │   ├── cas_watch_test.go   CAS saves + watch/ping against fakes (§15)
│   │   ├── tls_test.go         explainTLS against throwaway TLS servers
│   │   ├── tls_downgrade_test.go no cleartext fallback, half keypairs refused (B-35)
│   │   ├── setttl_cas_test.go  conditional TTL writes (B-37)
│   │   ├── create_test.go      Create is one conditional write (B-39, B-40)
│   │   ├── dirsummary_test.go  bounded directory counts, childPath (B-38)
│   │   ├── v3backend_test.go   in-memory fakeKV exercises the v3 backend
│   │   ├── v2backend_test.go   fake KeysAPI exercises the v2 backend
│   │   ├── model_test.go       Model→backend delegation wiring
│   │   ├── integration_test.go `integration`-tagged, needs a real etcd
│   │   ├── integration_live_test.go `integration`: CAS/Watch/Ping on v3 and v2
│   │   ├── batching_test.go    request counts + corner cases of batched writes (§5.7)
│   │   ├── rpc_budget_integration_test.go `integration`: per-op cost from server metrics
│   │   ├── corner_integration_test.go `integration`: odd keys, big values, batch limits
│   │   ├── scoped_auth_integration_test.go `integration`: prefix-scoped and one-key users
│   │   ├── target_free_integration_test.go `integration`: writes refuse taken targets (B-40)
│   │   └── helpers_test.go
│   ├── controller/          UI state + keybindings + business glue
│   │   ├── controller.go
│   │   ├── history.go          revision-history viewer (picker/detail/diff/restore)
│   │   ├── journal.go          session journal + dry-run model decorator
│   │   ├── timetravel.go       revision picker + pinning a pane to the past
│   │   ├── panes.go            two-pane state swap + cross-pane copy/move
│   │   ├── snapshot.go         undo snapshots for recursive deletes
│   │   ├── live.go             live refresh: watches, coalescing, health (§15)
│   │   ├── controller_test.go  fakeModel + headless tview drive the flows
│   │   ├── history_test.go
│   │   ├── journal_test.go
│   │   ├── policy_test.go
│   │   ├── timetravel_test.go
│   │   ├── panes_test.go
│   │   ├── snapshot_test.go
│   │   ├── live_test.go        live refresh + conflict resolution
│   │   ├── gaps_test.go        coverage-gap round: search, TTL, find, dialogs
│   │   ├── version_test.go     header/version wiring
│   │   ├── integration_test.go `integration`-tagged: delete/restore + history
│   │   ├── flows_test.go       dialog flows driven headlessly (create/dup/jump)
│   │   ├── focus_test.go       cursor-burst coalescing of details reads (B-31)
│   │   ├── request_budget_test.go model calls per UI action (§5.7)
│   │   ├── dirsummary_test.go  directory details from DirSummaryAt
│   │   ├── protect_tree_test.go subtree ops vs protected prefixes below them (B-41)
│   │   ├── target_free_test.go create/rename/duplicate/F5 onto taken targets (B-40)
│   │   └── helpers_test.go
│   ├── view/                tview-based TUI rendering
│   │   ├── view.go
│   │   └── view_test.go        layout + focus (a lost focus kills every binding)
│   ├── version/             the single source of the version (§9.3)
│   │   ├── version.go
│   │   └── version_test.go     line shape + packaging derive from it
│   └── util/clip/           clipboard with OSC52 fallback
│       ├── clip.go
│       └── clip_test.go
│
├── test/e2e/                tmux-driven end-to-end suite + docker compose (§15.3),
│                            perf.py: per-action request profile of the TUI (§10a),
│                            integration.sh: the Go integration suite on its own
│                            compose clusters (`make test-integration`)
├── .github/workflows/ci.yml  gofmt/vet/staticcheck/test/-race, cross-build, etcd, e2e
├── resources/               README / docs screenshots (captured from the real binary)
├── tools/screenshots/       regenerates them: drive the TUI in tmux, render ANSI → PNG
├── examples/                import-sample.json for the JSON import feature
├── DEBIAN/                  Debian packaging metadata
├── packaging/               release builder image, rpm spec, FreeBSD pkg writer,
│                            Windows NSIS installer script (§10)
├── Makefile                 cross-build matrix + deb/rpm/FreeBSD packages (preferred)
├── build-deb.sh             builds an amd64/arm64 .deb (legacy helper)
├── build-deb-arm64.sh       thin wrapper: build-deb.sh arm64
├── dist/                    Makefile binary build output (git-ignored)
├── go.mod / go.sum
├── LICENSE
├── README.md                quick start
└── docs/
    ├── CONFIGURE.md         configuration, flags, hotkeys, feature reference
    ├── DESIGN.md            this document
    └── ROADMAP.md           prioritized feature backlog
```

The codebase is intentionally small and flat — mostly one production file
per package. The exceptions keep self-contained flows out of the large main
files: `pkg/model/watch.go` (live-mode watch/ping and the CAS conflict type,
§15), and in `pkg/controller` `history.go` (the revision-history screens),
`journal.go` (the session journal and its model decorator), `timetravel.go`,
`panes.go`, `snapshot.go` (§14) and `live.go` (§15). Tests are grouped by
feature rather than strictly one per file (`watch.go`, for instance, is
covered by `cas_watch_test.go`), so newcomers can still read a package
end-to-end in a single sitting.

---

## 3. Runtime startup flow

The boot sequence ([cmd/etcd-walker/main.go](../cmd/etcd-walker/main.go)) is:

1. `registerFlags(flag.CommandLine)` declares every flag and returns them
   bundled as a `cliFlags`. The typed wrappers (`stringFlag`, `boolFlag`)
   record whether each flag was explicitly given, which is what makes "CLI
   overrides config" precise per field; `boolFlag.IsBoolFlag` is what lets
   `-read-only` be written bare. Registration and bundling are one function
   on purpose — see B-17 in §12.
2. Parse `flag.Parse()`; `-version` prints the version string and exits
   here.
3. Call `config.Load(path)` to read the JSON file. Missing file is **not**
   an error; `Load` returns `(nil, nil)` so the program just keeps the
   defaults. A file that exists but cannot be read or parsed stops startup
   with exit status 2 (B-36): it may be the file that sets `read_only` or
   `protected_prefixes`, so carrying on with the defaults would be the unsafe
   guess.
4. Hand the config and the flag bundle to `resolve()`, which seeds the
   hard-coded defaults (host `127.0.0.1`, port `2379`, protocol `auto`; the
   5 s timeout default is applied by the model when `TimeoutSeconds` is 0),
   applies the config-file values and then overlays any explicitly-set CLI
   flag. It returns the `model.Options` (how to reach the cluster), the
   `controller.Policy` (what this session may do to it — see §13) and a
   `session` (debug, dual pane, live).
5. `controller.NewController(opts, policy)`, then `SetDualPane` and
   `SetLive` from the session.
6. `ctrl.Run()` enters the tview main loop and blocks until the user
   quits.

This three-tier precedence (defaults → file → flags) is applied
field-by-field, so a partial config (e.g. only `tls_enabled`) combines
cleanly with a partial set of CLI flags. It lives in `resolve()` rather than
inline in `main()` precisely so it can be tested: ~20 fields each needing
"config unless the flag was set" is exactly the shape where a copy-paste
lands a value in the wrong field and nothing complains (§10a).

---

## 4. Package: `pkg/config`

[pkg/config/config.go](../pkg/config/config.go) defines:

* `DefaultPath = "/etc/etcd-walker/config.json"` — the system-wide
  location.
* `type Config` — the JSON schema. All fields are tagged with `json:"…"`
  so the file uses snake_case (`tls_enabled`, `timeout_seconds`) while the
  Go code uses Go-idiomatic CamelCase.
* `Load(path string) (*Config, error)` — `Stat`s the file, returns
  `(nil, nil)` for `ENOENT`, refuses directories, and otherwise
  `json.Unmarshal`s the bytes.

Design notes:

* The package has **no dependencies** beyond the standard library — it
  can be imported from anywhere without dragging tview/tcell with it.
* The "missing file is not an error" contract is what allows `etcd-walker`
  to run as a self-contained binary in a fresh container with just CLI
  flags.

---

## 5. Package: `pkg/model`

This is the only package that imports the etcd client libraries. It hides
the v2/v3 split behind a single `Model` type so the controller never has
to branch on protocol.

### 5.1 The `backend` interface

```go
type backend interface {
    proto() string
    probe() error
    ls(dir string, rev int64) ([]*Node, error)
    get(path string, rev int64) (*Node, error)
    revision() (int64, error)
    set(path, value string) error
    setTTL(path, value string, ttlSeconds, leaseID, expectModRev int64) error // CAS when expectModRev > 0
    dirSummary(dir string, rev int64, sample int) (DirSummary, error)   // bounded child counts
    setKeep(path, value string, leaseID, ttlSeconds, expectModRev int64) error // CAS when expectModRev > 0 (§15.2)
    mkdir(path string) error
    del(path string) error
    deldir(path string) error
    renameDir(oldPath, newPath string) error
    renameKey(oldPath, newPath string) error
    copyKey(src, dst string) error
    copyDir(srcDir, dstDir string) error
    search(dir, query string, inValues bool, limit int, rev int64) ([]*Node, bool, error)
    history(key string, limit int) ([]*Revision, bool, error)
    authStatus() (enabled bool, known bool, err error)
    export(dir string, rev int64) (map[string]string, error)
    importItems(items []kvPair, overwrite bool) (written, skipped int, err error)
    watch(ctx context.Context, dir string) <-chan WatchEvent        // live mode (§15.1)
}
```

Every read carries a revision (`0` = as of now) rather than coming in live
and historical variants: with two spellings, a caller browsing the past
could reach live data by picking the wrong method name, and the result
would look plausible. See §14.1.

Two implementations satisfy it:

* `v3Backend` — wraps `go.etcd.io/etcd/client/v3`. It holds four handles: a
  `clientv3.KV` (get/put/delete/range), a `clientv3.Watcher` (live mode,
  §15.1), a `lessor` (a three-method narrowing
  of `clientv3.Lease` — `Grant`/`Revoke`/`TimeToLive` — that
  `*clientv3.Client` satisfies in production and a `fakeLessor` satisfies in
  tests), and the full `*clientv3.Client` for `Auth.AuthStatus` and `Close`.
  It also keeps the dial address and TLS config so a failed probe can be
  explained by a direct handshake (`explainTLS`, B-23). Half a client
  keypair (`TLSCertFile` without `TLSKeyFile`, or the reverse) is refused
  rather than silently dropped (B-35).
  Splitting the lease methods out is what made the B-1 fix testable (§12).
  Speaks gRPC, supports auth and TLS. `close()` releases the client;
  `NewModel` calls it on any path that abandons a dialled backend, so a
  failed probe does not leave a gRPC reconnect loop running.
* `v2Backend` — wraps `github.com/coreos/etcd/client` (`clientv2.KeysAPI`),
  speaks HTTP. Username/password are passed through as HTTP basic auth;
  the TLS knobs are ignored (the endpoint is always `http://`).

Most exported `Model` methods are 1:1 wrappers over the interface. A few are
worth calling out:

* `Model.Import(items, overwrite)` — a key/value bulk write. The model
  normalizes the keys (sorted, so the order is reproducible), counts the root
  path, the reserved `.dir` marker (the same guard `create()` applies, and
  symmetric with `export`, which omits markers) and keys that normalize onto
  one already taken (`a` and `/a/`) as skipped, and hands the rest to the
  backend's `importItems`. v3 writes them in batched transactions (§5.7): in
  skip mode each batch is guarded by `CreateRevision = 0` on every key and
  its `Else` branch reports which keys exist, so those are skipped and the
  rest retried — still guarded, so a key created meanwhile is skipped, never
  clobbered. v2 has no transactions: one create (`prevExist=false`) per key,
  the server's "already exists" being the skip — no read first.
* `Model.SetTTL(key, value, ttlSeconds)` — pass-through to `setTTL`; sets or
  clears a key's expiry (see §5.5).
* `Model.SetTTLAt(key, value, ttlSeconds, leaseID, expectModRev)` — the
  conditional form the TTL dialog uses: the write applies only if the key is
  still at `expectModRev` (v3 `Txn` compare, v2 `PrevIndex`), else a
  `*ConflictError` and nothing written. Passing the lease the caller already
  read spares v3 its own read of the old lease.
* `Model.DirSummaryAt(dir, rev)` — child counts for the details pane in one
  bounded request (§5.7).
* `Model.SetKeepTTL(key, value, leaseID, ttlSeconds, expectModRev)` —
  pass-through to `setKeep`; writes a new value while keeping the key's
  existing expiry (see §5.5). A non-zero `expectModRev` makes it a
  compare-and-swap that fails with `*ConflictError` (§15.2).
* `Model.Search(dir, query, inValues, limit)` — recursive, case-insensitive
  substring search over full key paths (and values when `inValues`); returns
  at most `limit` nodes plus a truncation flag. On v3 the sweep is keys-only
  unless values are being searched.
* `Model.History(key, limit)` — the stored versions of a key, newest first
  (v3 only; see §5.6). Returns `[]*Revision` plus a limit-truncation flag.
* `Model.Create(path, value, isDir)` — a new key or directory, only where
  nothing is yet: one request (v3 `Txn` comparing that neither the key nor
  anything under `path/` exists; v2 a create with `prevExist=false`). A taken
  path is `*ExistsError`. `CopyKey` and `RenameKey` write their target the same
  create-only way, so none of the three needs a read first.
* `Model.CopyKey` / `Model.CopyDir` — duplicate a key or a whole subtree,
  carrying leases (v3) / TTLs (v2) along; overlapping source/target is
  rejected by `copyDirGuard`. Renames reuse the same copy machinery
  (`copyPrefix` on v3, `copyTree` on v2) and add the delete. On v3 the copy
  is batched (§5.7) and a move deletes the source only if no key under it
  was written since it was read (a concurrent delete is not caught, L-13) (`ModRevision(prefix) < readRev+1`, checked by
  the transaction that carries the delete); a tree that fits one transaction
  moves atomically. `renameKey` is one guarded transaction (put new, delete
  old, if the old key's ModRevision is unchanged) and refuses a rename onto
  the same key, which used to put and then delete it.
* `probe()` — cheap reachability/auth check used by `NewModel`: a keys-only
  `limit=1` range on v3, a non-recursive root listing on v2 — so startup
  never pulls the whole keyspace.

`authStatus()` returns a `(enabled, known, err)` triple rather than a string
so the controller can distinguish "auth is off" from "couldn't determine"
and render the header label (`ON` / `OFF` / `?`) accordingly. Every arm of
`NewModel` — `v3`, both halves of `auto`, and `v2` — runs its connected
backend through the `authLabelOf` helper, so the label is populated in every
mode and `v2Backend.authStatus` is live in production. It used not to be:
only the explicit-`v3` arm called it, which is finding B-2 in §12.

### 5.2 Protocol selection

`model.NewModel(opts)` honours `opts.Protocol`:

* `"v3"` — build a v3 backend; a probe error is returned as-is (the
  controller adds a credentials hint when etcd reports an empty user name).
* `"v2"` — build a v2 backend.
* `"auto"` (default) — try v3 first. A v3 probe refused for missing
  credentials stops there with a hint to set `--username`/`--password`
  (falling back would only hide the real problem); any other v3 failure
  falls back to v2. The chosen protocol is exposed via `Model.ProtocolVersion()` so
  the controller can show it in the header.

All three arms validate connectivity with the backend's `probe()` (§5.1)
before returning, so a bad endpoint fails fast at startup instead of on the
first listing.

### 5.3 Synthetic directories on v3

etcd v3 has no native concept of a directory: keys are flat. To present a
hierarchy `etcd-walker` adopts two conventions:

* When listing under `prefix/`, any key whose remaining path contains a
  `/` is rendered as a **synthetic** subdirectory.
* `mkdir(p)` writes a marker key `p/.dir` so that an "empty directory"
  can exist; v3 `ls` drops `.dir` markers from the listing itself, and `export()`/`search()` skip them too. `model.IsReservedName`
  lets the controller refuse creating a key literally named `.dir`, which
  would otherwise be invisible and make its parent a phantom directory.

This keeps the v2 and v3 user experiences indistinguishable.

`ls` on v3 is **keys-only** (`clientv3.WithKeysOnly`): a listing needs names
to build the level, and the details pane re-reads the focused key anyway
(§7.3), so values never cross the wire for browsing. `Node.Value` is empty
in listings by contract.

### 5.4 TLS and timeouts

For v3, `Options.TLSEnabled`, `TLSCAFile`, `TLSCertFile`, `TLSKeyFile`
and `TLSSkipVerify` are folded into a `*tls.Config` and attached to the
gRPC dial options. TLS never falls back to cleartext (B-35): with TLS
enabled `NewModel` refuses `-protocol v2`, and `auto` reports the failed v3
connection instead of trying v2, which would send the session and any
credentials unencrypted. `TimeoutSeconds` (default 5) becomes the
`DialTimeout` and the per-request `context.WithTimeout` budget so a
broken server cannot hang the UI. Whole-subtree operations get stretched
budgets: directory rename/copy use `4×` (min 20 s, `treeTimeout`) — per
transaction on v3, and on v2 for the recursive read while each write gets
the ordinary timeout; never for the whole tree, which made
any tree of more than ~140 keys fail half-way over a 140 ms link — and
export/search use `10×` (min 30 s).

### 5.5 TTL / expiry

`Node` carries two expiry fields: `TTL int64` — the remaining time-to-live in
seconds, where `0` means "no expiry" — and `LeaseID int64` — the v3 lease
currently attached to the key (`0` = none; always `0` on v2). It also carries
revision metadata for the details pane: `CreateRev`/`ModRev` (v3 revisions,
or the v2 created/modified indexes) and `Version` (the v3 per-key counter,
always `0` on v2). The two backends source the expiry fields differently
because etcd implements expiry differently across the protocol versions:

* **v3** has no per-key TTL; expiry is modelled with **leases**. To set a
  TTL, `setTTL` reads the key's *current* lease (unless the caller passed it
  with a revision to compare against), grants a fresh one with
  `Lease.Grant(ctx, seconds)`, `Put`s the key with `clientv3.WithLease(id)`,
  and finally hands the superseded lease to `revokeIfOrphaned` so it does not
  linger as an orphan that keeps ticking server-side. A `ttlSeconds <= 0`
  instead does a plain `Put` (detaching any lease, making the key permanent)
  and then reaps the old lease the same way.
  When reading, `get` sees the lease id on the `KeyValue` and resolves the
  live countdown through `Lease.TimeToLive` (helper `ttlForLease`, tolerant:
  returns `0` when the lease id is `0`, the lease has expired, or `b.lessor`
  is `nil` — the unit tests wire up only the fake `KV`). `ls` deliberately does
  **not** resolve the countdown: the list pane never renders TTL and the
  focused key is re-read anyway (§7.3), so paying one `TimeToLive` round-trip
  per leased child would be wasted work. `ls` carries only the cheap
  `LeaseID` from the range response.
* **v2** has native per-key TTL. `setTTL` passes a
  `clientv2.SetOptions{TTL: …}` (zero duration clears it), and `get`/`ls`
  copy `Node.TTL` straight from the v2 response; `LeaseID` stays `0`.

A separate `setKeep` (exposed as `Model.SetKeepTTL`) writes a new value while
**preserving** the existing expiry: v3 re-`Put`s with `WithLease(LeaseID)` so
the running countdown continues unbroken (plain `Put` when `LeaseID == 0`), and
v2 re-applies the remaining `TTL`. This is what the value editor uses — see
§7.4.

Renames and copies preserve expiry the same way: the v3 copy loop re-attaches
each key's lease and the v2 copy re-applies each node's remaining TTL, so
moving or duplicating an expiring key never silently makes it permanent.

**Sharp edge — shared leases.** Re-attaching the *same* lease means a v3 copy
shares one lease with its source, and applications outside this tool routinely
park many keys on one lease. Revoking a shared lease deletes every key attached
to it, so `revokeIfOrphaned` resolves the lease with
`Lease.TimeToLive(..., WithAttachedKeys())` and revokes only when nothing else
is still attached — the edited key was re-pointed by the preceding `Put`, so an
orphan reports an empty key set, and the key itself is tolerated in case of a
stale read. Any uncertainty (no lessor, a failed lookup, a lease already
reporting `TTL < 0`) leaves the lease alone: a leaked lease expires by itself,
a wrongly revoked one takes data with it. This was finding B-1 (§12).

Because the v3 TTL is a *countdown*, it changes every second on the server.
The controller therefore re-reads the focused key on demand rather than
trusting the value cached at list time — see §7.3.

### 5.6 Revision history (v3)

etcd v3's MVCC store retains every version of a key until compaction, and
`history(key, limit)` surfaces that as `[]*Revision{Rev, Version, Value}`,
newest first. Starting from the current `KeyValue`, the walk repeatedly
issues `Get(key, WithRev(ModRevision-1))` — the state of the key one write
earlier — until it reaches the creation (`Version == 1`), collects `limit`
entries (reported via the returned bool), or hits compacted history
(`rpctypes.ErrCompacted`, matched tolerantly by `isCompactedErr`), which
ends the walk *gracefully*: compaction is the natural end of retrievable
history, not an error. Each step is one round-trip, so the walk runs under
the stretched 10× timeout like export/search.

A walk of 100 versions is 100 round trips (14 s over a 140 ms link), so
`historyByWatch` first replays the incarnation's writes in one go: a watch
on the key from its `CreateRevision` (`WithFilterDelete`), keeping the
newest `limit` puts and stopping at the version that was read. A compacted
start makes it resume at the compaction point; the walk then only adds what
replay cannot see — the value live *at* the compaction point — and reaches
`ErrCompacted` as before, so the result is the same history. Replay is
skipped (plain walk) without a watcher, when the watch fails, or when more
than `historyWatchSpan` (10 000) store revisions separate the creation from
now: the server scans every revision in the span, whatever key it touched.

The caller can tell why the list ends where it does: the bool means the
limit was hit; otherwise an oldest entry with `Version > 1` means the rest
was compacted, and `Version == 1` means the full history is present. The
walk covers the key's current incarnation only — a deleted-and-recreated
key starts a fresh history (finding older incarnations would mean scanning
revisions for the delete, far too expensive for a browsing hotkey).

v2 keeps a per-key `modifiedIndex` but no previous values, so its `history`
returns a descriptive "requires etcd v3" error which the controller
surfaces as-is.

### 5.7 Request economy

Every operation was measured against a real etcd over a 140 ms link by the
server's own counters (`rpc_budget_integration_test.go`, §10a). The rules
that came out of it:

* **Bulk writes are transactions.** `commitOps` packs puts into `Txn`s of at
  most `defaultMaxTxnOps` (128, etcd's default `--max-txn-ops`) ops and
  `txnByteBudget` (1 MiB, under the default 1.5 MiB `--max-request-bytes`)
  bytes. A server configured lower refuses the batch; the batch is halved
  and retried, and the smaller size kept for the session.
* **A point read is one round trip.** `get` reads the key and probes for
  children in a single read-only `Txn`, instead of a second request for
  every directory or missing key. A role allowed the key but not the prefix
  below it is refused the pair; it falls back to separate reads.
* **No read before a write the server can check itself** — import's
  existence check is the transaction's compare (v3) or the create's
  precondition (v2).
* **Idle live mode costs the ping only.** The ping's response carries the
  store revision; the watches' backwards-revision check (B-21) reuses it
  when it is recent and at least as new as what the watch has seen, instead
  of each pane polling on its own.
* **Cursor bursts cost two reads, not one per row** (§7) — over keys and
  directories alike.
* **A UI action reads each key once.** After a write the list is rebuilt
  with the focus handler muted (`relistAndSelect`) and the details drawn
  once; a jump shows the node it has just read (`fillDetailsKnown`) instead
  of reading it twice more; time travel's readability probe is the listing
  it shows.
* **Existence checks ride on the write.** Create, key copy and key rename
  refuse a taken target in the same request that writes it (§5), instead of
  the UI reading the target first: a request less each, and no window in
  which a concurrent write there is overwritten.
* **v2 bulk writes run 8 at a time.** v2 has no transactions, so a tree copy,
  a rename or an import is one request per key; `runParallel` keeps
  `v2Parallel` (8) of them in flight. Directories are still created first,
  parent before child (an explicit create carries a directory's own TTL).
  After a failure no new request starts. Same requests, a fraction of the
  wall time on a slow link.
* **Directory details never list the subtree.** On v3 a prefix listing is
  recursive, so counting a directory's children by listing it transferred
  every key name below it on each cursor move. `dirSummary` is one keys-only
  `Range` limited to 1000 names; the server's `Count` still gives the exact
  number of keys in the subtree, and the child counts are shown as lower
  bounds ("at least") when the sample did not cover it. v2 has real
  directories, so there it is one non-recursive listing.

| Operation (300 keys, 140 ms RTT) | before | after |
|---|---|---|
| Import, skip mode | 900 RPCs, 2 min 8 s | 3 RPCs, 0.6 s |
| Import, overwrite | 300 RPCs, 45 s | 3 RPCs, 0.4 s |
| CopyDir / RenameDir | failed: deadline exceeded | 4 RPCs, 0.7 s |
| History, 60 versions | 60 RPCs, 8.5 s | 2 RPCs, 0.3 s |
| Get of a directory / missing key | 2 RPCs | 1 RPC |
| Live idle, 20 s, two panes | 15 RPCs | 5 RPCs |
| Cursor burst over 20 keys (held arrow) | 20 RPCs, 3.0 s | 2 RPCs, 0.2 s |
| Import, 150 of 300 exist | 600 RPCs, 1 min 26 s | 4 RPCs, 0.6 s |

UI actions, measured end to end through the TUI on the server's counters
(`test/e2e/perf.py`, VPS round 2; requests v3 / v2, and bytes the v3 server
sent):

| Action | before | after |
|---|---|---|
| Jump to a key (`Ctrl+J`) | 3 / 3 | 2 / 2 |
| Set a TTL (v3: conditional write, no separate lease read) | 7 / 4 | 6 / 4 |
| Time travel to a revision | 3 req, 8.3 KiB | 2 req, 4.2 KiB |
| Live refresh after one external change | 4 / 3 | 3 / 3 |
| Focus a directory of 3000 keys | 152 KiB | 51 KiB (capped at 1000 names) |

The next round (VPS round 3, same method; requests v3 / v2):

| Action | before | after |
|---|---|---|
| Create a key | 4 / 4 | 3 / 3 |
| Rename a key | 5 / 6 | 4 / 5 |
| Copy a key to the other pane (F5) | 5 / 5 | 3 / 3 |
| Copy a 200-key directory, v2, +100 ms per response | 205 req, 21.7 s | 205 req, 4.2 s |
| Rename a 200-key directory, v2, +100 ms per response | 206 req, 22.3 s | 206 req, 4.9 s |

(`perf.py --latency 100` adds the delay inside the perf etcd containers with
`tc netem`; it needs root.)

---

## 6. Package: `pkg/view`

[pkg/view/view.go](../pkg/view/view.go) is a thin wrapper around
[`rivo/tview`](https://github.com/rivo/tview). It owns:

* `App` — the `tview.Application`.
* `Frame` — the outer chrome with the status header.
* `Pages` — a stack of overlay pages used for modal dialogs.
* `Lists` / `List` — the two browser panes and a pointer to the focused one
  (§14.3).
* `Details` — metadata about the highlighted node.
* `ModalEdit` / `ModalScroll` — the two centering helpers. `ModalEdit` takes a
  fixed width and height; `ModalScroll` takes a width and lets the height
  follow the screen, for panels whose content can outgrow the terminal.
* Constructors for the dialogs (create, edit, rename, set-TTL,
  delete-confirm, typed-confirm, file-overwrite prompt, search,
  recursive-find form, results picker — reused by search results, the
  revision picker and the journal viewer — jump, export, JSON import
  file-browser, import-mode prompt, revision detail/diff pane,
  restore-confirm, multi-line editor, save-conflict question
  (`NewConflictQ`, §15.2), hotkeys help).

Key design decisions:

* The view is **passive**. It exposes widgets and helpers but never calls
  the model. The controller installs all input captures and `done`
  handlers.
* Dialogs are added to `Pages` and removed when dismissed, so any
  background list state survives a modal interaction. Dialogs share the
  page name `"modal"` (the transient info notice uses `"modal-info"` and the
  hotkey panel `"modal-help"`), so a handler must remove the current dialog **before**
  showing a follow-up (e.g. an error) — a deferred remove would delete the
  follow-up instead.
* **A modal that swallows every key cannot scroll.** The hotkey panel closed
  on *any* keystroke, which was implemented as an input capture returning
  `nil` for everything — so the arrows, `PgUp`/`PgDn` and `Home`/`End` never
  reached the `TextView`'s own handler and its content below the fold was
  unreachable. The capture now intercepts only `Esc`/`q`/`Enter`/`Ctrl+H` and
  returns every other event. The panel was *also* a fixed 30 rows on a
  24-row terminal, where scrolling would not have helped either: the rows
  past the screen edge are never drawn, so `ModalScroll` sizes it to the
  screen. `TestHotkeysPanelFitsAShortTerminal` renders it on a simulation
  screen at 80x24 and asserts the frame closes.
* The full-screen multi-line editor swaps the application root
  (`OpenEditor`/`CloseEditor`), hiding the frame and hotkey legend so it can
  use the entire terminal; it is not a `Pages` modal. A consequence: no
  dialog can be shown over it, which is why the value editor closes before
  its policy guard runs (§13.2).
* Anything user-supplied that reaches a title or a `TextView` goes through
  `tview.Escape`. tview's colour-tag parser matches `[a-zA-Z]+` inside
  brackets and consumes it, in `Box` titles as much as in body text, so an
  unescaped `[d]` hotkey hint or a key name containing brackets simply
  disappears — see B-13 in §12.

---

## 7. Package: `pkg/controller`

[pkg/controller/controller.go](../pkg/controller/controller.go) is the
biggest file in the project — it is where the application's behaviour
lives.

### 7.1 State

```go
type Controller struct {
    view     *view.View
    model    modelAPI                    // journalling wrapper in production
    policy   Policy                      // read-only / dry-run / protected (§13)
    journal  *Journal                    // what this session changed (§13.4)
    injected map[string]map[string]*model.Node
    endpoint string                      // host:port, recorded in snapshots (§14.2)

    paneState        // the ACTIVE pane, embedded (§14.3)
    inactive paneState
    dual     bool
    active   int

    startupErr error

    liveState                            // watches, health ping, header error (§15.1)
    focusState                           // cursor-burst coalescing of details refreshes (§7.3)
    headerBase   string                  // header text without the live badge
    headerColor  tcell.Color
    quietDetails bool                    // live refresh: no modal on a details error
    queue        func(func())            // App.QueueUpdateDraw; synchronous in tests
}

type paneState struct {
    currentDir   string
    currentNodes map[string]*Node  // mapKey → Node
    position     map[string]int    // dir path → cursor index
    ordered      []string          // display names, list order
    lastGoodDir  string            // fallback for failed listings
    rev          int64             // pinned revision, 0 = live (§14.1)
}

type Node struct {
    node  *model.Node
    stale bool  // last on-focus refresh failed; displayed data is cached (§13.3)
}
```

* `model` — an unexported `modelAPI` interface rather than the concrete
  `*model.Model`. In production it holds a `journaling` decorator wrapping the
  real model (§13.4); tests drive the controller with an in-memory fake (see
  `controller_test.go`, which pairs the fake with headless tview widgets).
* `policy` and `journal` — the session's safety configuration and the record
  of what it changed. Both are described in §13, which is where the read-only,
  protected-prefix, dry-run and journal features are documented together.
* `currentDir` — the path the user is currently looking at.
* `currentNodes` — keyed by `mapKey` (`"<base>|dir"` or `"<base>|file"`)
  so a key and a directory with the same basename can coexist.
* `position` — remembers per-directory cursor positions, so coming back
  up from a child puts the cursor back where you left it.
* `injected` — local-only nodes that the controller forces into a
  listing. This handles two edge cases:
  * keys whose name starts with `_` that some etcd v2 listings hide;
  * just-created keys/dirs that should appear immediately even if the
    listing happens to lag.
* `ordered` — the display names of the current list rows (below `[..]`) in
  the exact order `updateList` built them; `search()` resolves the selected
  name back to a row index through it, guaranteeing the two never disagree.
* `lastGoodDir` — the most recent directory that listed successfully; a
  failed listing reports the error and falls back here instead of aborting
  the session (§9.2).
* `rev` — the revision this pane reads at; `0` means the live cluster. Every
  read goes through `paneLs`/`paneGet`, which apply it (§14.1).
* `paneState` is **embedded** so all of the above stay addressable as
  `c.currentDir`, `c.currentNodes` and so on: the controller always acts on
  the active pane, and the second pane is parked in `inactive` (§14.3).
* `startupErr` — captured from `model.NewModel`; instead of crashing the
  process the controller renders the error inside the TUI on
  `Run()`, so an unreachable or misconfigured cluster produces a friendly screen rather than a stack
  trace.

### 7.2 Event flow

`setInput()` installs two `SetInputCapture` callbacks:

* On the global `App`: `Ctrl+Q` quits.
* On **both** panes' lists — one shared capture, since it always acts on
  whichever pane is active and only that one has the focus (§14.3): every
  other hotkey (`Ctrl+N`, `Ctrl+D`, `Delete`, `Ctrl+E`, `Ctrl+R`, `Ctrl+T`,
  `Ctrl+V`, `Ctrl+G`, `Ctrl+U`, `Ctrl+B`, `Ctrl+L`, `Tab`/`Shift+Tab`, `F5`, `F6`, `Ctrl+P`,
  `Ctrl+Y`, `Ctrl+S`, `/`, `Ctrl+F`, `Ctrl+J`, `Ctrl+W`, `Ctrl+O`, `Ctrl+A`,
  `Ctrl+H`, `Backspace`).

  This handler starts by consulting `mutatingKeys`: in a read-only session —
  or one whose pane is pinned to a past revision (§14.1) — the bindings that
  change state are refused here, so the dialog never opens (§13.2). It is a
  convenience, not the enforcement point — that is `guarded`.

Each hotkey calls a small method (`create`, `duplicate`, `delete`,
`editMultiline`, `rename`, `setTTL`, `history`, `goToRevision`,
`showSnapshots`, `toggleLive`, `crossTransfer`, `copyPath`, `copyValue`, `search`,
`findRecursive`, `jump`, `export`, `importJSON`, `showJournal`, `showHotkeys`) which opens
the appropriate dialog and, on submission, calls into the model and then
`updateList()` to refresh the listing. The two pane bindings are the
exception: `Ctrl+B` calls `SetDualPane` and `Tab` calls `switchPane`, both of
which rearrange widgets and state without a dialog. `findRecursive` chains
two dialogs: the query form, then a results picker whose selection hands the
node to `navigateTo` — the shared helper (also used by `jump`) that enters a
directory or selects a key in its parent. `history` chains up to four
screens (§7.5).

### 7.3 Listing rendering

`updateList()` is the central refresh routine:

1. `makeNodeMap()` — `paneLs(currentDir)` (at the pane's revision, §14.1) merged with
   `injected[currentDir]` (the server listing wins on collisions). On error
   the refresh is **non-fatal**: an error modal is shown and the controller
   falls back to `lastGoodDir` (§9.2); on success `lastGoodDir` advances.
2. Sort via `orderedEntries`: directories first, then keys, each
   alphabetical **by basename** — sorting the raw `"<base>|dir"` map keys
   would order `app2/` before `app/` because `|` sorts after alphanumerics.
3. Push `tview.ListItem`s into the view, labelled by `rowLabel`: a folder or
   key glyph, yellow for underscore-prefixed names, or grey and `(cached)`
   when the node is stale (§13.3). Staleness wins over the underscore colour —
   it is the more urgent signal, and nesting the two tags would leave the
   `[-]` reset mismatched.
4. Restore the cursor from `position[currentDir]`.
5. Cache the display ordering in `c.ordered` for `search()`.

The selection handler is installed once in `Run()` via
`List.SetChangedFunc` and goes through `onFocus`: an isolated move calls
`fillDetails()` at once; a move within `focusBurstWindow` (120 ms) of the
previous one — a held arrow key — draws only the key's path and
"refreshing…" (never a cached value, B-7) and leaves one trailing
`fillDetails()` for when the cursor rests, so a burst costs two reads instead
of one per row (B-31). Directories are always drawn at once (one listing for
the child counts; there is no value to fetch).
Every non-navigation key first completes a pending refresh
(`settleDetails`), because Ctrl+Y and the TTL form's prefill read the node
`fillDetails` refreshes; `detailsGen` drops a deferred refresh that another
rendering (a live refresh, say) has overtaken.

`fillDetails()` renders the right-hand pane for the highlighted node:
path info (type, basename, parent, full path, depth), cluster info
(protocol, cluster id) and, for keys, value info — byte size, line count,
SHA-256, the **TTL** (`1h2m3s (3723s)` via `formatTTL`, or `none`) and
revision info (create/mod revision, plus the per-key version on v3). The
preview adapts to the value: JSON objects/arrays are re-indented
(`prettyJSON`), printable text gets a 512-char excerpt, and binary /
non-UTF8 values get an xxd-style hex dump of the first 256 bytes
(`hexDump`). All preview text passes through `tview.Escape` so `[…]`
sequences in values are not eaten as color tags. For directories it instead
asks `DirSummaryAt` (at the pane's revision) for child/subdir/key counts and
the number of keys in the subtree — one bounded request, never a listing of
the subtree (§5.7); counts from a partial sample are shown as lower bounds.

Because v3 listings are keys-only (§5.3), this on-focus re-read is also
what populates the value in the details pane and in the edit dialogs.

Because a v3 lease TTL is a live countdown (§5.5), `fillDetails()` re-reads
the focused **key** from the server with `paneGet` when the cursor rests on it, replacing the node cached at list time so the TTL and value stay
current as the user moves the cursor on and off the key. When that read
fails — or the path is no longer a key — it falls back to the cached node
**and says so**: the entry is marked stale, the pane leads with a red banner
naming the error, and the row is re-rendered greyed (§13.3). That visibility
matters because a cached v3 node has no value at all; the silent version of
this fallback is what made B-7 destructive. Directories keep using the cached
node plus the live child count.

### 7.4 Mutations

Every mutating action (`create`, `duplicate`, `delete`, `rename`,
`editMultiline`, `setTTL`, `importJSON`, and `restoreRevision` in
`history.go`) follows the same pattern:

1. Open a dialog from `view`.
2. On `Enter`, remove the dialog page first (§6), then validate input.
3. Hand the actual mutation to `c.guarded(guard{…})` rather than calling the
   model directly. That single funnel applies the session policy — refuse in
   read-only, demand a typed confirmation for protected prefixes or recursive
   deletes — and is what makes the guarantee checkable; a check bolted onto
   the key bindings alone would miss `restoreRevision`, which never touches
   them. See §13.2.
4. On error, surface a red modal with the error text — never crash.
5. On success, update the `injected` cache (so the new state is visible
   even if the server lags), then call `updateList()`.

Two mutating paths re-read the key from the server before acting rather than
trusting the node cached in `currentNodes`: `editMultiline` (before opening
the editor) and `setTTL` (inside its Save handler, immediately before the
write). Both rewrite the key's value, and a cached v3 node's value is empty
until `fillDetails` fetches one — see B-7 in §12.

The mutation itself lands on the `journaling` decorator, not the raw model, so
it is recorded for the session journal and skipped entirely under dry-run
(§13.4).

`create` refuses to overwrite an existing key/directory and rejects the
reserved `.dir` name (§5.3); `rename` and `duplicate` apply the same
target-exists guard.

Renames are implemented as **copy-then-delete** in the model so they work
identically on v2 and v3 even though v3 has no native rename; leases/TTLs
travel with the copied keys (§5.5). `duplicate` (`Ctrl+D`) is the same copy
step without the delete: it prompts for a target path (absolute or relative
to the current directory, prefilled `<source>-copy`) and works for single
keys and whole subtrees.

`setTTL` is keys-only (directories are rejected): the dialog accepts either
a bare number of seconds or a Go duration string (`1h30m`, `90m`, `45s`),
parsed by `parseTTLInput` (`0`/empty clears expiry). It re-writes the key
with the value it re-read when Save was pressed via `model.SetTTLAt`,
conditional on that read's mod revision: a write landing in between (for
instance while a protected-prefix confirmation is open) makes it refuse with
"TTL not set" instead of putting the old value back. It then refreshes the
listing and details once (`relistAndSelect`).

A later value edit (`Ctrl+E`) goes through `model.SetKeepTTL`, which
re-attaches the key's lease (v3) or re-applies its TTL (v2), so editing a
value **keeps** the expiry instead of silently dropping it. The controller
passes the `LeaseID`/`TTL` from the focused node, which `fillDetails` keeps
fresh by re-reading the key on focus (§7.3).

### 7.5 Revision history viewer

`Ctrl+V` on a key (directories are refused — they are synthetic and have no
revisions) opens the history flow, implemented in
[pkg/controller/history.go](../pkg/controller/history.go) as a chain of
screens that all share the `"modal"` page name and follow the
remove-before-add rule (§6):

1. **Picker** — one row per stored revision: revision number, per-key
   version, size, first-line preview (`revPreview`: escaped, trimmed,
   `(binary)`/`(empty)` placeholders); the newest row is bold-marked
   `(current)`. The title says when the list was cut by `historyLimit`
   (100) or by compaction (§5.6). When only one version is stored the
   picker is skipped in favour of an info modal that says *why* there is
   nothing to browse (single version vs. compacted history).
2. **Detail** — revision metadata (revision, version, size/lines, SHA-256,
   reusing the details-pane helpers) plus the full value: pretty-printed
   when JSON, hex-dumped when binary. `d` opens the diff, `r` the restore
   confirmation (offered only for non-current revisions), `Esc` returns to
   the picker.
3. **Diff** — a line-based LCS diff (`diffLines`) of the selected revision
   against the current value, rendered by `renderDiff` with `-`/`+`
   coloring and long unchanged runs collapsed to `··· N unchanged lines
   ···` around 3 lines of context. Binary values and values whose line
   product exceeds `maxDiffCells` (the DP table bound) fall back to a plain
   notice instead of a diff. The right-hand side is re-read from the
   cluster when the diff opens rather than taken from `revs[0]` — that
   entry is a snapshot from when the picker was built, and this is the
   screen where someone decides whether to restore. The header names the
   live `ModRev` and warns when the key changed in between (O-3 in §12).
4. **Restore confirm** — cancel returns to the detail screen; confirm calls
   `restoreRevision`, which re-reads the key and writes the old value via
   `SetKeepTTL` with the key's *live* lease/TTL, honouring the same
   expiry-preservation contract as the value editor (§7.4). If the key
   vanished in the meantime the restore fails with an error modal instead
   of writing blindly. On success the listing refreshes with the cursor
   back on the key and the details pane re-rendered.

---

## 8. Package: `pkg/util/clip`

[pkg/util/clip/clip.go](../pkg/util/clip/clip.go) provides one function:
`Copy(text string) error`. The implementation tries, in order:

1. `github.com/atotto/clipboard` — works on desktops with `xclip`,
   `xsel`, `wl-copy`, `pbcopy`, etc.
2. **OSC52** — emit the ANSI escape sequence `ESC ] 52 ; c ; <base64> BEL`
   so the *terminal emulator itself* puts the text on the system
   clipboard. This is what makes `Ctrl+P` / `Ctrl+Y` work over SSH.
3. If running inside `tmux`, the OSC52 sequence is wrapped in
   `tmux passthrough` (`ESC Ptmux; ESC <inner> ESC \\`) so it reaches the
   outer terminal.

The OSC52 path caps the payload at 10 000 bytes (`maxOSC52Len` — many
terminals limit the whole escape sequence). Oversized values fail cleanly
with `ErrTooLarge` instead of silently copying a truncated string; the
error message names both sizes so the user knows why.

Failures are non-fatal: the controller shows a "Copied" notice, or a red
"Clipboard error" modal, and otherwise carries on.

---

## 9. Cross-cutting concerns

### 9.1 Logging

`logrus` is configured in `main.go` to write to `stderr`, with the level
raised to `Debug` when `-debug=true` (or `"debug": true` in the config)
is set. The TUI itself does not produce log output to stdout, so
`etcd-walker 2>/tmp/walker.log` is the canonical way to capture a debug
trace without disturbing the interface.

### 9.2 Error handling philosophy

* **Startup errors** from `model.NewModel` (unreachable etcd, auth, TLS)
  are stored on the controller and rendered inside the TUI on `Run()`, not
  printed to stderr. A config file that cannot be loaded is logged to
  stderr as a warning and ignored (defaults apply).
* **Operational errors** (a failed `set`, a denied `del`) become red
  modal dialogs that the user dismisses and continues.
* **Listing failures** (e.g. a timeout while entering a directory) are
  also non-fatal: `updateList` reports the error and falls back to
  `lastGoodDir` — the last directory that listed successfully — showing an
  empty level only if even that fallback fails.
* The process exits non-zero only when `tview` itself fails; `Ctrl+Q` is
  a normal exit (status 0).

### 9.3 Versioning

The user-facing version (currently **0.16.0**) lives in exactly one place
since F-3: `var Version` in [pkg/version/version.go](../pkg/version/version.go).

* The header and `etcd-walker -version` read it. `-version` prints version,
  commit, Go toolchain and platform and exits before any config is read or
  connection attempted. The commit comes from the toolchain's own VCS stamp
  (`debug.ReadBuildInfo`, `vcs.revision` + `-dirty`), so a plain `go build`
  in a checkout needs no flags; `-X …/pkg/version.Commit=` overrides it.
* The `Makefile` and `build-deb.sh` *read* the version out of that file
  (`sed` over the `var Version = "…"` line) and stamp it back in with
  `-ldflags -X …/pkg/version.Version=…`, so `make debs VERSION=0.12.0-rc1`
  still produces a one-off build without editing source.
* `TestPackagingDerivesVersionFromSource` fails if either script hard-codes a
  version again, and `TestVersionLineShapeIsWhatThePackagingParses` fails if
  the line is reformatted into something the `sed` would not match.

---

## 10. Build & packaging

The `Makefile` is the primary entry point and encodes the full cross-build
matrix; the shell scripts remain as thin legacy helpers.

* `make` / `make help` — list the main targets with the resolved `VERSION`
  (per-arch `deb-*`/`rpm-*`/`freebsd-pkg-*` targets and `run` are left out).
* `make all` — **the release, built hermetically.** It builds the builder
  image from [packaging/docker/Dockerfile](../packaging/docker/Dockerfile) and
  runs `make release` inside it; the host needs only docker. What makes it
  hermetic:
  * the Go toolchain is the `golang` image matching `go.mod`'s `toolchain`
    line, pinned by digest;
  * `rpmbuild`, `makensis` and `python3` come from a dated
    `snapshot.debian.org` archive, so a rebuild later installs the same
    versions; `dpkg-deb` is the base image's own, pinned with it;
  * every Go module is downloaded (checksum-verified against `go.sum`) when
    the image is built, and the release then runs with `--network none` and
    `GOPROXY=off`, so it cannot fetch anything;
  * the image's build context is only the Dockerfile, `go.mod` and `go.sum`
    (streamed as a tar), and its tag is a hash of those three, so editing any
    of them builds a fresh image while an unchanged tree reuses the cached one.

  The tree is mounted at `/src` and the build runs as the invoking user, so
  `dist/` and `build/` stay theirs. The Go build cache persists in
  `build/.builder-cache` (content-addressed, so it cannot serve stale
  results; `make clean` drops it). `SOURCE_DATE_EPOCH` is the last commit's
  time, and every artifact honours it — the debs and FreeBSD pkgs take
  their mtimes from it, the rpm spec its build time and a fixed build host,
  the NSIS installer stores no file dates — so **rebuilding a tree gives
  byte-identical artifacts** (two consecutive `make all` runs produce the
  same `SHA256SUMS`). `make builder-shell` opens a shell in the same
  container.
* `make release` — the same build with the host's own tools: `bins` plus
  `packages`, then `checksums`.
* `make x86_64` / `x86_64-static` / `linux-i686` / `freebsd-x86_64` /
  `freebsd-arm64` / `uconsole` / `pizero2w` / `pizero2w-armhf` / `darwin` /
  `windows` — per-platform binaries written to `dist/` (`-trimpath -ldflags
  "-s -w"`, `CGO_ENABLED=0` for the static/cross targets). `make bins` builds
  them all; `make packages` is the debs, rpms, FreeBSD pkgs and the Windows
  installer.
  The `uconsole` (ClockworkPi CM4) and `pizero2w` targets are both
  `linux/arm64`; `pizero2w-armhf` is `linux/arm GOARM=7` for 32-bit Pi OS.
* `make debs` — `.deb`s for `amd64`, `i386`, `arm64` and `armhf` under
  `build/`. Each `build_deb` target stages `usr/bin/<app>`, copies the
  `DEBIAN/` metadata, patches `_version_` and `Architecture:` in
  `DEBIAN/control`, and runs `dpkg-deb --build`. Override the version with
  `make debs VERSION=0.0.40`.
* `make rpms` — `.rpm`s for `x86_64`, `i686`, `aarch64` and `armv7hl` under
  `build/`. `build_rpm` cross-compiles the static binary, then runs
  `rpmbuild -bb --target <arch>` on the binary-only
  [packaging/rpm/etcd-walker.spec](../packaging/rpm/etcd-walker.spec) with its
  own `_topdir` per arch (so `make -j` is safe). The spec turns off debuginfo
  and the `brp-*` post-install scripts, which would run the host's
  arch-specific `strip` over a foreign binary. RPM forbids `-` in Version, so
  a pre-release `0.12.0-rc1` is packaged as `0.12.0~rc1`, which sorts before
  `0.12.0`.
* `make freebsd-pkgs` — pkg(8) packages for FreeBSD `amd64` and `arm64`.
  `pkg create` only exists on FreeBSD, so
  [packaging/freebsd/mkpkg.py](../packaging/freebsd/mkpkg.py) writes the format
  directly: an xz-compressed tar whose first members are `+COMPACT_MANIFEST`
  and `+MANIFEST` (JSON), then the payload under absolute `/usr/local/…`
  paths, owned `root:wheel`, each file's hash recorded as `1$<sha256>`. The
  ABI is `FreeBSD:*:<arch>`: the binary is static and pkg matches the ABI with
  `fnmatch`, so one package covers every release.
* `make windows-installer` — an NSIS installer for windows/amd64, built on
  Linux by `makensis` from
  [packaging/windows/etcd-walker.nsi](../packaging/windows/etcd-walker.nsi).
  It installs `etcd-walker.exe` under Program Files, registers an
  uninstaller in "Apps & features", adds Start-menu shortcuts and, as an
  optional component on by default, appends the install directory to the
  system `PATH` (removed again on uninstall). NSIS strings are capped at
  `NSIS_MAX_STRLEN`, so a `PATH` that long is left untouched rather than
  written back truncated, and the user is told to add the directory by
  hand. Windows version resources need four numbers, so `0.12.0-rc1` is
  stamped as `0.12.0.0`. Silent: `setup.exe /S`, `uninstall.exe /S`.
* `make checksums` (the last step of `release`): the current
  `VERSION`'s debs, rpms, pkgs and installer are copied from `build/` into `dist/` and
  `dist/SHA256SUMS` is written over that version's artifacts only (stale
  builds of other versions in `dist/` are not listed), so `dist/` is the
  complete, verifiable release. `checksums` runs as a sub-make after the
  builds rather than as a prerequisite, so `make -j all` cannot hash a
  half-written file.
* `make test | test-race | vet | fmt | tidy | run | clean` — the usual
  developer shortcuts.

`make all` needs only docker. For `make release` and the single targets,
the prerequisites besides Go (the version in `go.mod`) are `dpkg-deb` for
debs, `rpmbuild` for rpms, `python3` for FreeBSD packages and `makensis`
for the Windows installer — on Debian/Ubuntu
`sudo apt-get install dpkg rpm python3 nsis`. Outputs:

| Artifact | Path | Install |
|----------|------|---------|
| deb | `build/etcd-walker_<version>_<arch>.deb` | `sudo apt install ./etcd-walker_…deb` |
| rpm | `build/etcd-walker-<version>-1.<arch>.rpm` | `sudo dnf install ./etcd-walker-…rpm` |
| FreeBSD pkg | `build/etcd-walker-<version>-freebsd-<arch>.pkg` | `pkg add ./etcd-walker-…pkg` |
| Windows installer | `build/etcd-walker-<version>-windows-amd64-setup.exe` | run it, or `…-setup.exe /S` |
| release | `dist/` + `dist/SHA256SUMS` | `sha256sum -c --ignore-missing SHA256SUMS` |

`make checksums` regenerates `SHA256SUMS` from whatever has been built so
far. A pre-release `VERSION` such as `0.12.0-rc1` becomes `0.12.0~rc1` in the
RPM and `0.12.0.rc1` in the FreeBSD package, since neither format allows `-`
in a version.

Equivalent raw commands, if you prefer not to use the Makefile:

* `go build ./cmd/etcd-walker` — normal dynamic build.
* `go build -ldflags "-linkmode external -extldflags -static" …` —
  static binary suitable for distroless / scratch containers.
* `GOOS=linux GOARCH=386 go build …` — 32-bit build;
  `GOOS=freebsd GOARCH=amd64 go build …` for FreeBSD. Check a static build
  with `ldd etcd-walker` ("not a dynamic executable").
* `./build-deb.sh [amd64|arm64]` — legacy `.deb` helper. It builds the
  binary statically when the host arch matches (`-linkmode external
  -extldflags -static`) and with `CGO_ENABLED=0 -ldflags "-s -w"` for
  cross-builds, then patches `DEBIAN/control` and runs `dpkg-deb`.
  `build-deb-arm64.sh` is a one-line wrapper that calls `build-deb.sh
  arm64`.

---

## 10a. Testing & CI

Several layers; all but the TUI request profile run from the Makefile:

| Layer | Command | What it covers |
|-------|---------|----------------|
| Unit | `make test` / `make test-race` | Everything below, against in-memory fakes. Hermetic — no network, no screen. |
| Coverage | `make cover` | Prints the total; `coverage.out` is git-ignored. |
| Integration | `make test-integration` | The `integration`-tagged suites in `pkg/model` and `pkg/controller`, against a **real etcd**. With no `ETCD_WALKER_TEST_ENDPOINT` it is hermetic ([test/e2e/integration.sh](../test/e2e/integration.sh)): it brings up its own etcd from the e2e compose file on free loopback ports and tears it down afterwards. Pass 1 uses default limits and runs everything: v3 and its `/metrics` for the request budgets, v2, and an auth cluster with a user scoped to `/app/` and one that may read only `/cfg/k`. Pass 2 runs the model suite against `etcd-limits` (`--max-txn-ops=16`, `--max-request-bytes=64 KiB`, compose profile `integration`), where every batch must shrink and still succeed. The budgets are skipped there because they assume default limits. With the endpoint set (as CI does), it uses that cluster. |
| Request budgets | `make test-integration` (needs etcd's `/metrics` on the client port) | `rpc_budget_integration_test.go`: every model operation's cost read from the **server's** counters (`grpc_server_started_total`, v2 `etcd_http_received_total`), asserted against a budget — a bulk write turned back into a request-per-key loop fails here while every functional test passes. Use an etcd nothing else talks to. |
| TUI request profile | `python3 test/e2e/perf.py --bin … [--compare old.json] [--latency MS]` | The real binary's per-action request counts and v3 bytes sent (startup, cursor moves and bursts, live idle, a live change, history, a 2000-key directory, create/rename/copy/TTL/jump/time travel), for comparing two builds. `--latency` adds delay inside the perf etcd containers with `tc netem` (root) to time bulk writes on a slow link. |
| End-to-end | `make e2e` | Hermetic: the real binary in tmux against its own dockerised v3, v2, auth and TLS clusters (§15.3). |

```bash
make test-integration                     # own etcd v3/v2/auth/limits via docker compose
make test-integration IT="-run Budget"    # extra go test flags for the compose run
make integration-bins                     # prebuild the suites into build/itest, then on a
EW_TEST_BINS=build/itest test/e2e/integration.sh  # host with docker but no Go
ETCD_WALKER_TEST_ENDPOINT=10.0.0.5:2379 \
ETCD_WALKER_TEST_V2_ENDPOINT=10.0.0.5:2479 make test-integration
make e2e                                  # needs docker compose, tmux, python3, openssl
make e2e E2E="cas live"                   # only scenarios whose name matches
sudo EW_FAULTS=1 test/e2e/run.sh          # plus the tc-netem fault scenarios (root)
```

**The fakes.** `pkg/model` drives the v3 backend through an in-memory
`clientv3.KV` that models revision history, compaction and per-key leases,
plus a `fakeLessor`; the v2 backend gets a fake `KeysAPI` that records the
`SetOptions` each call produced (which is where v2's TTL semantics live).
`pkg/controller` runs against a `fakeModel` and headless tview widgets.

**Driving dialogs without a screen.** The test `ModalEdit` is the identity
function, so `Pages.GetFrontPage()` hands back the widget itself; from there
`InputHandler()(tcell.NewEventKey(...), …)` fires `SetDoneFunc` on an input
and `GetButton(GetButtonIndex("Save"))` fires a form button. That is how
`create`/`duplicate`/`jump`/import validation are covered without a terminal.

**What is deliberately not unit-tested.** `main()`/`Run()` are wiring — the
logic they used to hide has been pulled out into `resolve()` and
`headerText()`, which are tested directly. `pkg/view` is mostly widget
construction and stays the thinnest layer (~30%); what *is* covered there is
the part where a mistake kills the whole UI — that the layout gives a pane
the focus, and that the hotkey panel fits a short terminal — both found by
running the app, not by calling a handler.

**Why an integration suite exists at all.** Lease sharing, MVCC revision
walks and prefix-range boundaries are etcd semantics, not ours; a fake can
only assert what we already believe. B-1 is the case in point — the shared-
lease test genuinely deletes the sibling key when the guard is removed, which
no fake proved. The suite writes everything under a per-test
`/etcd-walker-it/<test>-<nanos>` prefix and deletes it on cleanup, and reads
`ETCD_WALKER_TEST_ENDPOINT` / `_USER` / `_PASSWORD` from the environment, plus
`ETCD_WALKER_TEST_V2_ENDPOINT` for the v2 live/CAS cases,
`_SCOPED_ENDPOINT` / `_SCOPED_USER` / `_SCOPED_PASSWORD` and `_ONEKEY_USER` /
`_ONEKEY_PASSWORD` for the prefix-scoped and one-key auth cases (each skipped
when unset), and `_METRICS` to override the budgets' metrics URL.

**CI** ([.github/workflows/ci.yml](../.github/workflows/ci.yml)) runs four jobs
on push and PR: `build` (gofmt check, vet with and without the `integration`
tag, **staticcheck**, build, test, `-race`, coverage artifact), `cross-build` (linux/amd64, linux/arm64, freebsd/amd64 — the
targets the docs advertise), `etcd-integration` (the tagged suite
against an `etcd:v3.5.15` service container, plus `etcd:v3.3.27` with the v2
API on port 2479 for `ETCD_WALKER_TEST_V2_ENDPOINT`), and `e2e` (installs
tmux and runs `make e2e`, §15.3). Every job takes its Go version
from `go.mod` via `go-version-file`, so CI cannot drift from the module.

---

## 11. Extending the project

Some natural places to extend:

* **A new backend** (e.g. Consul, ZooKeeper): implement the
  `model.backend` interface and add a switch arm in `model.NewModel`.
  Nothing in `controller` or `view` needs to change.
* **A new hotkey / dialog**: add a constructor in
  [pkg/view/view.go](../pkg/view/view.go) and a handler method on
  `Controller`, then wire it in `setInput()`. If the handler *changes*
  anything, route the mutation through `c.guarded(guard{…})` rather than
  calling the model directly, and add the key to `mutatingKeys` so a
  read-only session refuses it before the dialog opens (§13.2).
* **More config fields**: add the field to `pkg/config/config.Config`
  (with a `json:"…"` tag) and thread it through `main.go` — into
  `model.Options` for anything about *reaching* the cluster, or into
  `controller.Policy` for anything about what the session may *do* to it.
* **A new model operation**: add it to the `backend` interface, implement
  it on both backends, and expose it on `Model`. If it mutates, it must
  also appear on `modelAPI`, be overridden in `journaling` (not merely
  promoted from the embedded interface) and be listed in
  `mutatingModelMethods` — otherwise it silently escapes the session
  journal and dry-run. Two tests enforce this; see §13.4.

The clean MVC split, the small surface of the `backend` interface, and the
single `guarded` funnel every mutation passes through are the design
constraints worth preserving as the project grows.

A prioritized feature backlog lives in [ROADMAP.md](ROADMAP.md).

---

## 12. Known limitations & open findings

Findings from the July 2026 review (B-1..B-6), the August 2026 deep review
(B-7..B-13, plus O-1..O-3, which that review first logged as behaviour changes
before they were taken on), a follow-up review of the 0.9.0 safety work
(B-14..B-16) and of the test/CI round (B-17..B-18), and the November 2026
end-to-end rounds against real clusters (B-19..B-21), and the gap review,
hermetic TLS scenario and VPS fault rounds that followed them (B-22..B-26), the December 2026 VPS round on request economy (B-27..B-34), and the deep review and VPS rounds 2–3 that followed it (B-35..B-41). All are fixed; the limitations below stand. Bugs carry a `B-`
id, limitations an `L-` id; the roadmap references them.

### Bugs / hazards — all fixed

| Id  | Where | Issue | Fixed |
|-----|-------|-------|-------|
| B-1 | `model.go` `v3Backend.setTTL` | The post-write `Revoke` of the key's previous lease assumed one-key-per-lease. `copyKey`/`copyDir` deliberately re-attach the source's lease, and external apps commonly attach many keys to one lease — revoking a shared lease **deletes all its other keys**. | 2026-08-08 |
| B-2 | `model.go` `NewModel` | Only the explicit `v3` arm called `authStatus()`; `auto` and `v2` left `authLabel` empty, so the header showed `Auth: ?` in the default mode. `v2Backend.authStatus` was production-dead code. | 2026-08-08 |
| B-3 | `model.go` `NewModel` (`auto`) | When the v3 probe failed and the walker fell back to v2, the freshly dialed v3 `*clientv3.Client` was never `Close()`d — its gRPC reconnect loop kept retrying against the endpoint for the whole session. | 2026-08-08 |
| B-4 | `controller.go` `edit()` | Dead file branch that would have dropped TTLs (it saved via `Set`); its directory branch duplicated `rename()`. | 2026-07-26 |
| B-5 | `model.go` `Model.Import` | Import did not apply the `IsReservedName` guard that `create()` applies: a JSON file containing a `…/.dir` key wrote the marker directly, silently turning its parent into a phantom directory. | 2026-08-08 |
| B-6 | `view.go` legend | Cosmetic: the bottom legend styled the search hotkey with `[::]` instead of `[::b]`, so `[/,Ctrl+S]Search` was the only non-bold entry. | 2026-08-08 |
| B-7 | `controller.go` `editMultiline`, `setTTL` | **Data loss.** Both wrote `val.node.Value` straight from the cache. v3 `ls` is keys-only, so a cached node's `Value` is empty until `fillDetails` fetches it — and `fillDetails` discards its own `Get` error silently. After one failed refresh, `Ctrl+E` opened an empty editor over a live key and `Ctrl+S` wiped it; `Ctrl+T` rewrote the key with the stale value. | 2026-08-11 |
| B-8 | `controller.go` `navigateTo` | Injected *every* jump/find target into the injected cache, which exists only for keys a listing hides (underscore-prefixed, invisible in etcd v2). Entries are never evicted except by an in-app delete/rename, so any key deleted server-side after being visited kept appearing as a ghost row whose details no longer resolved. | 2026-08-11 |
| B-9 | `controller.go` `getPosition` | Returned `0` for "not found", indistinguishable from "first element". A `/`-search matching nothing jumped the cursor to the first row, reading as a hit; post-mutation lookups landed on the wrong row instead of staying put. | 2026-08-11 |
| B-10 | `controller.go` `makeNodeMap`, `rename` | Derived the basename as `FieldsFunc(name, '/')[len-1]`, which panics with index-out-of-range on a name that splits into nothing (`""`, `"/"`). Also diverged from `baseOf`, which every other call site uses to build the same map key. | 2026-08-11 |
| B-11 | `controller.go` `valueStats` | Reported an empty value as 1 line (`Count("\n") + 1`). | 2026-08-11 |
| B-12 | `controller.go` `export`, `view.go` | Export walks the whole subtree under the current directory, but the doc comment, hotkey help and modal title all said "current dir keys" — exporting `/` silently dumped the entire cluster. Wording corrected; behaviour unchanged. | 2026-08-11 |
| B-13 | `history.go` titles and text | tview's colour-tag parser matches `[a-zA-Z]+` inside brackets and consumes it, in `Box` titles (`Print`) as much as in `TextView` text. Every hotkey hint on the revision-history screens was unescaped, so the detail title rendered as `/k @ rev 5 —  restore ·  diff vs current ·  back` — the keys themselves invisible. Key names in those titles were unescaped too. Now routed through `tview.Escape`; the legend in `view.go` already did this for `[Del[]`. | 2026-08-11 |
| O-1 | `controller.go` `export` | Wrote over an existing file with no confirmation. Export now `Stat`s the target and raises an overwrite prompt; the write itself moved into `writeExport`. | 2026-08-11 |
| O-2 | `history.go` `showRevisionDetail` | Rendered a printable revision value in full and uncapped, while the details pane capped at 512 B (`previewLimit`) and hex at 256 B (`hexLimit`) — a multi-megabyte value stalled the draw. Now capped at `historyValueLimit` (8 kB) with an `[f]` binding that re-renders uncapped, for the hex branch too. | 2026-08-11 |
| O-3 | `history.go` `showRevisionDiff` | Diffed against `revs[0]` — the newest revision *as of when the picker opened* — and labelled it "current". Now re-reads the key, diffs against that, labels the right-hand side with the live `ModRev`, and warns when the key drifted since the history was read. A key that vanished meanwhile errors instead of diffing against a snapshot. | 2026-08-11 |
| B-14 | `controller.go` `confirmTyped` | Declining a protected-path confirmation queued a "Cancelled" notice on `Pages` **and then** ran `onCancel`, which re-opens the value editor via `App.SetRoot`. The notice was hidden behind the editor's root and resurfaced when the editor closed — drawn over a list that already held the focus, i.e. a visible modal the keyboard was not talking to. The notice is now skipped whenever a caller takes the screen back; the re-opened editor is the feedback. | 2026-08-16 |
| B-15 | `controller.go` post-mutation cache updates | Under `-dry-run` the six post-write `injectNode`/`removeInjected`/`reinjectRename` calls still ran, so a rehearsed create of an underscore-prefixed key put a phantom row in the listing (and a rehearsed delete removed a row for a key that still existed) — the ghost-row class of B-8, reintroduced through the rehearsal path. They now go through `injectWritten`/`removeWritten`/`reinjectWritten`, which no-op under dry-run. `navigateTo` deliberately still injects directly: a jumped-to key really is on the server. | 2026-08-16 |
| B-16 | `controller.go`, `history.go` success modals | Dry-run reported completed mutations as fact — "3 written, 0 skipped", "Restored", "Copied" — in the one mode whose entire purpose is to state what *would* happen. Import now reports "N keys would be written"; restore and copy route their header through `writeHeader`, which appends "(dry run — not written)". | 2026-08-16 |
| B-17 | `main.go` flag wiring | Flag registration (`flag.Var` calls) and the bundle handed to `resolve()` were two separate lists. Dropping a field from the struct literal compiled, passed the whole suite, and **nil-panicked on startup** — verified. Registration and bundling are now one `registerFlags(fs)` used by both `main()` and the tests, so there is no second place to forget, with a reflection test asserting no field is nil. | 2026-08-19 |
| B-18 | `main.go` `boolFlag` | `*boolFlag` did not implement `IsBoolFlag`, so the `flag` package treated every boolean as requiring an argument: `etcd-walker -read-only` failed with "flag needs an argument" — the exact form the README's production example uses. Affected `-read-only`, `-dry-run`, `-tls`, `-debug`, `-tls-skip-verify`. `IsBoolFlag` added; the bare form works and `-flag=false` still turns a config setting off. | 2026-08-19 |
| B-19 | `live.go` `SetLive` | *(found by e2e round 1, in new code)* Turning live mode on only started watches, which report changes from now on. Anything written while live mode was off stayed invisible until some unrelated change arrived — the first thing live mode did was show a stale tree under a `LIVE` header. `SetLive(true)` now re-reads every visible pane once. | 2026-11-26 |
| B-20 | `controller.go` `rowLabel`, `listTitle`, details, editor title | *(found by e2e round 1, pre-existing)* Key names went to tview unescaped. A key called `[bracket]` — or any `[word]` — was parsed as a colour tag and **vanished from the listing**; the same name in the details pane, list title and editor title was mangled. B-13 escaped the chrome; this is the same bug for *data*. All four now go through `tview.Escape`. | 2026-11-26 |
| B-21 | `watch.go` `v3Backend.watch` | *(found by e2e round 2, in new code)* When a cluster is recreated, or restored from an older backup, its revision goes **backwards**. The v3 client transparently resumes a broken watch at the last revision it saw + 1 — a revision the new cluster will not reach for a long time — so the watch went silent while the header said healthy `● LIVE`: a frozen tree, the exact failure live mode exists to prevent. The watch now checks the store revision every 5 s and restarts from the present (and asks for a full re-read) when it is below what it has seen; independently, the controller restarts every watch when the connection recovers from a failed ping. | 2026-11-26 |
| B-22 | `controller.go` `search` | *(gap review, made reachable by F-1)* The quick-search dialog captured the row order when it opened. A live refresh that inserted rows while it was open shifted every row, and Enter put the cursor on whatever key now sat at the old index. The order is now read when the search completes. | 2026-11-26 |
| B-23 | `model.go` `NewModel` (v3, auto) | *(hermetic e2e TLS scenario)* gRPC retries a failed TLS handshake until the dial deadline, so an untrusted server certificate or a missing client certificate was reported as `context deadline exceeded` — indistinguishable from a dead host. A failed probe over TLS now does one direct handshake (`explainTLS`) and appends the real cause (`x509: certificate signed by unknown authority`, `tls: certificate required`); `auto` mode says why v3 failed instead of only "neither reachable". | 2026-11-26 |
| B-24 | `controller.go` `saveValue` | *(gap review, confirmed by the blackhole fault scenario)* The editor closes before the write, so a save that failed for any reason other than a conflict — timeout, dropped connection, permission denied — threw away everything the user had typed. Dismissing the error now reopens the editor with the text, and the retry is still a CAS against the original revision. | 2026-11-26 |
| B-25 | `model.go` `newV3Backend` | *(VPS fault round B, 75 s blackhole)* The v3 client had no gRPC keepalive. When packets silently vanish (partition, dropped NAT entry — no RST) the HTTP/2 connection is never declared dead, every RPC queues behind TCP retransmits that back off for minutes, and the live session stayed red long after the network came back — it did not recover within 40 s. Now `DialKeepAliveTime` 10 s / `DialKeepAliveTimeout` 5 s (pings only while a stream is open — etcd's server refuses idle pings) and a reconnect back-off capped at 5 s instead of gRPC's 120 s. Measured after the fix: live v3 recovers 4 s after a 75 s blackhole, v2 1.5 s, non-live v3 1.3 s. | 2026-11-26 |
| B-26 | `controller.go` dialog titles | *(VPS round B, 300-character key)* A title wider than its box is clipped, and with a long key the clipped part was the mode ("Edit (multiline)") and the Save/Cancel hint — the editor gave no clue how to leave it. Key paths in the editor, rename and TTL titles are now shortened from the left to 60 characters (`titlePath`), keeping the identifying tail. | 2026-11-26 |
| B-27 | `model.go` `copyPrefix`, `v2Backend.copyTree` | *(VPS round, 140 ms RTT)* Directory copy and rename wrote one key per request under a single 20 s deadline for the whole tree, so any tree of more than ~140 keys failed half-way with `context deadline exceeded`, leaving a partial copy — reproduced through the UI on v3 (300 keys) and v2 (160). v3 now writes batched transactions (300 keys: 4 requests, 0.7 s) and moves a one-transaction tree atomically; v2 gives each write its own timeout. A move no longer deletes a source that changed after it was read. | 2026-12-08 |
| B-28 | `model.go` `Import` | *(VPS round)* Import read every key before writing it, and the read itself cost two requests for a missing key: 900 requests and 2 minutes for 300 keys, each existence check racing the write that followed it. Now 3 guarded transactions on v3 (a concurrent create is skipped, never overwritten) and one create per key on v2. Keys that normalize to the same path are written once (a transaction naming a key twice is refused by etcd). | 2026-12-08 |
| B-29 | `model.go` `renameKey` (v3, v2) | *(VPS round review)* Renaming a key onto itself (`/a` → `/a/`) put the value and then deleted the very same key. Refused now; on v3 the rename is also one guarded transaction instead of put-then-delete. | 2026-12-08 |
| B-30 | `watch.go` `storeRev`, live mode | *(VPS round)* Every watched pane polled the store revision every 5 s on top of the ping — 15 requests per idle 20 s with two panes. The check now reuses the ping's revision (5 requests). Reusing it naively would have restarted the watch whenever a ping predated a delivered write; only observations at least as new as the watch's own count. | 2026-12-08 |
| B-31 | `controller.go` details refresh | *(VPS round)* Each cursor move re-read the focused key synchronously: holding an arrow over 20 keys made 20 reads and froze the UI ~3 s over a 140 ms link. A burst now draws a "refreshing…" placeholder (never a cached value) and reads once when the cursor rests; any action key first completes the pending read, since Ctrl+Y and the TTL form use the refreshed node. | 2026-12-08 |
| B-32 | `model.go` `probe`, `getPair` | *(VPS round, pre-existing)* A user whose role covers only a prefix — `readwrite /app/`, the usual multi-tenant setup — could not start the walker at all: the startup probe reads `/` and treated `permission denied` as a failed connection. Nor could they jump into `/app/`: resolving it read the key `/app`, outside the grant, and gave up on the denial. The probe now takes `permission denied` as "reachable and logged in" (bad or missing credentials fail with other errors), and `get` falls back to probing below a key it may not read. `/` itself still shows its honest permission error. | 2026-12-08 |
| B-33 | `model.go` `historyByWatch`, `noteRev`; `watch.go` | *(review of this round's changes)* Three regressions in the new code, caught before release. (1) When the cluster had been compacted past the key's live version, the history replay restarted the watch at the compaction point and waited out its 2×timeout (~10 s) for events that could not come; it now gives up at once and the walk answers. (2) A revision observation was stamped when its response was handled, so a ping served at R but handled after the watch delivered R+1 looked fresh and triggered a false "cluster went backwards" restart; observations are now stamped at send time and an earlier-sent one never overwrites a later one. (3) After a genuine backwards restart, the new watch could start from the old cluster's cached revision; it now asks afresh. | 2026-12-08 |
| B-34 | `model.go` `isBatchTooBig` | *(VPS round 5, server with `--max-request-bytes=65536`)* A transaction past the server's gRPC receive limit (`--max-request-bytes` + 512 KiB) is refused before etcd sees it, as `ResourceExhausted: received message larger than max`. That error was not taken for "batch too big", so a batched import or copy failed outright instead of shrinking. It now shrinks; a single value too big for the server still fails, naming that key (errors of a multi-key batch now say so). | 2026-12-08 |
| B-35 | `model.go` `NewModel`, `newV3Backend` | *(deep review)* With TLS enabled, `auto` fell back to v2 when the v3 connection failed — and v2 only speaks plain HTTP, so the session and its basic-auth credentials went in cleartext to the endpoint TLS was meant to protect; `-protocol v2` with TLS did the same. Half a client keypair (cert without key, or the reverse) was dropped silently, so mTLS failed later with a handshake error that never named the missing file. All three are now refused up front (§5.4). | 2026-12-19 |
| B-36 | `main.go` | *(deep review)* A config file that existed but could not be read or parsed was logged as a warning and ignored, so a broken file that set `read_only` or `protected_prefixes` started a read-write, unprotected session behind a warning the TUI painted over at once. Startup now fails closed (§3). | 2026-12-19 |
| B-37 | `controller.go` `setTTL`; `model.go` `SetTTLAt` | *(deep review)* The TTL dialog re-read the key and then wrote it unconditionally: a write landing in between (for instance while a protected-prefix confirmation was open) was overwritten with the old value. The write is now conditional on the read's mod revision (v3 `Txn`, v2 `PrevIndex`) and refuses with "TTL not set"; it also spares v3 its own read of the old lease. | 2026-12-19 |
| B-38 | `model.go` v3 `ls`, `countChildren` (`childPath`) | *(VPS round 2, corner cases)* A key written with a trailing slash (`/d/`) was normalised before the prefix was stripped, so it no longer carried the prefix `/d/` and appeared inside `/d` as a phantom child `d`. The prefix is now stripped from the raw key. | 2026-12-19 |
| B-39 | `controller.go` conflict *recreate* | *(VPS round 3)* *Recreate* for a key deleted while it was being edited wrote unconditionally: if someone recreated the key while the dialog was open, their value was lost. It is now create-only and, when the key is taken, returns to the conflict dialog against their revision. | 2026-12-19 |
| B-40 | `controller.go` `create`/`rename`/`duplicate`, `panes.go` `crossTransfer`; `model.go` `copyKey`/`renameKey` | *(VPS round 3)* The UI checked that a target was free with a read, then wrote it unconditionally, so a key created there in between was overwritten. Key create, copy, rename and F5/F6 now write create-only (`Model.Create`; v3 `Txn` on `targetFree`, v2 `prevExist=false`) and report a taken target as `*ExistsError` — one request fewer each (§5.7). Directory copy and rename span several requests and still read first. | 2026-12-19 |
| B-41 | `controller.go` `Policy.protectsTree`, `panes.go` | *(deep review)* Protected prefixes were checked against a directory operation's own path only, so deleting, renaming or moving `/` or any parent of `/registry` rewrote the protected tree without the confirmation (§13). | 2026-12-19 |
| B-42 | `controller.go` `navigateTo` | *(tier 1 work)* Choosing a result of a path-only find on v3 drew the details from the search's keys-only entry: the key showed as empty (size 0), and `Ctrl+Y` copied an empty string. Pickers now go through `visit` without a known node, so the key is read on arrival. | 2026-12-28 |

**B-1 fix** — `setTTL` now delegates the cleanup to `revokeIfOrphaned`, which
resolves the superseded lease with `TimeToLive(..., WithAttachedKeys())` and
revokes only when no *other* key is still attached (the edited key was already
re-pointed by the preceding `Put`, so an orphan reports an empty key set; the
key itself is tolerated in case of a stale read). Any uncertainty — no lessor,
a failed lookup, a lease already reporting `TTL < 0` — leaves the lease alone:
a leaked lease expires by itself, a wrongly revoked one takes data with it.
To make this testable the v3 backend grew a `lessor` field (a three-method
narrowing of `clientv3.Lease`: `Grant`/`Revoke`/`TimeToLive`) that
`*clientv3.Client` satisfies in production and a `fakeLessor` — backed by the
`fakeKV`'s per-key lease map — satisfies in tests. All lease RPCs go through
it; `b.c` is now only the `Auth` client and `Close`.

**B-4 fix** (2026-07-26) — `edit()` was deleted outright; `Ctrl+E` on a
directory now delegates to the same rename dialog as `Ctrl+R`, with a
regression test pinning the fall-through.

**B-7 fix** — both mutating handlers now re-read the key through
`model.Get` and refuse to act when the read fails or the path is no longer a
key, instead of trusting whatever `fillDetails` last managed to cache. The
editor re-reads before opening (it needs the value to display); `setTTL`
re-reads inside its Save handler, immediately before the write, which also
stops a TTL change from resurrecting a key deleted while the dialog was open.
`restoreRevision` already worked this way — the two Ctrl+E/Ctrl+T paths were
the outliers. This narrows but does not close the read-modify-write window;
roadmap N-1 (CAS-safe writes via `Txn`/`ModRevision`) is the real fix.

### Accepted limitations

| Id  | Limitation |
|-----|-----------|
| L-1 | v3 `ls`/`search`/`export` fetch the full key range in one `Range` (no `WithLimit`+`WithFromKey` pagination). `ls` is keys-only which keeps browsing light, but find/export over millions of keys is slow and memory-hungry. |
| L-2 | The v2 backend always dials plain `http://`; the TLS options are v3-only (documented in CONFIGURE.md). |
| L-3 | v3 keys containing `//` or a trailing `/` are listed at their normalized path; `Get`/`Set` then target the normalized name, so such keys cannot be opened. |
| L-4 | The `replace google.golang.org/grpc => v1.29.1` pin (needed by the legacy `github.com/coreos/etcd` v2 client, which also drags in the archived `dgrijalva/jwt-go`) holds the whole binary on a June-2020 gRPC. Dropping v2 support is the only clean way out (roadmap F-13). |
| L-5 | A v3 tree of more than one transaction (~128 keys) is copied in several, and a v2 tree one node per request: a failure mid-way leaves a partial target (for a rename, with the source intact). A v3 tree that fits one transaction is copied or moved atomically (§5.7). |
| L-6 | Each key focus re-reads the key (`Get`, plus `TimeToLive` when leased) synchronously on the UI thread. A cursor burst costs only its first and last read (`onFocus`), but a single move on a slow link still waits one round trip. |
| L-7 | OSC52 clipboard fallback refuses payloads > 10 kB (`ErrTooLarge`) rather than truncating. |
| ~~L-8~~ | ~~No live refresh~~ — lifted by F-1 (§15.1); live mode is opt-in. |
| L-9 | The value editor, revision restore, the TTL dialog (B-37) and the create-only writes of create/copy/rename/recreate (B-39, B-40) are conditional; the copy-then-delete loops of L-5 are still last-write-wins per key. |
| L-10 | Live refresh is opt-in (`Ctrl+L` / `-live`); without it a listing changes only after an in-app action. The watch covers the directory's whole subtree, so a change deep below a busy prefix still costs a (coalesced, ≤ 1 per 500 ms) re-list of the level on screen. |
| L-11 | Time travel (`Ctrl+G`) needs v3 and reaches only back to the compaction point. The v2 store keeps no past revisions, so `Ctrl+G` refuses there rather than presenting current data as history. |
| L-12 | Undo snapshots cover recursive *directory* deletes only (a single key is recoverable from its own revision history on v3). They are written unencrypted, exactly like an export, and are never pruned automatically — `Ctrl+U` deletes them. |
| L-13 | A v3 directory move guards its delete with `ModRevision(prefix) < readRev+1`, which catches keys written under the source after the copy read it but not keys deleted then (etcd compares only keys that still exist): such a key reappears under the new path. Catching deletes needs a per-key compare, which counts against `--max-txn-ops` and only fits small trees. |

---

## 13. Session safety: policy, guards and stale state

Six features shipped in 0.9.0 (F-4, N-11, N-14, F-5, N-6, N-21) share one
concern: making it hard to change something you did not
mean to, and impossible to mistake cached state for live state. They are
described together because they interlock.

### 13.1 `controller.Policy`

```go
type Policy struct {
    ReadOnly             bool     // refuse every mutating action
    ProtectedPrefixes    []string // subtrees needing a typed confirmation
    DryRun               bool     // record changes instead of making them (§13.4)
    SnapshotBeforeDelete bool     // export a subtree before deleting it (§14.2)
}
```

`Policy` lives in the controller, not the model, and that is deliberate: it
describes what *this session* is allowed to do, not what the cluster
supports. The model stays a pure etcd client with no opinion about
permission. `main` builds a `Policy` from the config file and flags and
passes it to `NewController(opts, policy)`.

`Policy.protects(path)` returns the covering prefix, if any. A prefix covers
itself and everything beneath it, and nothing else: `/reg` does not protect
`/registry`, which is why the test matches on `target == pfx ||
strings.HasPrefix(target, pfx+"/")` rather than a bare string prefix. A bare
`"/"` protects the whole keyspace; blank entries are ignored so a trailing
comma in `-protect` cannot become a prefix that matches everything.

`Policy.protectsTree(dir)` is the check for operations on a whole subtree
(recursive delete, directory rename, F5/F6 of a directory, Ctrl+D of a
directory). It also matches a protected prefix *below* `dir`: deleting or
renaming `/registry` rewrites `/registry/pods` even though `/registry` is not
under it. Such operations pass their directories in `guard.trees` rather than
`guard.paths`. Before this, protection was checked on the directory's own path
only, so an ancestor walked straight past it (B-41).

### 13.2 The `guarded` funnel

Every mutation goes through one function:

```go
c.guarded(guard{action: "delete", paths: []string{name}, do: func() { … }})
```

`guarded` refuses outright in read-only mode, gates on a typed confirmation
when *any* target path is protected, and otherwise runs `do` immediately.
Routing every write through a single funnel is what makes the guarantee
checkable: the revision-restore flow, for instance, never touches the main
list's key bindings, and a check bolted onto those bindings alone would have
missed it. `guard.paths` is a slice for the same reason — one import can
write hundreds of keys, and a single protected target has to gate the batch.

The confirmation asks for the *prefix's* basename rather than the key's. It
reads honestly for a bulk write (there is no single key to name), and it
tells the user which boundary they crossed rather than echoing back what
they already typed.

`guard.onCancel` exists for one caller: the value editor closes before the
confirmation can be shown (a modal cannot draw over the full-screen editor
root), so a declined confirmation re-opens the editor with the user's text
intact rather than discarding their work.

Read-only is additionally enforced at the key bindings via `mutatingKeys`,
purely so the dialog never opens in the first place. `Ctrl+E` is absent from
that map on purpose: the value editor is the only way to read a value past
the details pane's preview cap, so in read-only mode it opens with
`SetDisabled(true)` instead of being blocked, and the save path's guard
refuses the write.

### 13.3 Stale state (N-11)

`fillDetails` re-reads the focused key on every cursor move. It used to
discard the error and silently keep the listing's node — and since v3
listings are keys-only, that node has *no value at all*. That silence is
what turned B-7 into data loss rather than an annoyance.

Now a failed refresh sets `Node.stale`, prints a red banner in the details
pane naming the error, and re-renders the row through `rowLabel` as greyed
and `(cached)`. `setStale` updates the row in place so it appears
immediately rather than at the next full rebuild. Recovery clears both.
Staleness deliberately outranks the underscore-prefix highlight in
`rowLabel`: it is the more urgent signal, and nesting the two colour tags
would leave the `[-]` reset mismatched.

### 13.4 Session journal and dry-run (N-6, N-21)

The journal decorates `modelAPI` rather than hooking the policy guard:

```go
type journaling struct {
    modelAPI          // reads are promoted unchanged
    j      *Journal
    dryRun bool
}
```

That placement is the whole design. The guard sees an *intent* and the
paths it will touch; only the model layer sees the exact arguments and
whether the call actually succeeded. A guard-level hook would log changes
that then failed — and a journal that lists changes which never happened is
worse than no journal at all, especially when it is about to be exported as
a script someone runs.

Dry-run falls out of the same wrapper for free: `apply` records the entry
and simply skips the underlying call. Nothing else in the codebase knows
dry-run exists. The visible consequence is that the listing does not change
after a rehearsed edit — correct, since nothing was written, and the journal
is where the rehearsal is visible.

**Fidelity over plausibility.** `Journal.Script()` emits real `etcdctl`
commands only where the recording supports one: put, del, del --prefix, and
import (whose full payload we hold, sorted so the script is stable between
renderings). Renames, copies and TTL writes become `#` comments describing
the change, because reproducing them needs data the decorator never saw — the
value at rename time, the lease id at replay time. Values that would not
survive a shell script (invalid UTF-8, control characters) likewise become
comments rather than mangled puts. The script header says all of this, so
nobody runs the file believing it is complete.

**The completeness hazard.** Embedding `modelAPI` means a *new* mutating
method would be silently promoted — journalled by nobody — which would
quietly falsify the feature's central claim. Two tests guard it:
`TestModelAPISurfaceIsJournalled` pins the interface's method count so
growing it is a deliberate act, and `TestEveryMutatorIsRecorded` drives every
mutator through the decorator and asserts each leaves exactly one entry.
Deleting any single override makes the second test fail.

### 13.5 Recursive deletes (F-5)

A directory delete is a single `DeleteRange` over a prefix with no undo — the
most destructive thing the tool can do, and previously one stray Enter away
on an ok/cancel dialog. It now goes through `guard.confirmWord`, which
demands the directory's own name be typed out.

`guarded` checks protection *before* `confirmWord`, so deleting a protected
directory asks once — for the prefix — rather than making the user type two
different words for one action. Single keys keep the lighter ok/cancel: the
blast radius is one key, and the journal now records what it was.

---

## 14. Time travel, undo snapshots and two panes

Three features shipped together in 0.10.0. They are grouped here because they
share one idea: *the browser should be able to show more than one moment, and
undo the moment it destroys.*

### 14.1 Time travel (F-19)

etcd's revision counter is global and monotonic. That makes "the keyspace as
it was" a single extra option on the reads the walker already issues, rather
than a feature that has to reconstruct anything: `clientv3.WithRev(rev)` on
the same range/point gets.

**Where the revision lives.** On `paneState.rev`, not on the model. The model
gained an explicit `rev` parameter on every read (`ls`, `get`, `export`,
`search`) and a `revision()` reporting the store's current one; the controller
reads through `paneLs`/`paneGet`, which carry the active pane's value. Putting
it in the pane is what makes "yesterday on the left, today on the right" fall
out of the two-pane work for free.

**Why an explicit parameter and not two method families.** A live `Ls` beside
a historical `LsAt` invites exactly one bug: a read site that picks the live
name while the pane is pinned. The result is not an error — it is today's data
under a historical title, which is worse. So the backend has one signature per
read, and the controller's `modelAPI` exposes only the `…At(…, rev)` forms:
a controller read cannot omit the revision. (`Model` keeps `Ls`/`Get`/
`Export`/`Search` as rev-0 conveniences outside that interface.) A write path that genuinely means "check the cluster now"
spells that out as `GetAt(key, 0)`.

**A pinned pane is read-only.** `guarded` refuses every mutation while
`rev > 0`, and the binding-level check refuses the dialogs up front, the same
two layers read-only mode uses. `Ctrl+E` still opens — reading a historical
value in full is the point — but disabled. The alternative, letting a write
through, would apply the past to the present through a listing that cannot
show the result.

**Compaction is the boundary, and it is reported.** `applyRevision` performs
the listing *before* committing to the new revision: if the read fails the
pane stays where it was and the error explains that the revision has been
compacted away. Switching first and failing afterwards would strand the user
in a pane where every read errors.

**Input.** The picker takes an absolute revision, `-N` for N revisions back
(resolved against `Revision()`, because nobody knows the absolute number
during an incident), or nothing to return to live. A future revision is
rejected up front: etcd *blocks* on one rather than erroring.

`TestIntegrationReadsAtPastRevision` pins the semantics against a real
cluster — including a deleted key becoming readable again at an earlier
revision, which no fake could establish.

### 14.2 Undo snapshots (N-25)

Before every recursive directory delete the subtree is exported to
`$XDG_STATE_HOME/etcd-walker/snapshots` (`ETCD_WALKER_STATE_DIR` overrides),
and `Ctrl+U` browses those files to restore or discard one.

**Failing closed.** If the snapshot cannot be written, the delete does not
happen. A safety net that silently degrades when the disk is full is worse
than none, because the user has stopped watching for the fall. `-no-snapshot`
is the deliberate opt-out, and the error message names it.

**Restore is an ordinary bulk write.** It goes through `Model.Import`, so it
inherits the policy guard, the typed confirmation for protected prefixes, the
journal and dry-run without a line of its own. The overwrite/skip question is
asked rather than assumed: keys may exist again by the time anyone restores.

**Binary values are base64.** `encoding/json` rewrites invalid UTF-8 as
U+FFFD, so a value containing a raw `0xff` byte stored in the plain map comes
back *different from what was deleted*. An undo that corrupts what it restores
is not an undo, so non-UTF-8 values go into a separate `binary_keys` map,
encoded. Text values stay in `keys` in the same shape as the JSON export, so a
snapshot is still a file a human can read. This was found by
`TestIntegrationDeleteSnapshotRestoreRoundTrip` against a real cluster — the
hermetic tests had happily agreed with the broken behaviour.

**Scope.** Directory deletes only. A single key is recoverable from its own
revision history (§5.6) on v3, and a file per key would bury the snapshots
that matter.

### 14.3 Two panes (F-20)

`Ctrl+B` shows a second pane, `Tab` switches, `F5`/`F6` copy or move the
selected entry into the other pane's directory.

**One embedded state, one swap.** The controller embeds the active
`paneState` and parks the other in `inactive`. Switching is a single struct
assignment:

```go
c.paneState, c.inactive = c.inactive, c.paneState
```

That is the whole design decision. Every handler keeps addressing
`c.currentDir` and `c.currentNodes` and automatically acts on the focused
pane, and a field added to `paneState` cannot be forgotten by the switch —
which a hand-written six-field swap absolutely would, leaving a pane's cursor
and its listing describing different directories.
`TestSwapPanesMovesEveryField` reflects over the struct so growing it stays a
deliberate act.

**Widgets versus state.** `view.Lists[2]` holds both list widgets and
`view.List` points at the focused one. Collapsing back to a single pane moves
the *widget* (`active = 0`) and never the state — swapping there would drop
the user into the other pane's directory, a silent jump. That distinction was
wrong in the first draft and a test caught it.

**Refreshing the other pane.** `withOtherPane` swaps in, runs `updateList`,
and swaps back, because every helper addresses the active pane by definition.
Both lists carry the details-refresh handler, guarded by pane index: rebuilding
the parked list also fires its changed callback, and filling the details pane
from it would describe a node nobody is looking at.

**Cross-pane transfers** reuse `CopyKey`/`CopyDir`/`RenameKey`/`RenameDir`
and go through `guarded` like any other write, so read-only, protected
prefixes, dry-run and the journal all cover them for free. Writing into a pane
that is pinned to a revision is refused: the data would land somewhere that
pane cannot show. A key transfer checks its target in the write itself (no
read first); a directory transfer spans several requests and still reads
first. After a copy only the target pane is listed again — the source pane's
directory did not change, unless the target lies inside it.

**The focus trap.** `tview` resolves focus when the root is set, by descending
into the root primitive's items. The first draft rooted the layout `Flex`
while it was still empty and filled it afterwards — so nothing had focus, and
because every binding is installed as an *input capture on the list*, the
running application started with the entire keyboard dead while looking
perfectly normal. `NewView` now populates the layout before `SetRoot` and sets
the focus explicitly; `TestNewViewFocusesTheFirstPane` pins it. Only a live
run surfaced this: no unit test that calls handlers directly can.

---

## 15. Live refresh and conflict-safe saves

### 15.1 Live refresh (F-1)

`Ctrl+L` / `-live` / `"live": true`. Implemented in
[pkg/controller/live.go](../pkg/controller/live.go) and
[pkg/model/watch.go](../pkg/model/watch.go).

**Model.** `Model.Watch(ctx, dir)` returns a channel of `WatchEvent`s that is
closed when `ctx` ends. An event carries no payload — just "something under
this prefix changed" — or an `Err` for status. The controller re-lists on each
event instead of patching the listing from deltas: `ls` already knows every
rule about synthetic directories, `.dir` markers and hidden keys, and a second
copy of those rules in an event applier would drift.

* **v3** watches `withTrail(dir)` with `WithPrefix` (so `/app` never sees
  `/apple`) and `WithRequireLeader`. A broken stream is re-established from the
  last revision seen + 1, so nothing is skipped; a compacted resume point turns
  into a "re-read everything" event; and a store revision *below* what the
  watch has seen (a recreated/restored cluster, B-21) restarts it from now.
* **v2** uses `KeysAPI.Watcher(dir, Recursive)`. `EventIndexCleared` (v2 keeps
  only 1000 events) becomes a re-read; any other error is reported and the
  watcher recreated after `watchRetry`.

`Model.Ping()` is the startup probe, reused as a periodic health check.

**Controller.** `liveState` is embedded in `Controller` and owned by the UI
goroutine; the watch and ping goroutines only reach it through `c.queue`
(`App.QueueUpdateDraw` in production, a synchronous call in tests).

* `syncWatches()` runs at the end of every `updateList`, so navigation, time
  travel and toggling the second pane re-point the watches without each having
  to remember to. Watches are indexed by *physical* pane, not active/inactive,
  because the panes swap roles and the watches must not. A pane pinned to a
  revision is never watched — the past does not change.
* `pumpWatch` coalesces bursts: the first change after a quiet spell is
  delivered at once, then at most one refresh per `defaultLiveGap` (500 ms).
  A busy prefix (`/registry` on Kubernetes) would otherwise re-list many times
  a second. Under a sustained write storm the e2e suite measures cursor
  latency at ~0.2 s.
* `refreshActive` is `updateList` without its side effects: no error modal (a
  failed background refresh goes to the header), no fall-back to another
  directory, and the cursor stays on the same *entry* (by map key), or the same
  row if the entry vanished. `quietDetails` suppresses the list's changed func
  while rows are rebuilt, so one refresh costs one details read.
* Each delivery carries the watch's `gen`; an event from a watch that has since
  been replaced is dropped.
* Ping every 5 s. A failure turns the header red (`⚠ LIVE: <error>`); the
  recovery restarts every watch from the present *and then* re-reads the panes
  (new watch first, so there is no gap) — the outage may not be replayable, and
  the cluster that came back may not be the one that left.

### 15.2 Conflict-safe saves (N-1)

`SetKeepTTL` grew an `expectModRev` argument; `> 0` makes the write a
compare-and-swap:

* **v3** — `Txn().If(ModRevision(k) = rev).Then(Put…).Else(Get k)`. A deleted
  key has ModRevision 0, so it fails the compare and is not resurrected. The
  `Else` read lets the conflict report what the key is now without a second
  round trip.
* **v2** — `SetOptions.PrevIndex`. `ErrorCodeTestFailed` → conflict,
  `ErrorCodeKeyNotFound` → deleted conflict.

Both return `*model.ConflictError{Expected, Actual, Deleted}`; nothing has been
written when it is returned.

**The base is a snapshot.** The editor captures a private copy of the node it
opened (`base`). `val.node` keeps being replaced by the on-focus re-read and
by live refreshes while the editor is open; comparing against *that* would
wave through precisely the concurrent write the check exists to catch.
`TestEditorBaseIsSnapshotNotLiveNode` and the `cas-live-*` e2e scenarios pin
it.

**Resolution** (`resolveConflict` / `conflictChoice`): *diff* shows the
server's value against the user's text (minus = server), *overwrite* saves
again — still as a CAS, against the revision the user was shown (the one in
the dialog, or the one the diff displayed, which the diff records), with the
key's *live* lease/TTL re-read at that moment — so a third writer landing
while the dialog is open is caught again rather than clobbered unseen
(`TestConflictOverwriteDoesNotClobberWriteMadeWhileDialogOpen`), *reload* reopens
the editor on the server's value, *keep editing* (also `Esc`) returns to the
editor with the text intact. A deleted key offers *recreate* (permanent — its
lease may be gone — and create-only: if someone recreated the key while the
dialog was open, it returns to the conflict dialog against their revision
instead of overwriting it), keep editing, or *discard*. The protected-
prefix confirmation happens once, before the first attempt; resolving a
conflict does not ask again.

`restoreRevision` is a CAS against the version it re-reads just before
writing, so an old value cannot silently revert someone else's change.

### 15.3 End-to-end suite

[test/e2e/e2e.py](../test/e2e/e2e.py) runs the real binary inside tmux, changes
etcd behind the UI's back and asserts on the captured screen. `make e2e` runs
it **hermetically** through [test/e2e/run.sh](../test/e2e/run.sh):

* its own compose project (`ew-e2e-<pid>`) from
  [test/e2e/docker-compose.yml](../test/e2e/docker-compose.yml) on four free
  loopback ports — etcd 3.5 (v3), etcd 3.3 (v2 API), an auth-enabled 3.5 with a
  5 s token TTL, and a 3.5 serving HTTPS with client-certificate auth;
* a throwaway CA, server and client certificates, plus a second CA nobody
  trusts for the negative cases, generated per run;
* a private tmux server (`tmux -L`) — the suite kills sessions freely and must
  never touch the developer's own tmux — and a temporary
  `ETCD_WALKER_STATE_DIR` for undo snapshots;
* `docker compose up --wait` on healthchecks, and teardown (`down -v`, temp dir
  removed) on success, failure or Ctrl+C. `EW_KEEP=1` leaves it up.
* the 3.5 clusters run with `--unsafe-no-fsync` and every container gets
  512 MB: on GitHub's runners a stalled WAL fsync froze etcd for seconds and
  failed unrelated scenarios with `context deadline exceeded` — even
  `etcdctl` inside the container timed out. (A tmpfs data dir would also
  avoid it, but would wipe the data on the `stop`/`start` the disconnect
  scenarios do.)
* on a failed run, `run.sh` prints `docker compose ps`, the containers'
  memory use and etcd's recent warnings/errors before tearing down, so a CI
  failure is diagnosable from its log alone.

CI runs it as the `e2e` job. Scenario groups:

| Group | Covers |
|-------|--------|
| rounds 1–3 | live create/update/delete/nested changes and cursor stability, toggling, dual panes, time travel, TTL/lease expiry, odd key names, every conflict-dialog path (huge, binary, protected), refreshes under an open dialog/editor, resize, disconnect, a paused server, a recreated cluster, compaction, auth token expiry, revoked permissions, write storms |
| gaps (`g-*`) | quick search under live refresh, the TTL dialog, create/rename/duplicate/delete from the UI, directory delete + undo snapshot restore, live from the config file, rapid navigation, v2 directory TTL, journal, history restore, a 3000-key directory, TLS/mTLS (good, untrusted CA, no client cert, skip-verify), F6 between live panes |
| faults (`f-*`, `EW_FAULTS=1`, root) | netem injected into the cluster container's namespace: 600 ms RTT, 30 % loss, a 100 % blackhole (no RST) during a save and at startup, and a link flapping every second |
| request economy (`vps-*`) | a 300-key (v3) / 160-key (v2) directory duplicated and renamed through the UI and checked key-for-key (B-27), a held-arrow cursor burst landing on the right key with its real value (B-31), a user whose role covers only `/app/` starting the walker and browsing it with `/` honestly refused (B-32) |
| outages (`b-*`; the network ones need `EW_FAULTS=1`) | a 75 s blackhole with writes landing meanwhile (live v3/v2 and non-live), the watch's resume point compacted away during an outage, RTT above the operation timeout (the `(cached)` marker and red header must both clear afterwards), SIGTERM, 300-character and 40-level-deep keys, a watched directory replaced by a key of the same name |

B-19..B-26 were found this way or by the gap review that wrote the `g-*`
scenarios; none was reachable from a unit test that calls handlers directly.

## 16. Tier 1 of SUGGESTIONS.md

**Startup** (`cmd/etcd-walker/env.go`, `config.Discover`). `applyEnv` overlays
the environment on the loaded config, so `resolve` keeps its two inputs (config,
flags) and the precedence is flag, environment, file. Three rules are there to
avoid mixing sources that do not belong together: an endpoint is one unit (host,
port and scheme), config files are never merged, and a password stays with its
user. A config named by `$ETCD_WALKER_CONFIG` must exist, for the reason in B-36.
`resolvePassword` runs after `resolve` and prompts only when nothing at all gave
a password.

**Expiry marks** (`leases.go`). The mark itself comes with the listing. The
remaining time does not, and a keep-alive renews a lease without any watch
event, so leases are asked for in the background and again only when the answer
can matter: when a lease could have entered the warning window, and every 10 s
while it is inside. Answers are cached by lease across re-listings, so a busy
directory in live mode does not ask again on each refresh. A lease that has
counted down locally is still only "expiring"; "expired" is the server's word.
Everything runs on the UI goroutine except the request itself, and `leaseGen`
drops answers to a listing that has been replaced.

**Find modes** (`match.go`). A query is compiled to a `matcher` before anything
is sent, so a bad pattern costs no request. Paths and values have separate
predicates because `/` is a separator only in the former.

**Recently modified** (`recent.go`). v3 sorts on the server with a limit.
Directory markers are filtered here, so the page is enlarged when they, and not
the end of the data, are why it came up short.

**Size guard** (`value.go`). The check sits in the journalling decorator, so
every write route and dry-run share it, and an import is checked whole before
its first write. It counts key and value only: it never refuses what the server
would take, and a write just under the limit that the server still refuses gets
a readable error (`explainSize`). With a raised limit the client's own 2 MiB
send cap is raised too.

**JSON** (`value.go`). The warning appears only when the value was a JSON object
or array before, or was empty: a file that merely starts with `[` is not JSON.
Reformatting changes white space only, never numbers, key order or duplicates.
