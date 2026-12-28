# Etcd-walker — Feature suggestions by tier

Written 2026-12-28 against 0.16.0. This is a ranked reading of the open items
in [ROADMAP.md](ROADMAP.md), plus ideas that are not in the roadmap yet
(marked **new**). Ids such as `N-3` or `L-1` refer to ROADMAP.md and
[DESIGN.md §12](DESIGN.md). Effort is a rough guess: S is about a day, M a
few days, L a week or more.

Tiers are ordered by value for the effort. Within a tier, items are in the
order I would build them.

## Tier 1 — do first: small, removes daily friction

**Implemented 2026-12-28, not released yet** (DESIGN §16).

| # | Feature | Id | Effort | Why |
|---|---------|----|--------|-----|
| 1 | **Credential hygiene** — `-password-file`, an env var, and a prompt when a username is set without a password | N-3 | S | `-password` is readable in `ps`. A security gap in a tool whose recent work has been about safety. |
| 2 | **User-level config discovery** — `$ETCD_WALKER_CONFIG`, then `$XDG_CONFIG_HOME/etcd-walker/config.json`, then `/etc/…` | N-2 | S | The only default is `/etc/etcd-walker/config.json`, so a non-root user passes `-config` every run. |
| 3 | **Environment variables for connection settings**, including the `ETCDCTL_*` names (`ETCDCTL_ENDPOINTS`, `ETCDCTL_CACERT`, `ETCDCTL_CERT`, `ETCDCTL_KEY`, `ETCDCTL_USER`) | new | S | No setting is read from the environment today. A shell already set up for `etcdctl` would work with no flags. Order: flag, then env, then config file. |
| 4 | **Recently-modified view** — the last N changed keys under the current prefix | N-18 | S | One range read sorted by mod revision. It is the first question in an incident and nothing in the tool answers it. |
| 5 | **TTL marker in the listing** | N-12 | S | The v3 listing already carries the lease id and the row renderer ignores it. |
| 6 | **Lease expiry warnings** — highlight keys expiring within a configurable window | N-24 | S | Follows directly from item 5. |
| 7 | **Regex / glob in find** | N-9 | S | Find is substring-only; the predicate is the only thing that changes. |
| 8 | **Value size guard** — warn near `--max-request-bytes`, refuse before sending | N-22 | S | Today an oversized save fails with an opaque gRPC error. |
| 9 | **JSON helpers in the value editor** — validate on save (warn, do not block), pretty-print and minify | new | S | Many etcd values are JSON, and a broken one is usually found by the service that reads it. No validation or reformatting exists in the editor today. |
| 10 | **Copy the focused key as an `etcdctl put` line** | N-6 remainder | S | The journal covers whole sessions; the single-key variant was left open. |

## Tier 2 — next: larger, and they unblock other work

| # | Feature | Id | Effort | Why |
|---|---------|----|--------|-----|
| 11 | **Multiple endpoints and connection profiles** — `"profiles"` map, `-profile`, endpoint list, startup picker | F-11 | M | The client is built with one `host:port`, so one dead member means no session. Prerequisite for items 21 and 22. |
| 12 | **Paginated range operations** with a cancellable progress modal | F-9, L-1 | M | Find and export fetch the whole range in one request. Prerequisite for large clusters and for item 15. |
| 13 | **Pane-to-pane diff** — added, removed and changed keys between the two panes, drill into a value diff | F-21 | M | Two panes, per-pane revisions and the diff renderer already exist. "Same prefix at two revisions" is the interesting case. |
| 14 | **Sort and hiding filter** — sort by mod revision, size or TTL; filter that hides non-matching rows | N-8 | M | Listing order is fixed and search only moves the cursor. |
| 15 | **Prefix stats ("du" for etcd)** — key count and bytes per child prefix, largest keys | N-7 | M | Nothing shows where the database size went. Better after item 12. |
| 16 | **Connection state and startup screen** — dial after the UI is up, show progress and errors, reconnect outside live mode | N-4 remainder | M | An unreachable host is a blank terminal until the timeout. |
| 17 | **`$EDITOR` integration** for large values | F-10 | S–M | Suspend the app, edit a temp file, save through the existing conflict-safe path. |
| 18 | **Change log pane** — a scrolling tail of put and delete events under the current prefix, with revision and key | new | M | Live mode re-lists the directory but does not show what changed or in which order. The watch plumbing in `pkg/model/watch.go` is already there. |
| 19 | **Redact sensitive values** — mask values under configured prefixes until revealed | N-20 | M | Companion to protected prefixes for demos and screen shares. Must cover the details pane, previews, clipboard, exports and the journal. |
| 20 | **Undo for single-key operations** | N-10 | M | Snapshots cover directory deletes only (L-12). On v2 there is no revision history to fall back on. |

## Tier 3 — bigger bets: high value, large scope

| # | Feature | Id | Effort | Why |
|---|---------|----|--------|-----|
| 21 | **Cross-cluster copy and diff** — a pane per profile, `F5`/`F6` and the pane diff working across clusters | new, extends F-15 | L | Promoting config from staging to production is a common manual job. Needs item 11, and a model per pane instead of one per session. |
| 22 | **Kubernetes value decoding** — detect the `k8s\x00` envelope, name the resource, then decode | N-15 | L | Makes `/registry/` readable on the most common real etcd deployment. Probably the highest user-visible value in this file. |
| 23 | **Derive the policy from server RBAC** | N-17 | M–L | The session becomes read-only or prefix-protected from what the server will actually allow. |
| 24 | **Lease browser (v3)** — list leases, TTL, attached keys; revoke, keep alive, jump to key | F-8 | M–L | A new screen. Items 5 and 6 cover the common need first. |
| 25 | **Multi-select and batch operations** | F-6 | M–L | Batch delete first, then copy and move. Touches the guard, journal and snapshot paths. |
| 26 | **Prefix baseline / "what changed since"** | N-23 | M | A saved export diffed against the live tree. Shares its engine with item 13. |
| 27 | **Bulk find-and-replace under a prefix** with a dry-run preview | N-16 | M–L | Needs item 12 to be safe on large trees. |
| 28 | **Headless subcommands** — `export`, `import`, `diff` without the TUI, reusing the model | new | M | The export and import code is only reachable from the UI. Makes the tool scriptable and usable in CI. Check this against the "browser, not etcdctl" non-goal before starting. |
| 29 | **Drop the v2 backend** in a major version | F-13, L-4 | L | The only way off the 2020 gRPC pin and `dgrijalva/jwt-go`. Cleanup, not a feature. |

## Tier 4 — later, or only if someone asks

| # | Feature | Id | Effort | Why it waits |
|---|---------|----|--------|--------------|
| 30 | **Bookmarks and back/forward history** | F-17 | M | Useful, but `Ctrl+J` already covers most of it. Better once profiles exist. |
| 31 | **Cluster status pane** — members, leader, db size, alarms | F-14 | M | `etcdctl endpoint status` does this well already. |
| 32 | **Snapshot save** — cluster backup to a local file | F-18 | M | Close to the "not a cluster surgeon" non-goal. |
| 33 | **Auth management** — users, roles, grants | F-16 | L | Turns the browser into an admin console. Largest scope for the smallest audience. |
| 34 | **Attribute filters** — `ttl<60`, `size>1k`, `leased` | N-19 | M | Wait for item 14 and see whether sorting is enough. |
| 35 | **Diff any two keys, or a key against a file** | N-13 | S–M | Item 13 covers the common case. |
| 36 | **Snapshot housekeeping** — prune by age or count, optional encryption | new, L-12 | S–M | Snapshots are never pruned and are stored unencrypted. Matters only once they pile up. |
| 37 | **Details cache keyed by mod revision** | N-5 remainder, L-6 | S | Removes one round trip per cursor move on a slow link. Small gain after B-31. |
| 38 | **More export formats** — YAML, or an `etcdctl` script | new | S | Export is JSON only. The journal already knows how to emit `etcdctl` lines. |

## Suggested order

Tier 1 is done. Items 11 and 12 are the two that most other work depends
on, so they come before anything in Tier 3.
