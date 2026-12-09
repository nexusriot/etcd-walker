# Etcd-walker — Configuration & usage

Everything a user can set or press. For the quick start see
[README.md](../README.md); for internals, building and testing see
[DESIGN.md](DESIGN.md).

- [Configuration sources](#configuration-sources)
- [Config file (JSON)](#config-file-json)
- [Command-line flags](#command-line-flags)
- [Configuration examples](#configuration-examples)
- [Authentication and TLS](#authentication-and-tls)
- [Hotkeys](#hotkeys)
- [Features](#features)
- [Working safely](#working-safely)
- [A local etcd to try it on](#a-local-etcd-to-try-it-on)

---

## Configuration sources

Settings come from three sources, applied in order (later ones win):

1. **Built-in defaults** — host `127.0.0.1`, port `2379`, protocol `auto`,
   timeout 5 s, undo snapshots **on**, single pane, live refresh off.
2. **JSON config file** — `/etc/etcd-walker/config.json`, or the path given
   with `-config`. The file is **optional**: if it does not exist the
   defaults are used silently.
3. **Command-line flags** — only flags actually given on the command line
   override the file; omitted flags leave the file's value alone.

---

## Config file (JSON)

Every field is optional:

```json
{
  "host": "127.0.0.1",
  "port": "2379",
  "protocol": "v3",
  "debug": false,

  "username": "root",
  "password": "supersecretpassword",

  "tls_enabled": false,
  "tls_ca_file":   "/etc/etcd-walker/ca.crt",
  "tls_cert_file": "/etc/etcd-walker/client.crt",
  "tls_key_file":  "/etc/etcd-walker/client.key",
  "tls_skip_verify": false,

  "timeout_seconds": 5,

  "read_only": false,
  "dry_run": false,
  "protected_prefixes": ["/registry"],

  "snapshot_before_delete": true,
  "dual_pane": false,
  "live": false
}
```

| Field             | Type    | Default     | Notes                                                |
|-------------------|---------|-------------|------------------------------------------------------|
| `host`            | string  | `127.0.0.1` | etcd host                                            |
| `port`            | string  | `2379`      | etcd port                                            |
| `protocol`        | string  | `auto`      | `v2`, `v3`, or `auto` (try v3, fall back to v2)      |
| `debug`           | bool    | `false`     | Debug-level logging on stderr                        |
| `username`        | string  | _empty_     | Auth username (gRPC auth on v3, basic auth on v2)    |
| `password`        | string  | _empty_     | Auth password                                        |
| `tls_enabled`     | bool    | `false`     | Use TLS (v3 only)                                    |
| `tls_ca_file`     | string  | _empty_     | CA certificate for verifying the server              |
| `tls_cert_file`   | string  | _empty_     | Client certificate for mutual TLS                    |
| `tls_key_file`    | string  | _empty_     | Client private key for mutual TLS                    |
| `tls_skip_verify` | bool    | `false`     | Skip server certificate validation (insecure)        |
| `timeout_seconds` | int     | `5`         | Per-operation timeout (`0` → 5)                      |
| `read_only`       | bool    | `false`     | Refuse every mutating action for the session         |
| `dry_run`         | bool    | `false`     | Record changes in the journal without performing them |
| `protected_prefixes` | []string | _empty_  | Prefixes needing a typed confirmation before any write; `"/"` protects everything |
| `snapshot_before_delete` | bool | `true`  | Save a local undo snapshot before a directory delete. Omitting the key keeps it **on** |
| `dual_pane`       | bool    | `false`     | Start with two panes side by side                    |
| `live`            | bool    | `false`     | Start with live refresh on (`Ctrl+L` toggles)        |

---

## Command-line flags

```
-config string             path to JSON config file (default "/etc/etcd-walker/config.json")
-host string               etcd host (e.g. 127.0.0.1)
-port string               etcd port (e.g. 2379)
-protocol string           etcd protocol: v2, v3, auto (default: auto)
-username string           etcd auth username
-password string           etcd auth password (consider using the config file)
-tls bool                  enable TLS for etcd v3
-tls-ca string             path to CA certificate file
-tls-cert string           path to client certificate file (mTLS)
-tls-key string            path to client key file (mTLS)
-tls-skip-verify bool      skip server certificate verification (insecure)
-timeout string            etcd operation timeout in seconds
-read-only bool            refuse every mutating action for this session
-dry-run bool              record changes without performing them
-protect string            comma-separated prefixes needing a typed
                           confirmation before any write (e.g. /registry)
-no-snapshot bool          do not save an undo snapshot before deleting a
                           directory (snapshots are on by default)
-dual bool                 start with two panes side by side
-live bool                 start with live refresh on (Ctrl+L toggles)
-debug bool                enable debug logging
-version                   print version, commit and platform, then exit
```

Boolean flags take the usual Go forms: `-read-only` alone turns the setting
on, `-read-only=false` turns it off — which is how you override a
`"read_only": true` from the config file for one session. `-no-snapshot` is
the negation of a default-on setting, so `-no-snapshot=false` re-enables
snapshots over a config file that disabled them. `-protect` **replaces** the
configured `protected_prefixes` rather than adding to them, so a session's
protection can always be read off its command line.

---

## Configuration examples

Minimal — local, insecure etcd v3:

```json
{ "protocol": "v3" }
```

Authenticated v3 over plain TCP:

```json
{
  "host": "etcd.internal",
  "port": "2379",
  "protocol": "v3",
  "username": "root",
  "password": "supersecretpassword"
}
```

Authenticated v3 over mutual TLS:

```json
{
  "host": "etcd.example.com",
  "port": "2379",
  "protocol": "v3",
  "username": "root",
  "password": "supersecretpassword",
  "tls_enabled": true,
  "tls_ca_file":   "/etc/etcd-walker/ca.crt",
  "tls_cert_file": "/etc/etcd-walker/client.crt",
  "tls_key_file":  "/etc/etcd-walker/client.key",
  "timeout_seconds": 10
}
```

The same, as a one-shot command without a config file:

```bash
etcd-walker \
  -host etcd.example.com -port 2379 \
  -protocol v3 -tls \
  -tls-ca /etc/etcd-walker/ca.crt \
  -tls-cert /etc/etcd-walker/client.crt \
  -tls-key  /etc/etcd-walker/client.key \
  -username root -password 'supersecretpassword'
```

---

## Authentication and TLS

Credentials are used by both backends — gRPC authentication on v3, HTTP basic
auth on v2. TLS is **v3 only**: the v2 backend always connects over plain
HTTP.

The header shows the cluster's auth state as `Auth: ON`, `Auth: OFF`, or
`Auth: ?` when the server did not report either way. Missing or wrong
credentials against an auth-enabled server show etcd's error in-app. A failed
TLS handshake is reported with its real cause (for example
`x509: certificate signed by unknown authority` or
`tls: certificate required`) rather than as a timeout.

---

## Hotkeys

`Ctrl+H` shows the same list in-app.

| Key             | Action                                       |
|-----------------|----------------------------------------------|
| `Enter`         | Enter directory                              |
| `Backspace`     | Go up one directory                          |
| `Ctrl+N`        | Create new key or directory                  |
| `Ctrl+D`        | Duplicate key or directory to a new path     |
| `Delete`        | Delete a key (confirm) or directory (type its name) |
| `Ctrl+E`        | Edit value (multi-line) / rename directory   |
| `Ctrl+R`        | Rename key or directory                      |
| `Ctrl+T`        | Set / clear TTL on a key (seconds or `1h30m`)|
| `Ctrl+V`        | Revision history of a key (v3): view / diff / restore |
| `Ctrl+G`        | Browse a past revision (v3): number, `-N`, or empty for live |
| `Ctrl+L`        | Toggle live refresh                          |
| `Ctrl+B`        | Show / hide the second pane                  |
| `Tab`           | Switch panes                                 |
| `F5` / `F6`     | Copy / move the selected entry to the other pane |
| `Ctrl+U`        | Undo snapshots — restore a deleted directory |
| `Ctrl+S` or `/` | Quick search inside the current level        |
| `Ctrl+F`        | Recursive find (paths, optionally values)    |
| `Ctrl+J`        | Jump to absolute or relative path            |
| `Ctrl+W`        | Export current directory to a JSON file      |
| `Ctrl+O`        | Import keys from a JSON file (file browser)  |
| `Ctrl+A`        | Session journal — review / export as etcdctl |
| `Ctrl+P`        | Copy current path to clipboard               |
| `Ctrl+Y`        | Copy current key value to clipboard          |
| `Ctrl+H`        | Hotkey help (`↓`/`↑`, `PgDn`/`PgUp`, `Home`/`End`; `Esc`, `Enter`, `q` or `Ctrl+H` closes) |
| `Ctrl+Q`        | Quit                                         |

In the value editor: `Ctrl+S` saves (refused if the key changed on the server
meanwhile, see conflict-safe saves below), `Esc` cancels, `Ctrl+Q` cancels and
quits.

---

## Features

**Browsing**

- File-explorer navigation; underscore-prefixed (hidden) keys are shown in
  yellow. v3 listings are keys-only — a key's value is fetched when the cursor
  rests on it (holding an arrow key reads only where it starts and stops) —
  so huge trees stay light to browse.
- Details pane: size, line count, SHA-256, live TTL, create/mod revision and
  version (v3), pretty-printed JSON, and an xxd-style hex preview for binary
  values. If the on-focus re-read fails, the pane says so and the row is
  greyed and marked `(cached)` — a stale value is never shown as live.
- Quick search in the current level (`/`), recursive find under the current
  directory (`Ctrl+F`, case-insensitive, optionally inside values), jump to a
  path (`Ctrl+J`).

**Editing**

- Create, edit (multi-line editor), rename (directories recursively),
  duplicate a key or subtree with TTLs/leases (`Ctrl+D`), delete.
- TTL (`Ctrl+T`) as seconds or a duration like `1h30m` — leases on v3, native
  TTL on v2. Editing a value keeps its TTL.
- **Conflict-safe saves**: the editor saves with a compare-and-swap on the
  revision it opened. If someone changed or deleted the key meanwhile,
  nothing is written and you choose **diff**, **overwrite** (still checked
  against what you were just shown), **reload** or **keep editing**; a
  deleted key offers **recreate**. A save that fails for any other reason
  reopens the editor with your text.

  ![Conflict diff: the server's value against your unsaved edit](../resources/04-conflict-diff.png)
- Export the current directory to JSON (`Ctrl+W`); import with overwrite or
  skip-existing modes (`Ctrl+O`, sample in
  [examples/import-sample.json](../examples/import-sample.json)).
- Copy a path or value to the clipboard (`Ctrl+P` / `Ctrl+Y`), with OSC52
  fallback for SSH/tmux (values over 10 kB are refused there, not truncated).

**History (v3)**

- **Revision history** (`Ctrl+V`): a key's stored revisions newest-first,
  old values, a coloured diff against the current value, and one-keystroke
  restore (compare-and-swap, keeps the live TTL).
- **Time travel** (`Ctrl+G`): pin a pane to a past revision of the whole
  keyspace. Listings, details, find and export all read at that revision;
  keys deleted since are visible again; the pane is read-only and its title
  reads `[ /dir @ rev 12345 ]`.

  | Entered   | Meaning                           |
  |-----------|-----------------------------------|
  | `12345`   | the keyspace as of revision 12345 |
  | `-100`    | a hundred revisions ago           |
  | _(empty)_ | back to the live cluster          |

  Both reach only as far back as the cluster's compaction point, which is
  reported plainly. The v2 store has no history, so both refuse there.

**Two panes and live refresh**

- `Ctrl+B` (or `-dual`) opens a second pane; `Tab` switches. Each pane keeps
  its own directory, cursor and revision — a past revision next to the live
  tree works well. `F5` / `F6` copy / move the selected entry into the other
  pane's directory, with no path to type.
- `Ctrl+L` (or `-live`) makes each pane watch its directory and re-list as
  the cluster changes, keeping the cursor on the same entry. The header shows
  `● LIVE`, or a red `⚠ LIVE: <error>` while the cluster is unreachable;
  watches restart by themselves when it comes back, even if it was recreated
  or restored to an older revision. Panes pinned to a past revision are not
  watched.

---

## Working safely

**Read-only** — nothing can be changed and the header says `[READ-ONLY]`;
the editor still opens, disabled, so long values can be read:

```bash
etcd-walker -host prod-etcd -read-only
```

**Protected prefixes** — editable everywhere except the paths that would take
the cluster down. A write on or under `/registry` asks you to type `registry`
first, on every write route (create, delete, rename, TTL, save, copy, import,
restore), including a bulk import that touches one protected key:

```bash
etcd-walker -host prod-etcd -protect /registry,/vault
```

**Dry run + journal** — make the edits as usual; they are recorded but never
sent. `Ctrl+A` lists every change the session made (in any mode) and exports
it as an `etcdctl` script or to the clipboard. Operations etcdctl cannot
reproduce from what was recorded (renames, copies, TTLs) appear as marked
comments, not as wrong commands:

```bash
etcd-walker -host prod-etcd -dry-run
```

**Directory deletes and undo snapshots** — deleting a directory requires
typing its name. Before the delete, the subtree is exported to
`$XDG_STATE_HOME/etcd-walker/snapshots` (falling back to
`~/.local/state/etcd-walker/snapshots`; `ETCD_WALKER_STATE_DIR` overrides
it), e.g. `20260828T140304-registry_pods.json`. `Ctrl+U` lists snapshots
newest-first to restore (overwrite or skip existing keys) or delete. If the
snapshot cannot be written, the delete does **not** happen; `-no-snapshot`
opts out. Restores are policy-gated and journaled like any bulk write, and
binary values survive byte for byte. Snapshots are stored unencrypted and
never pruned automatically.

---

## A local etcd to try it on

```bash
docker run -d --rm -p 2379:2379 --name etcd \
  quay.io/coreos/etcd:v3.5.21 etcd \
  --listen-client-urls http://0.0.0.0:2379 \
  --advertise-client-urls http://127.0.0.1:2379
docker exec etcd etcdctl put /demo/hello world
etcd-walker -protocol v3
```

For the v2 API use `quay.io/coreos/etcd:v3.3.27` with `--enable-v2=true` and
`-protocol v2`.
