## Etcd-walker
_Interactive TUI for browsing and managing etcd v2 / v3 datastores_

Navigate an etcd key-value store like a filesystem: browse, create, edit,
rename, delete, import and export keys and directories — over etcd v2 (HTTP)
or v3 (gRPC), with authentication and TLS.

![Two panes: the live tree next to the same directory at a past revision](resources/01-two-panes-live-and-past.png)

| Details pane: JSON value, revisions, TTL | Someone else changed the key while you were editing |
|---|---|
| ![Details pane](resources/02-details-json.png) | ![Conflict dialog](resources/03-conflict-dialog.png) |

### Highlights

- Conflict-safe saves (compare-and-swap) with a diff when someone else got there first
- Live refresh (`Ctrl+L`) and two panes (`Ctrl+B`) with copy/move between them
- Revision history (`Ctrl+V`) and time travel to any past revision (`Ctrl+G`, v3)
- TTLs with expiry warnings, recursive find (substring, glob, regex), recently modified keys (`Ctrl+K`), JSON import/export, clipboard (OSC52 over SSH)
- Read-only, protected prefixes, dry-run with an `etcdctl` journal, undo snapshots for directory deletes

### Install

Pre-built binaries (Linux, macOS, FreeBSD, Windows) and `.deb` / `.rpm` /
FreeBSD packages: [latest release](https://github.com/nexusriot/etcd-walker/releases/latest).
Releases from 0.11.3 on also carry a Windows installer.
Or build from source:

```bash
go build ./cmd/etcd-walker
```

The whole release — every binary and package plus `SHA256SUMS`, into
`dist/` — builds in a pinned, network-less docker container; only docker is
needed on the host:

```bash
make all
```

### Quick start

```bash
etcd-walker -host 127.0.0.1 -port 2379
```

A shell set up for `etcdctl` (`ETCDCTL_ENDPOINTS`, …) needs no flags. Or put the
connection in `~/.config/etcd-walker/config.json` or
`/etc/etcd-walker/config.json` (optional; any field
may be omitted, flags override it):

```json
{ "host": "127.0.0.1", "port": "2379", "protocol": "v3" }
```

Browsing production? Add `-read-only`. Press `Ctrl+H` for hotkeys, `Ctrl+Q`
to quit.

### Documentation

- [docs/CONFIGURE.md](docs/CONFIGURE.md) — all settings and flags, auth/TLS,
  hotkeys, features, safe-operation recipes
- [docs/DESIGN.md](docs/DESIGN.md) — architecture, building and packaging,
  testing, known limitations
- [docs/ROADMAP.md](docs/ROADMAP.md) — planned work

### License

See [LICENSE](LICENSE).
