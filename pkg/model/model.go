package model

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"

	"go.etcd.io/etcd/api/v3/mvccpb"
	"go.etcd.io/etcd/api/v3/v3rpc/rpctypes"
	// v3 client
	clientv3 "go.etcd.io/etcd/client/v3"
	// v2 client
	clientv2 "github.com/coreos/etcd/client"
)

type Model struct {
	backend   backend
	authLabel string
}

type Node struct {
	Name      string
	ClusterId string
	IsDir     bool
	Value     string
	// TTL is the remaining time-to-live in seconds for the key. 0 means the
	// key has no expiry (no lease attached in v3 / no TTL set in v2).
	TTL int64
	// LeaseID is the v3 lease currently attached to the key, or 0 when the key
	// has no lease. It lets a value edit re-attach the same lease (preserving
	// the running expiry) and lets setTTL revoke the superseded lease instead
	// of orphaning it. Always 0 for v2, which has native per-key TTL.
	LeaseID int64
	// CreateRev/ModRev are the etcd revisions at which the key was created and
	// last modified (v3), or the created/modified indexes (v2). Version is the
	// v3 per-key modification counter; always 0 for v2. All 0 when unknown
	// (e.g. directory nodes).
	CreateRev int64
	ModRev    int64
	Version   int64
}

// Revision is one stored version of a key, as returned by History. Rev is
// the etcd store revision that wrote it (the key's ModRevision at that
// point), Version the key's per-incarnation change counter (1 = the write
// that created the key), Value the value as of that write.
type Revision struct {
	Rev     int64
	Version int64
	Value   string
}

type Options struct {
	Host     string
	Port     string
	Protocol string // v2, v3, auto
	Username string
	Password string

	// TLS (v3 only)
	TLSEnabled    bool
	TLSCAFile     string
	TLSCertFile   string
	TLSKeyFile    string
	TLSSkipVerify bool

	// TimeoutSeconds for etcd operations; 0 defaults to 5s
	TimeoutSeconds int

	// MaxRequestBytes is the server's --max-request-bytes; 0 means etcd's
	// default (DefaultMaxRequestBytes).
	MaxRequestBytes int
}

// DefaultMaxRequestBytes is etcd's default --max-request-bytes.
const DefaultMaxRequestBytes = 1536 * 1024

// RequestLimit is the request size the server is taken to accept.
func (o Options) RequestLimit() int {
	if o.MaxRequestBytes > 0 {
		return o.MaxRequestBytes
	}
	return DefaultMaxRequestBytes
}

// hostPort joins the endpoint, bracketing an IPv6 host however it was given.
func (o Options) hostPort() string {
	return net.JoinHostPort(strings.Trim(o.Host, "[]"), o.Port)
}

func (m *Model) ProtocolVersion() string { return m.backend.proto() }
func (m *Model) AuthLabel() string {
	if m == nil || m.authLabel == "" {
		return "?"
	}
	return m.authLabel
}

func (m *Model) Ls(directory string) ([]*Node, error) { return m.backend.ls(directory, 0) }
func (m *Model) Get(key string) (*Node, error)        { return m.backend.get(key, 0) }
func (m *Model) Set(key, value string) error          { return m.backend.set(key, value) }

// The *At readers serve the same data as of an etcd revision. rev 0 means
// "as of now"; a positive rev reads the store as it was at that point, which
// is what the time-travel browser is built on. Only v3 keeps past revisions —
// the v2 backend refuses a non-zero rev rather than silently serving current
// data under a historical label.
func (m *Model) LsAt(directory string, rev int64) ([]*Node, error) {
	return m.backend.ls(directory, rev)
}
func (m *Model) GetAt(key string, rev int64) (*Node, error) { return m.backend.get(key, rev) }
func (m *Model) ExportAt(dir string, rev int64) (map[string]string, error) {
	return m.backend.export(dir, rev)
}

// ExportForDelete returns the revision of the subtree read on v3. V2 has
// no transaction that can guard a recursive delete and returns revision zero.
func (m *Model) ExportForDelete(dir string) (map[string]string, int64, error) {
	if b, ok := m.backend.(*v3Backend); ok {
		return b.exportWithRevision(dir, 0)
	}
	items, err := m.Export(dir)
	return items, 0, err
}

// DelDirAt deletes the subtree only if its remaining keys are no newer than
// the snapshot. Revision zero requests an unconditional delete.
func (m *Model) DelDirAt(dir string, rev int64) error {
	if rev == 0 {
		return m.DelDir(dir)
	}
	b, ok := m.backend.(*v3Backend)
	if !ok || rev < 0 {
		return fmt.Errorf("cannot guard directory deletion at revision %d", rev)
	}
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout*2)
	defer cancel()
	prefix := withTrail(dir)
	resp, err := b.cli.Txn(ctx).
		If(clientv3.Compare(clientv3.ModRevision(prefix).WithPrefix(), "<", rev+1)).
		Then(clientv3.OpDelete(prefix, clientv3.WithPrefix())).Commit()
	if err != nil {
		return err
	}
	if !resp.Succeeded {
		return fmt.Errorf("%s changed after the undo snapshot was read; delete cancelled", dir)
	}
	return nil
}

// DirSummary is what the details pane says about a directory.
type DirSummary struct {
	// Subdirs and Keys count the directory's direct children. When Complete
	// is false they only cover the first part of a large subtree, so they
	// are lower bounds.
	Subdirs, Keys int
	// Total is the number of keys anywhere under the directory (v3), or -1
	// when the backend cannot say cheaply (v2).
	Total    int64
	Complete bool
}

// dirSummarySample bounds how many key names a directory summary transfers.
// On v3 a directory's children can only be told apart by scanning every key
// beneath it, and the details pane did exactly that on every cursor move over
// a directory — all of /registry's key names, each time the cursor passed it
// (VPS round request audit). A subtree larger than this is summarised by its
// total key count, which the server reports without sending the keys.
const dirSummarySample = 1000

// DirSummaryAt summarises the directory dir as of rev (0 = now).
func (m *Model) DirSummaryAt(dir string, rev int64) (DirSummary, error) {
	return m.backend.dirSummary(dir, rev, dirSummarySample)
}

// SearchAt finds keys under dir as of rev (0 = now); mode says how query is
// read. A query that does not compile is reported before anything is sent.
func (m *Model) SearchAt(dir, query string, mode MatchMode, inValues bool, limit int, rev int64) ([]*Node, bool, error) {
	match, err := newMatcher(query, mode)
	if err != nil {
		return nil, false, err
	}
	return m.backend.search(dir, match, inValues, limit, rev)
}

// RecentAt returns the most recently modified keys anywhere under dir, newest
// first, at most limit of them; the bool reports that there are more. Values
// are not filled in.
func (m *Model) RecentAt(dir string, limit int, rev int64) ([]*Node, bool, error) {
	return m.backend.recent(dir, limit, rev)
}

// LeaseGone is the TTL LeaseTTLs reports for a lease that no longer exists.
const LeaseGone = -1

// LeaseTTLs returns the remaining seconds of each lease, LeaseGone for one that
// has expired. A lease the user may not read is left out. One small request per lease: callers bound how many they ask.
func (m *Model) LeaseTTLs(ids []int64) (map[int64]int64, error) {
	return m.backend.leaseTTLs(ids)
}

// Revision reports the cluster's current store revision — the upper bound for
// a time-travel read, and the anchor for relative ones ("100 revisions ago").
func (m *Model) Revision() (int64, error) { return m.backend.revision() }

// SetTTL writes key=value with a time-to-live of ttlSeconds. A ttlSeconds <= 0
// clears any existing expiry (the key becomes permanent).
func (m *Model) SetTTL(key, value string, ttlSeconds int64) error {
	return m.backend.setTTL(key, value, ttlSeconds, 0, 0)
}

// SetTTLAt is SetTTL as a compare-and-swap: the write lands only if the key's
// ModRev is still expectModRev — the revision value was read at — and fails
// with a *ConflictError otherwise. Without it, a TTL change rewrote a value
// read before the user confirmed (a protected prefix asks first), reverting
// whatever anyone wrote in between. leaseID is the key's lease as of that
// read, so the superseded lease can be reaped without reading the key again.
// expectModRev 0 behaves exactly like SetTTL.
func (m *Model) SetTTLAt(key, value string, ttlSeconds, leaseID, expectModRev int64) error {
	return m.backend.setTTL(key, value, ttlSeconds, leaseID, expectModRev)
}

// SetKeepTTL writes key=value while preserving the key's existing expiry,
// instead of dropping it the way a plain Set does. On v3 it re-attaches
// leaseID (0 = write the key without a lease); on v2 it re-applies ttlSeconds
// (0 = no expiry). This is what the value editor uses so editing a key no
// longer silently clears its TTL.
//
// expectModRev makes the write conditional (N-1): it only lands if the key's
// ModRev is still expectModRev — the revision the user's edit was based on —
// and otherwise fails with a *ConflictError instead of overwriting whatever
// someone else wrote in the meantime. 0 writes unconditionally.
func (m *Model) SetKeepTTL(key, value string, leaseID, ttlSeconds, expectModRev int64) error {
	return m.backend.setKeep(key, value, leaseID, ttlSeconds, expectModRev)
}
func (m *Model) MkDir(directory string) error { return m.backend.mkdir(directory) }

// Create makes a new key (isDir false, with value) or directory at path, and
// only if nothing is there yet — neither a key nor a directory. The check and
// the write are one request (a v3 transaction, a v2 create); the UI used to
// read first and write second, a request more and a window in which a
// concurrent create was silently overwritten. A taken path is *ExistsError.
func (m *Model) Create(path, value string, isDir bool) error {
	return m.backend.create(path, value, isDir)
}
func (m *Model) Del(key string) error                  { return m.backend.del(key) }
func (m *Model) DelDir(key string) error               { return m.backend.deldir(key) }
func (m *Model) RenameDir(oldDir, newDir string) error { return m.backend.renameDir(oldDir, newDir) }

// RenameKey and CopyKey write only onto a free path (no key, no directory
// there): a taken target is *ExistsError, checked by the server in the same
// request as the write.
func (m *Model) RenameKey(oldKey, newKey string) error        { return m.backend.renameKey(oldKey, newKey) }
func (m *Model) Export(dir string) (map[string]string, error) { return m.backend.export(dir, 0) }

// CopyKey duplicates a single key (value plus lease/TTL) to a new path,
// leaving the source untouched.
func (m *Model) CopyKey(src, dst string) error { return m.backend.copyKey(src, dst) }

// CopyDir duplicates a whole subtree (values plus leases/TTLs) under a new
// prefix, leaving the source untouched. Overlapping source/target is refused.
func (m *Model) CopyDir(srcDir, dstDir string) error { return m.backend.copyDir(srcDir, dstDir) }

// Search scans every key under dir for a case-insensitive substring match on
// the full key path — and on the value too when inValues is set. It returns
// at most limit nodes plus whether the result set was truncated at that cap.
func (m *Model) Search(dir, query string, inValues bool, limit int) ([]*Node, bool, error) {
	return m.SearchAt(dir, query, MatchSubstring, inValues, limit, 0)
}

// History returns the stored versions of a key, newest first, at most limit
// entries. The bool reports truncation by the limit; an oldest entry with
// Version > 1 instead means the rest of the history has been compacted away.
// v3 only — the v2 store keeps no previous key values.
func (m *Model) History(key string, limit int) ([]*Revision, bool, error) {
	return m.backend.history(key, limit)
}

// Import writes the given key/value pairs. Keys are normalized to absolute
// paths. When overwrite is false, keys that already exist as a value are
// skipped (existing directories never block a write). It returns how many
// keys were written and skipped; on the first write error it returns early
// with the counts accumulated so far.
//
// The writes are batched (v3: a few transactions instead of a read and a
// write per key), so the counts on error reflect whole batches: a batch that
// failed wrote nothing. Keys that normalize to the same path ("a", "/a/")
// are written once — the first in sorted order wins, the rest are skipped.
func (m *Model) Import(items map[string]string, overwrite bool) (written, skipped int, err error) {
	raw := make([]string, 0, len(items))
	for k := range items {
		raw = append(raw, k)
	}
	sort.Strings(raw)
	seen := make(map[string]bool, len(raw))
	pairs := make([]kvPair, 0, len(raw))
	for _, rawKey := range raw {
		key := normPath(rawKey)
		// Same guard create() applies interactively: a `.dir` key is the
		// internal directory marker, invisible in listings, and writing one
		// would turn its parent into a phantom directory. Export omits these,
		// so skipping keeps an export/import round-trip faithful.
		if key == "/" || IsReservedName(path.Base(key)) || seen[key] {
			skipped++
			continue
		}
		seen[key] = true
		pairs = append(pairs, kvPair{key: key, value: items[rawKey]})
	}
	w, s, err := m.backend.importItems(pairs, overwrite)
	return w, skipped + s, err
}

// kvPair is one normalized key and the value to write there.
type kvPair struct{ key, value string }

type backend interface {
	proto() string
	probe() error
	ls(directory string, rev int64) ([]*Node, error)
	get(key string, rev int64) (*Node, error)
	set(key, value string) error
	// setTTL with expectModRev > 0 is a compare-and-swap on the key's ModRev,
	// and leaseID the lease it carried then (see Model.SetTTLAt).
	setTTL(key, value string, ttlSeconds, leaseID, expectModRev int64) error
	// setKeep writes while preserving the key's expiry; expectModRev > 0 makes
	// it a compare-and-swap on the key's ModRev (see Model.SetKeepTTL).
	setKeep(key, value string, leaseID, ttlSeconds, expectModRev int64) error
	// watch streams a notification whenever anything under dir changes,
	// until ctx is cancelled (see Model.Watch).
	watch(ctx context.Context, dir string) <-chan WatchEvent
	mkdir(directory string) error
	create(path, value string, isDir bool) error // fails with *ExistsError
	del(key string) error
	deldir(key string) error
	renameDir(oldDir, newDir string) error
	renameKey(oldKey, newKey string) error
	copyKey(src, dst string) error
	copyDir(srcDir, dstDir string) error
	search(dir string, match matcher, inValues bool, limit int, rev int64) ([]*Node, bool, error)
	recent(dir string, limit int, rev int64) ([]*Node, bool, error)
	leaseTTLs(ids []int64) (map[int64]int64, error)
	// dirSummary reads at most sample key names (see Model.DirSummaryAt).
	dirSummary(dir string, rev int64, sample int) (DirSummary, error)
	history(key string, limit int) ([]*Revision, bool, error)
	authStatus() (enabled bool, known bool, err error)
	export(dir string, rev int64) (map[string]string, error)
	// importItems writes normalized pairs; without overwrite, keys that
	// already hold a value are skipped (see Model.Import).
	importItems(items []kvPair, overwrite bool) (written, skipped int, err error)
	// revision reports the store's current revision.
	revision() (int64, error)
}

func NewModel(opts Options) (*Model, error) {
	host, port := opts.Host, opts.Port

	if strings.TrimSpace(opts.Username) == "" && strings.TrimSpace(opts.Password) != "" {
		return nil, fmt.Errorf("auth misconfigured: password is set but username is empty (set --username or username in config)")
	}
	proto := strings.ToLower(strings.TrimSpace(opts.Protocol))
	if opts.TLSEnabled && proto != "v3" && proto != "auto" {
		// The v2 backend only speaks plain HTTP. Running it with TLS requested
		// would quietly send the session (and its basic-auth credentials) in
		// cleartext to an endpoint the user believes is encrypted.
		return nil, fmt.Errorf("TLS is enabled but protocol %q does not support it: TLS is v3 only (use -protocol v3 or auto, or turn TLS off)", opts.Protocol)
	}
	switch proto {

	case "v3":
		b3, err := newV3Backend(opts)
		if err != nil {
			return nil, fmt.Errorf("v3 init failed: %w", err)
		}
		if err := b3.probe(); err != nil {
			b3.close()
			return nil, fmt.Errorf("v3 probe failed: %w", b3.explainTLS(err))
		}

		return &Model{backend: b3, authLabel: authLabelOf(b3)}, nil

	case "auto":
		var v3err error
		if b3, err := newV3Backend(opts); err != nil {
			v3err = err
		} else {
			perr := b3.probe()
			v3err = b3.explainTLS(perr)
			switch {
			case perr == nil:
				return &Model{backend: b3, authLabel: authLabelOf(b3)}, nil
			case isAuthRequiredErr(perr):
				b3.close()
				return nil, fmt.Errorf("etcd auth is enabled; provide --username/--password (or set them in config). Original: %w", perr)
			default:
				// Unreachable over v3; drop the client before trying v2 so its
				// reconnect loop does not run for the rest of the session.
				b3.close()
			}
		}
		if opts.TLSEnabled {
			// No plaintext fallback: v2 has no TLS, so falling back would
			// downgrade the connection and send any credentials in the clear
			// to the very endpoint TLS was meant to protect.
			return nil, fmt.Errorf("auto: v3 over TLS failed at %s:%s and v2 is not tried because it has no TLS: %w", host, port, v3err)
		}
		if b2, err := newV2Backend(opts); err == nil {
			if err := b2.probe(); err == nil {
				return &Model{backend: b2, authLabel: authLabelOf(b2)}, nil
			} else if isAuthRequiredErr(err) {
				return nil, fmt.Errorf("etcd auth is enabled; provide --username/--password (or set them in config). Original: %w", err)
			}
		}

		if v3err != nil {
			// Say why v3 failed: with TLS on, "neither reachable" alone hides a
			// certificate problem behind what reads like a dead host.
			return nil, fmt.Errorf("auto: neither v3 nor v2 reachable at %s:%s (v3: %v)", host, port, v3err)
		}
		return nil, fmt.Errorf("auto: neither v3 nor v2 reachable at %s:%s", host, port)

	default: // v2
		b2, err := newV2Backend(opts)
		if err != nil {
			return nil, fmt.Errorf("v2 init failed: %w", err)
		}
		if err := b2.probe(); err != nil {
			return nil, fmt.Errorf("v2 probe failed: %w", err)
		}
		return &Model{backend: b2, authLabel: authLabelOf(b2)}, nil
	}
}

// authReporter is the one piece of backend authLabelOf needs.
type authReporter interface {
	authStatus() (enabled bool, known bool, err error)
}

// authLabelOf renders the header's Auth field for a connected backend.
// "?" means the server did not tell us either way.
func authLabelOf(b authReporter) string {
	enabled, known, _ := b.authStatus()
	switch {
	case !known:
		return "?"
	case enabled:
		return "ON"
	default:
		return "OFF"
	}
}

// lessor is the slice of clientv3.Lease the walker actually uses. Narrowing
// it keeps the field injectable in tests (*clientv3.Client satisfies it
// through its embedded Lease).
type lessor interface {
	Grant(ctx context.Context, ttl int64) (*clientv3.LeaseGrantResponse, error)
	Revoke(ctx context.Context, id clientv3.LeaseID) (*clientv3.LeaseRevokeResponse, error)
	TimeToLive(ctx context.Context, id clientv3.LeaseID, opts ...clientv3.LeaseOption) (*clientv3.LeaseTimeToLiveResponse, error)
}

type v3Backend struct {
	cli    clientv3.KV
	lessor lessor
	// watcher serves the live mode (Model.Watch). *clientv3.Client in
	// production; nil in unit tests that do not exercise watching.
	watcher clientv3.Watcher
	c       *clientv3.Client
	// tlsCfg/addr let a failed probe be explained (explainTLS); nil without TLS.
	tlsCfg  *tls.Config
	addr    string
	timeout time.Duration
	// txnOps caps operations per transaction; 0 means etcd's default
	// --max-txn-ops. It is lowered when a server refuses a batch as too big.
	txnOps int
	// revMu guards the last store revision a response reported and when,
	// shared by the ping and every watch's backwards-revision check.
	revMu  sync.Mutex
	revObs int64
	revAt  time.Time
}

// noteRev records the store revision a response header reported, stamped
// with when the request was SENT: the server served it no earlier than
// that, so a watch event delivered after the stamp is never older than the
// observation. Stamping on receipt let a ping served at R but processed
// after the watch saw R+1 pass for fresh, and the watch then took the
// cluster for one that went backwards (review finding). Of two racing
// observations the one sent later wins.
func (b *v3Backend) noteRev(rev int64, sent time.Time) {
	if rev <= 0 {
		return
	}
	b.revMu.Lock()
	if !sent.Before(b.revAt) {
		b.revObs, b.revAt = rev, sent
	}
	b.revMu.Unlock()
}

func (b *v3Backend) lastRev() (int64, time.Time) {
	b.revMu.Lock()
	defer b.revMu.Unlock()
	return b.revObs, b.revAt
}

const (
	// defaultMaxTxnOps is etcd's default --max-txn-ops.
	defaultMaxTxnOps = 128
	// txnByteBudget keeps a batch well under etcd's default 1.5 MiB
	// --max-request-bytes. A single larger value still goes alone.
	txnByteBudget = 1 << 20
	// historyWatchSpan bounds how many store revisions a history read may
	// ask the server to replay in one watch (see history). Replaying is one
	// round trip instead of one per version, but the server scans every
	// revision in the span, whichever key it touched.
	historyWatchSpan = 10000
)

func (b *v3Backend) maxOps() int {
	if b.txnOps > 0 {
		return b.txnOps
	}
	return defaultMaxTxnOps
}

// batchLen returns how many of the leading items fit in one transaction:
// at most maxOps of them and, past the first, at most txnByteBudget bytes.
func batchLen(n, maxOps int, size func(i int) int) int {
	bytes := 0
	for i := 0; i < n; i++ {
		if i >= maxOps {
			return i
		}
		bytes += size(i)
		if i > 0 && bytes > txnByteBudget {
			return i
		}
	}
	return n
}

func opSize(op clientv3.Op) int { return len(op.KeyBytes()) + len(op.ValueBytes()) + 16 }

// IsTooLarge reports a write the server (or the client's send cap) refused for
// its size.
func IsTooLarge(err error) bool {
	return isBatchTooBig(err) && !strings.Contains(err.Error(), "too many operations")
}

// isBatchTooBig reports a transaction refused for its size: too many ops
// for the server's --max-txn-ops, or too many bytes for its
// --max-request-bytes (or the client's send limit) — both configurable
// below the defaults the batches are sized for. A request past the server's
// gRPC receive limit (--max-request-bytes plus 512 KiB) never reaches etcd
// and comes back as a gRPC ResourceExhausted "received message larger than
// max" instead; it used to fail the whole import on a server with a lowered
// limit (VPS round 5). A smaller batch fixes all of them.
func isBatchTooBig(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, rpctypes.ErrTooManyOps) || errors.Is(err, rpctypes.ErrRequestTooLarge) {
		return true
	}
	s := err.Error()
	return strings.Contains(s, "too many operations in txn request") ||
		strings.Contains(s, "request is too large") ||
		strings.Contains(s, "trying to send message larger than max") ||
		strings.Contains(s, "received message larger than max")
}

// commitOps applies ops in as few transactions as the server accepts. Each
// transaction is atomic, the whole sequence is not. guard, when given, is
// checked by the transaction holding the last op: if it fails that batch is
// not applied and commitOps reports false (every earlier batch has landed).
func (b *v3Backend) commitOps(ops []clientv3.Op, guard ...clientv3.Cmp) (bool, error) {
	for len(ops) > 0 {
		n := batchLen(len(ops), b.maxOps(), func(i int) int { return opSize(ops[i]) })
		ctx, cancel := context.WithTimeout(context.Background(), b.treeTimeout())
		txn := b.cli.Txn(ctx)
		if n == len(ops) && len(guard) > 0 {
			txn = txn.If(guard...)
		}
		resp, err := txn.Then(ops[:n]...).Commit()
		cancel()
		if err != nil {
			if isBatchTooBig(err) && n > 1 {
				b.txnOps = n / 2
				continue
			}
			return false, err
		}
		if !resp.Succeeded {
			return false, nil
		}
		ops = ops[n:]
	}
	return true, nil
}

func isAuthRequiredErr(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "user name is empty") ||
		strings.Contains(s, "authentication required") ||
		strings.Contains(s, "permission denied")
}

func newV3Backend(opts Options) (*v3Backend, error) {
	timeout := time.Duration(opts.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Second
	}

	scheme := "http"
	var tlsCfg *tls.Config

	if opts.TLSEnabled {
		scheme = "https"
		// #nosec G402 — InsecureSkipVerify is an explicit opt-in via config
		tlsCfg = &tls.Config{InsecureSkipVerify: opts.TLSSkipVerify} //nolint:gosec

		if opts.TLSCAFile != "" {
			caCert, err := os.ReadFile(opts.TLSCAFile)
			if err != nil {
				return nil, fmt.Errorf("read TLS CA file: %w", err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(caCert) {
				return nil, fmt.Errorf("invalid TLS CA cert in %s", opts.TLSCAFile)
			}
			tlsCfg.RootCAs = pool
		}

		if (opts.TLSCertFile == "") != (opts.TLSKeyFile == "") {
			// Half a client keypair used to be dropped silently, so an
			// intended mTLS session connected without a certificate and failed
			// later with a handshake error that never mentioned the missing half.
			return nil, fmt.Errorf("mutual TLS needs both a client certificate and its key (got cert %q, key %q)", opts.TLSCertFile, opts.TLSKeyFile)
		}
		if opts.TLSCertFile != "" && opts.TLSKeyFile != "" {
			cert, err := tls.LoadX509KeyPair(opts.TLSCertFile, opts.TLSKeyFile)
			if err != nil {
				return nil, fmt.Errorf("load TLS client keypair: %w", err)
			}
			tlsCfg.Certificates = []tls.Certificate{cert}
		}
	}

	cfg := clientv3.Config{
		Endpoints:   []string{scheme + "://" + opts.hostPort()},
		DialTimeout: timeout,
		Logger:      zap.NewNop(),
		TLS:         tlsCfg,
		// Without keepalives a connection whose packets silently vanish (a
		// partition, a dropped NAT entry — no RST) is never declared dead:
		// every RPC queues behind TCP retransmits that back off for minutes,
		// so the session stayed red long after the network returned (VPS
		// fault round B, 75 s blackhole). Probe it, and redial quickly.
		// Pings are only sent while a stream (the live watch) is open: etcd's
		// server refuses pings on idle connections (PermitWithoutStream=false
		// in its enforcement policy) and would GOAWAY us for them.
		DialKeepAliveTime:    10 * time.Second,
		DialKeepAliveTimeout: 5 * time.Second,
		DialOptions: []grpc.DialOption{grpc.WithConnectParams(grpc.ConnectParams{
			Backoff: backoff.Config{
				BaseDelay:  500 * time.Millisecond,
				Multiplier: 1.6,
				Jitter:     0.2,
				MaxDelay:   5 * time.Second, // gRPC's default is 120 s
			},
			MinConnectTimeout: timeout,
		})},
	}
	if limit := opts.RequestLimit(); limit > DefaultMaxRequestBytes {
		// The client has its own send cap (2 MiB); without this it would
		// refuse what a server with a raised limit accepts.
		cfg.MaxCallSendMsgSize = limit + 512*1024
	}
	if opts.Username != "" {
		cfg.Username = opts.Username
		cfg.Password = opts.Password
	}

	c, err := clientv3.New(cfg)
	if err != nil {
		return nil, err
	}
	return &v3Backend{cli: clientv3.NewKV(c), lessor: c, watcher: c, c: c, timeout: timeout,
		tlsCfg: tlsCfg, addr: opts.hostPort()}, nil
}

func (b *v3Backend) proto() string { return "v3" }

// close releases the underlying gRPC client. Callers that abandon a backend
// (a failed probe, an auto-mode fallback to v2) must call it, otherwise the
// client's reconnect loop keeps hammering the endpoint for the whole session.
func (b *v3Backend) close() {
	if b != nil && b.c != nil {
		_ = b.c.Close()
	}
}

// probe checks reachability (and surfaces auth errors) with a minimal
// keys-only, limit-1 request instead of pulling the whole keyspace the way
// ls("/") would.
func (b *v3Backend) probe() error {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	sent := time.Now()
	resp, err := b.cli.Get(ctx, "/", clientv3.WithPrefix(), clientv3.WithKeysOnly(), clientv3.WithLimit(1))
	if err == nil {
		b.noteRev(resp.Header.GetRevision(), sent)
	}
	if isPermissionDenied(err) {
		// The server took our credentials (a wrong password fails with
		// "invalid user ID or password", none at all with "user name is
		// empty") but the role may not read "/": one scoped to a prefix
		// such as /app/, the usual multi-tenant setup. The cluster is
		// reachable and we are logged in; refusing to start made the tool
		// unusable for every such user (VPS round, found pre-existing).
		return nil
	}
	return err
}

// isPermissionDenied reports an authenticated request the user's role does
// not allow.
func isPermissionDenied(err error) bool {
	return err != nil && (errors.Is(err, rpctypes.ErrPermissionDenied) ||
		strings.Contains(err.Error(), "permission denied"))
}

// ttlForLease returns the remaining seconds for a lease id, or 0 when the
// lease is absent/expired or cannot be resolved. b.lessor is nil in unit
// tests, so callers tolerate a 0 result.
func (b *v3Backend) ttlForLease(ctx context.Context, lease int64) int64 {
	if lease == 0 || b.lessor == nil {
		return 0
	}
	resp, err := b.lessor.TimeToLive(ctx, clientv3.LeaseID(lease))
	if err != nil || resp.TTL < 0 {
		return 0
	}
	return resp.TTL
}

const dirMarker = ".dir"

// IsReservedName reports whether a basename is reserved for internal
// bookkeeping (the v3 directory marker). Creating a key with this name would
// make it invisible in listings and turn its parent into a phantom directory.
func IsReservedName(name string) bool { return name == dirMarker }

func normPath(p string) string {
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	for strings.Contains(p, "//") {
		p = strings.ReplaceAll(p, "//", "/")
	}
	if p == "/" {
		return "/"
	}
	return strings.TrimRight(p, "/")
}

// underOrEqual reports whether b is the same directory as a or nested under a.
func underOrEqual(a, b string) bool {
	a, b = normPath(a), normPath(b)
	if a == b {
		return true
	}
	if a == "/" {
		return true
	}
	return strings.HasPrefix(b, a+"/")
}

func dirsOverlap(a, b string) bool { return underOrEqual(a, b) || underOrEqual(b, a) }

// renameDirGuard rejects directory renames whose source and target overlap.
// Both backends copy the subtree and then delete the source prefix; if the
// paths are nested, that delete would also wipe the freshly copied data.
func renameDirGuard(oldDir, newDir string) error {
	o, n := normPath(oldDir), normPath(newDir)
	if dirsOverlap(o, n) {
		return fmt.Errorf("cannot rename directory %s to %s: paths overlap (would cause data loss)", o, n)
	}
	return nil
}

// copyDirGuard rejects copies whose source and target overlap: the copy would
// land inside the tree being copied (or bury the target's own source),
// producing a tangled hierarchy nobody intends.
func copyDirGuard(srcDir, dstDir string) error {
	s, d := normPath(srcDir), normPath(dstDir)
	if dirsOverlap(s, d) {
		return fmt.Errorf("cannot copy directory %s to %s: paths overlap", s, d)
	}
	return nil
}

func withTrail(p string) string {
	p = normPath(p)
	if p == "/" {
		return "/"
	}
	return p + "/"
}

// atRev appends the revision option when rev > 0, so one read path serves both
// "as of now" and a pinned historical revision. etcd rejects rev <= 0 as an
// explicit option, which is why 0 means "leave it off" rather than "revision 0".
func atRev(rev int64, opts ...clientv3.OpOption) []clientv3.OpOption {
	if rev > 0 {
		opts = append(opts, clientv3.WithRev(rev))
	}
	return opts
}

// revision reports the store's current revision, taken from the header of a
// point read of a key nobody has (so the cost is one index lookup, not a scan).
func (b *v3Backend) revision() (int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	sent := time.Now()
	resp, err := b.cli.Get(ctx, "/", clientv3.WithCountOnly())
	if err != nil {
		return 0, err
	}
	b.noteRev(resp.Header.GetRevision(), sent)
	return resp.Header.GetRevision(), nil
}

func (b *v3Backend) ls(directory string, rev int64) ([]*Node, error) {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()

	// Keys-only: a listing only needs names to build the tree level, and the
	// details pane re-fetches the focused key anyway. Transferring every value
	// under the prefix made listing large trees painfully heavy.
	prefix := withTrail(directory)
	resp, err := b.cli.Get(ctx, prefix, atRev(rev, clientv3.WithPrefix(), clientv3.WithKeysOnly())...)
	if err != nil {
		return nil, err
	}

	clusterID := fmt.Sprintf("%d", resp.Header.GetClusterId())

	type childInfo struct {
		isDir   bool
		hasFile bool
		lease   int64
	}
	children := map[string]*childInfo{}

	for _, kv := range resp.Kvs {
		rest := childPath(prefix, kv.Key)
		if rest == "" {
			continue
		}
		parts := strings.SplitN(rest, "/", 2)
		child := parts[0]
		if child == "" || child == dirMarker {
			continue
		}
		ci := children[child]
		if ci == nil {
			ci = &childInfo{}
			children[child] = ci
		}
		if len(parts) == 2 {
			ci.isDir = true
		} else {
			ci.hasFile = true
			ci.lease = kv.Lease
		}
	}

	names := make([]string, 0, len(children))
	for n := range children {
		names = append(names, n)
	}
	sort.Strings(names)

	var nodes []*Node
	root := strings.TrimSuffix(prefix, "/")
	for _, name := range names {
		ci := children[name]
		full := root + "/" + name
		if ci.isDir {
			nodes = append(nodes, &Node{Name: full, IsDir: true, ClusterId: clusterID})
		}
		if ci.hasFile {
			// Value is deliberately left empty (keys-only listing) — the
			// details pane re-reads the focused key, which is also where the
			// TTL countdown comes from. Carry the cheap lease id (still
			// present in keys-only responses) for the on-focus refresh.
			nodes = append(nodes, &Node{
				Name:      full,
				IsDir:     false,
				ClusterId: clusterID,
				LeaseID:   ci.lease,
			})
		}
	}
	return nodes, nil
}

// childPath returns key's path below prefix with leading and doubled slashes
// collapsed, or "" for the prefix itself. The prefix is stripped from the RAW
// key: normalising first turned a key written as "/d/" into "/d", which no
// longer carries the prefix "/d/" and was then listed inside /d as a phantom
// child "d" (VPS round corner case).
func childPath(prefix string, key []byte) string {
	k := string(key)
	if !strings.HasPrefix(k, prefix) {
		k = normPath(k) // keys under "/" written without the leading slash collapse here
		if !strings.HasPrefix(k, prefix) {
			return ""
		}
	}
	rest := strings.TrimLeft(strings.TrimPrefix(k, prefix), "/")
	for strings.Contains(rest, "//") {
		rest = strings.ReplaceAll(rest, "//", "/")
	}
	return rest
}

// countChildren tallies the direct children named by the keys under prefix,
// the same way ls builds a listing level (markers skipped, a name that is both
// a key and a directory counted as both).
func countChildren(prefix string, keys [][]byte) (subdirs, files int) {
	dirs, plain := map[string]bool{}, map[string]bool{}
	for _, raw := range keys {
		rest := childPath(prefix, raw)
		if rest == "" {
			continue
		}
		parts := strings.SplitN(rest, "/", 2)
		if parts[0] == "" || parts[0] == dirMarker {
			continue
		}
		if len(parts) == 2 {
			dirs[parts[0]] = true
		} else {
			plain[parts[0]] = true
		}
	}
	return len(dirs), len(plain)
}

func (b *v3Backend) dirSummary(dir string, rev int64, sample int) (DirSummary, error) {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	prefix := withTrail(dir)
	// One bounded request: the names of the first sample keys, plus the
	// server's count of every key in the range (Count ignores the limit).
	resp, err := b.cli.Get(ctx, prefix, atRev(rev, clientv3.WithPrefix(), clientv3.WithKeysOnly(), clientv3.WithLimit(int64(sample)))...)
	if err != nil {
		return DirSummary{}, err
	}
	keys := make([][]byte, 0, len(resp.Kvs))
	markers := int64(0)
	for _, kv := range resp.Kvs {
		keys = append(keys, kv.Key)
		if strings.HasSuffix(string(kv.Key), "/"+dirMarker) {
			markers++
		}
	}
	s := DirSummary{Total: resp.Count, Complete: !resp.More && int64(len(resp.Kvs)) >= resp.Count}
	if s.Complete {
		s.Total -= markers // markers are bookkeeping, not keys anyone wrote
	}
	s.Subdirs, s.Keys = countChildren(prefix, keys)
	return s, nil
}

func (b *v3Backend) get(key string, rev int64) (*Node, error) {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()

	k := normPath(key)
	pfx := withTrail(k)

	// The key itself and the directory probe go out together as one
	// read-only transaction: a directory or a missing key used to cost a
	// second round trip. A user whose role covers the key but not the
	// prefix below it gets "permission denied" for the pair; for them fall
	// back to asking one at a time, exactly as before.
	exact, dirProbe, err := b.getPair(ctx, k, pfx, rev)
	if err != nil {
		return nil, err
	}
	if len(exact.Kvs) > 0 {
		kv := exact.Kvs[0]
		return &Node{
			Name:      k,
			IsDir:     false,
			Value:     string(kv.Value),
			ClusterId: fmt.Sprintf("%d", exact.Header.GetClusterId()),
			TTL:       b.ttlForLease(ctx, kv.Lease),
			LeaseID:   kv.Lease,
			CreateRev: kv.CreateRevision,
			ModRev:    kv.ModRevision,
			Version:   kv.Version,
		}, nil
	}

	if dirProbe == nil {
		if dirProbe, err = b.cli.Get(ctx, pfx, atRev(rev, clientv3.WithPrefix(), clientv3.WithKeysOnly(), clientv3.WithLimit(1))...); err != nil {
			return nil, err
		}
	}
	if len(dirProbe.Kvs) > 0 {
		return &Node{
			Name:      k,
			IsDir:     true,
			ClusterId: fmt.Sprintf("%d", dirProbe.Header.GetClusterId()),
		}, nil
	}

	return nil, fmt.Errorf("not found: %s", k)
}

// getPair reads key k and probes for anything under pfx in one round trip.
// dirProbe is nil when only the exact read could be made (the fallback for
// a role without access to the prefix); the caller probes itself if needed.
func (b *v3Backend) getPair(ctx context.Context, k, pfx string, rev int64) (exact, dirProbe *clientv3.GetResponse, err error) {
	resp, err := b.cli.Txn(ctx).Then(
		clientv3.OpGet(k, atRev(rev)...),
		clientv3.OpGet(pfx, atRev(rev, clientv3.WithPrefix(), clientv3.WithKeysOnly(), clientv3.WithLimit(1))...),
	).Commit()
	if err == nil && len(resp.Responses) == 2 {
		exact = (*clientv3.GetResponse)(resp.Responses[0].GetResponseRange())
		dirProbe = (*clientv3.GetResponse)(resp.Responses[1].GetResponseRange())
		if exact != nil && dirProbe != nil {
			// Ranges nested in a txn carry a bare header (no cluster id);
			// the transaction's own header is the authoritative one.
			exact.Header, dirProbe.Header = resp.Header, resp.Header
			return exact, dirProbe, nil
		}
	}
	if err != nil && !isAuthRequiredErr(err) {
		return nil, nil, err
	}
	exact, err = b.cli.Get(ctx, k, atRev(rev)...)
	if isPermissionDenied(err) {
		// A role granted the prefix "k/" but not the key "k" itself — the
		// usual shape of a scoped role — must still be able to open its own
		// directory: probe below it instead of giving up on the key's denial.
		probe, perr := b.cli.Get(ctx, pfx, atRev(rev, clientv3.WithPrefix(), clientv3.WithKeysOnly(), clientv3.WithLimit(1))...)
		if perr != nil {
			return nil, nil, err
		}
		return &clientv3.GetResponse{Header: probe.Header}, probe, nil
	}
	return exact, nil, err
}

func (b *v3Backend) set(key, value string) error {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	_, err := b.cli.Put(ctx, normPath(key), value)
	return err
}

func (b *v3Backend) setTTL(key, value string, ttlSeconds, leaseID, expectModRev int64) error {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	k := normPath(key)

	// Note the lease currently on the key (if any) so we can revoke it once the
	// key points at its replacement; otherwise every TTL change would orphan a
	// lease that keeps ticking on the server. A conditional write already
	// knows it from the read it is conditional on.
	oldLease := clientv3.LeaseID(leaseID)
	if expectModRev <= 0 {
		if cur, err := b.cli.Get(ctx, k); err == nil && cur.Count > 0 {
			oldLease = clientv3.LeaseID(cur.Kvs[0].Lease)
		}
	}

	var opts []clientv3.OpOption
	var granted clientv3.LeaseID
	if ttlSeconds > 0 {
		if b.lessor == nil {
			return fmt.Errorf("lease operations require a live etcd client")
		}
		lease, err := b.lessor.Grant(ctx, ttlSeconds)
		if err != nil {
			return fmt.Errorf("grant lease: %w", err)
		}
		granted = lease.ID
		opts = append(opts, clientv3.WithLease(granted))
	}
	// ttlSeconds <= 0 clears the TTL: a Put without a lease detaches any.
	if expectModRev <= 0 {
		if _, err := b.cli.Put(ctx, k, value, opts...); err != nil {
			return err
		}
	} else {
		resp, err := b.cli.Txn(ctx).
			If(clientv3.Compare(clientv3.ModRevision(k), "=", expectModRev)).
			Then(clientv3.OpPut(k, value, opts...)).
			Else(clientv3.OpGet(k, clientv3.WithKeysOnly())).
			Commit()
		if err == nil && !resp.Succeeded {
			ce := &ConflictError{Key: k, Expected: expectModRev, Deleted: true}
			if len(resp.Responses) > 0 {
				if rr := resp.Responses[0].GetResponseRange(); rr != nil && len(rr.Kvs) > 0 {
					ce.Deleted, ce.Actual = false, rr.Kvs[0].ModRevision
				}
			}
			err = ce
		}
		if err != nil {
			if granted != 0 {
				// Nothing points at the new lease: drop it rather than leave
				// it ticking until it expires.
				_, _ = b.lessor.Revoke(ctx, granted)
			}
			return err
		}
	}

	// Best-effort cleanup of the superseded lease, but only once we can prove
	// nothing else still hangs off it: leases are shared (copyKey/copyDir
	// re-attach the source's lease, and external writers routinely park many
	// keys on one), and revoking a shared lease deletes every attached key.
	if oldLease != 0 {
		b.revokeIfOrphaned(ctx, oldLease, k)
	}
	return nil
}

// revokeIfOrphaned revokes lease only when key was its last attachment. The
// caller has already re-pointed key at its replacement lease, so an orphaned
// lease reports no attached keys; anything else means a live sibling would be
// deleted along with it. Any uncertainty (no lessor, failed lookup) leaves the
// lease alone — a leaked lease expires on its own, a wrongly revoked one takes
// data with it.
func (b *v3Backend) revokeIfOrphaned(ctx context.Context, lease clientv3.LeaseID, key string) {
	if b.lessor == nil {
		return
	}
	resp, err := b.lessor.TimeToLive(ctx, lease, clientv3.WithAttachedKeys())
	if err != nil || resp == nil {
		return
	}
	if resp.TTL < 0 {
		return // already expired or revoked; nothing left to reap
	}
	for _, attached := range resp.Keys {
		// key itself may still show up on a stale read; any *other* key means
		// the lease is shared.
		if string(attached) != key {
			return
		}
	}
	_, _ = b.lessor.Revoke(ctx, lease)
}

// setKeep updates the key's value while preserving its current lease, so an
// ordinary value edit no longer detaches the key's TTL. leaseID 0 means the
// key has no lease and is written permanently.
func (b *v3Backend) setKeep(key, value string, leaseID, _, expectModRev int64) error {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	k := normPath(key)
	var opts []clientv3.OpOption
	if leaseID != 0 {
		opts = append(opts, clientv3.WithLease(clientv3.LeaseID(leaseID)))
	}
	if expectModRev <= 0 {
		_, err := b.cli.Put(ctx, k, value, opts...)
		return err
	}
	// Compare-and-swap: the Put only lands if nobody has written the key since
	// the revision the edit started from. A key deleted meanwhile has
	// ModRevision 0, so it fails the compare too rather than being resurrected.
	// The Else branch reads the key back so the conflict can say what it is
	// now, without a second round trip.
	resp, err := b.cli.Txn(ctx).
		If(clientv3.Compare(clientv3.ModRevision(k), "=", expectModRev)).
		Then(clientv3.OpPut(k, value, opts...)).
		Else(clientv3.OpGet(k)).
		Commit()
	if err != nil {
		return err
	}
	if resp.Succeeded {
		return nil
	}
	ce := &ConflictError{Key: k, Expected: expectModRev, Deleted: true}
	if len(resp.Responses) > 0 {
		if rr := resp.Responses[0].GetResponseRange(); rr != nil && len(rr.Kvs) > 0 {
			ce.Deleted = false
			ce.Actual = rr.Kvs[0].ModRevision
		}
	}
	return ce
}

func (b *v3Backend) create(path, value string, isDir bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	p := normPath(path)
	put := clientv3.OpPut(p, value)
	if isDir {
		put = clientv3.OpPut(p+"/"+dirMarker, "")
	}
	resp, err := b.cli.Txn(ctx).If(targetFree(p)...).Then(put).Commit()
	if err != nil {
		return err
	}
	if !resp.Succeeded {
		return &ExistsError{Path: p}
	}
	return nil
}

func (b *v3Backend) mkdir(directory string) error {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	dir := normPath(directory)
	_, err := b.cli.Put(ctx, dir+"/"+dirMarker, "")
	return err
}

func (b *v3Backend) del(key string) error {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	_, err := b.cli.Delete(ctx, normPath(key))
	return err
}

func (b *v3Backend) deldir(key string) error {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout*2)
	defer cancel()
	_, err := b.cli.Delete(ctx, withTrail(key), clientv3.WithPrefix())
	return err
}

// treeTimeout stretches the per-op timeout for whole-subtree operations
// (rename/copy of directories).
func (b *v3Backend) treeTimeout() time.Duration {
	timeout := b.timeout * 4
	if timeout < 20*time.Second {
		timeout = 20 * time.Second
	}
	return timeout
}

// copyPrefix writes every key under oldPfx to the same relative path under
// newPfx, re-attaching each key's lease so expiring keys stay expiring, and
// with move also deletes oldPfx. Both prefixes must carry their trailing
// slash.
//
// The writes go out as batched transactions (one round trip per ~128 keys
// rather than one per key — per-key Puts ran a 300-key copy over a 140 ms
// link into the deadline, leaving half a copy behind). A tree that fits in
// one transaction is copied, or moved, atomically. A move deletes the
// source only if no key under it was written since it was read: otherwise
// that write would be lost, being neither in the copy nor left behind.
// etcd's prefix compare only sees keys that still exist, so a key DELETED
// meanwhile is not caught: it is carried to the new path from the read
// (see DESIGN L-13).
func (b *v3Backend) copyPrefix(oldPfx, newPfx string, move bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), b.treeTimeout())
	resp, err := b.cli.Get(ctx, oldPfx, clientv3.WithPrefix())
	cancel()
	if err != nil {
		return err
	}
	ops := make([]clientv3.Op, 0, len(resp.Kvs)+1)
	for _, kv := range resp.Kvs {
		newKey := newPfx + strings.TrimPrefix(string(kv.Key), oldPfx)
		var opts []clientv3.OpOption
		if kv.Lease != 0 {
			opts = append(opts, clientv3.WithLease(clientv3.LeaseID(kv.Lease)))
		}
		ops = append(ops, clientv3.OpPut(newKey, string(kv.Value), opts...))
	}
	if !move {
		_, err := b.commitOps(ops)
		return err
	}
	ops = append(ops, clientv3.OpDelete(oldPfx, clientv3.WithPrefix()))
	unchanged := clientv3.Compare(clientv3.ModRevision(oldPfx).WithPrefix(), "<", resp.Header.GetRevision()+1)
	ok, err := b.commitOps(ops, unchanged)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s changed while it was being moved; the source was left in place (check %s for a partial copy)",
			strings.TrimSuffix(oldPfx, "/"), strings.TrimSuffix(newPfx, "/"))
	}
	return nil
}

func (b *v3Backend) renameDir(oldDir, newDir string) error {
	if err := renameDirGuard(oldDir, newDir); err != nil {
		return err
	}
	return b.copyPrefix(withTrail(oldDir), withTrail(newDir), true)
}

func (b *v3Backend) copyDir(srcDir, dstDir string) error {
	if err := copyDirGuard(srcDir, dstDir); err != nil {
		return err
	}
	return b.copyPrefix(withTrail(srcDir), withTrail(dstDir), false)
}

func (b *v3Backend) copyKey(src, dst string) error {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout*2)
	defer cancel()

	s, d := normPath(src), normPath(dst)
	if s == d {
		return fmt.Errorf("source and target are the same key: %s", s)
	}
	resp, err := b.cli.Get(ctx, s)
	if err != nil {
		return err
	}
	if resp.Count == 0 {
		return fmt.Errorf("key not found: %s", s)
	}
	kv := resp.Kvs[0]
	// Carry the lease along so the copy expires with the original.
	var opts []clientv3.OpOption
	if kv.Lease != 0 {
		opts = append(opts, clientv3.WithLease(clientv3.LeaseID(kv.Lease)))
	}
	// Only onto a free path: the server checks it in the same request, so
	// callers need no read first and a concurrent write there is not lost.
	txn, err := b.cli.Txn(ctx).If(targetFree(d)...).Then(clientv3.OpPut(d, string(kv.Value), opts...)).Commit()
	if err != nil {
		return err
	}
	if !txn.Succeeded {
		return &ExistsError{Path: d}
	}
	return nil
}

// targetFree is the compare that path holds neither a key nor a directory.
func targetFree(path string) []clientv3.Cmp {
	return []clientv3.Cmp{
		clientv3.Compare(clientv3.CreateRevision(path), "=", 0),
		clientv3.Compare(clientv3.CreateRevision(path+"/"), "=", 0).WithPrefix(),
	}
}

func (b *v3Backend) renameKey(oldKey, newKey string) error {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout*2)
	defer cancel()

	old, nk := normPath(oldKey), normPath(newKey)
	if old == nk {
		return fmt.Errorf("source and target are the same key: %s", old)
	}
	resp, err := b.cli.Get(ctx, old)
	if err != nil {
		return err
	}
	if len(resp.Kvs) == 0 {
		return fmt.Errorf("key not found: %s", old)
	}
	kv := resp.Kvs[0]
	// Preserve the key's lease (and thus its remaining TTL) across the rename.
	var opts []clientv3.OpOption
	if kv.Lease != 0 {
		opts = append(opts, clientv3.WithLease(clientv3.LeaseID(kv.Lease)))
	}
	// Write the new key and drop the old one in one transaction, and only if
	// the old key still holds what was read: no half-done rename (a copy
	// without the delete) and no write someone made meanwhile lost to it.
	// The target must be free too, checked in the same request.
	txn, err := b.cli.Txn(ctx).
		If(append([]clientv3.Cmp{clientv3.Compare(clientv3.ModRevision(old), "=", kv.ModRevision)}, targetFree(nk)...)...).
		Then(clientv3.OpPut(nk, string(kv.Value), opts...), clientv3.OpDelete(old)).
		Else(clientv3.OpGet(nk, clientv3.WithCountOnly()), clientv3.OpGet(nk+"/", clientv3.WithPrefix(), clientv3.WithCountOnly())).
		Commit()
	if err != nil {
		return err
	}
	if !txn.Succeeded {
		for _, r := range txn.Responses {
			if rr := r.GetResponseRange(); rr != nil && rr.Count > 0 {
				return &ExistsError{Path: nk}
			}
		}
		return fmt.Errorf("%s changed while it was being renamed; nothing was renamed", old)
	}
	return nil
}

func (b *v3Backend) export(dir string, rev int64) (map[string]string, error) {
	items, _, err := b.exportWithRevision(dir, rev)
	return items, err
}

func (b *v3Backend) exportWithRevision(dir string, rev int64) (map[string]string, int64, error) {
	timeout := b.timeout * 10
	if timeout < 30*time.Second {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	prefix := withTrail(dir)
	resp, err := b.cli.Get(ctx, prefix, atRev(rev, clientv3.WithPrefix())...)
	if err != nil {
		return nil, 0, err
	}

	result := make(map[string]string, len(resp.Kvs))
	for _, kv := range resp.Kvs {
		key := string(kv.Key)
		// skip the synthetic directory marker key (.dir)
		if strings.HasSuffix(key, "/"+dirMarker) {
			continue
		}
		result[key] = string(kv.Value)
	}
	return result, resp.Header.GetRevision(), nil
}

// importItems writes the pairs in batched transactions. Without overwrite
// each batch is guarded: it lands only if none of its keys exists yet, and
// when the guard fails the Else branch reports which ones do, so those are
// skipped and the rest retried — still guarded, so a key someone creates
// in between is skipped rather than clobbered. That is one or two round
// trips per batch instead of a read and a write per key.
func (b *v3Backend) importItems(items []kvPair, overwrite bool) (written, skipped int, err error) {
	var retry []kvPair // the absent rest of a batch whose guard failed
	stalls := 0
	for len(items) > 0 || len(retry) > 0 {
		var batch []kvPair
		if len(retry) > 0 {
			batch, retry = retry, nil
		} else {
			// A guarded batch names every key three times: compare, put, probe.
			keyCopies := 3
			if overwrite {
				keyCopies = 1
			}
			n := batchLen(len(items), b.maxOps(), func(i int) int { return keyCopies*len(items[i].key) + len(items[i].value) + 16*keyCopies })
			batch, items = items[:n], items[n:]
		}
		n := len(batch)
		puts := make([]clientv3.Op, n)
		for i, it := range batch {
			puts[i] = clientv3.OpPut(it.key, it.value)
		}
		ctx, cancel := context.WithTimeout(context.Background(), b.treeTimeout())
		txn := b.cli.Txn(ctx)
		if overwrite {
			txn = txn.Then(puts...)
		} else {
			cmps := make([]clientv3.Cmp, n)
			probes := make([]clientv3.Op, n)
			for i, it := range batch {
				cmps[i] = clientv3.Compare(clientv3.CreateRevision(it.key), "=", 0)
				probes[i] = clientv3.OpGet(it.key, clientv3.WithKeysOnly())
			}
			txn = txn.If(cmps...).Then(puts...).Else(probes...)
		}
		resp, terr := txn.Commit()
		cancel()
		if terr != nil {
			if isBatchTooBig(terr) && n > 1 {
				b.txnOps = n / 2
				items = append(append(make([]kvPair, 0, n+len(items)), batch...), items...)
				continue
			}
			if n > 1 {
				return written, skipped, fmt.Errorf("import %s (batch of %d keys): %w", batch[0].key, n, terr)
			}
			return written, skipped, fmt.Errorf("import %s: %w", batch[0].key, terr)
		}
		if resp.Succeeded {
			written += n
			stalls = 0
			continue
		}
		if len(resp.Responses) != n {
			return written, skipped, fmt.Errorf("import %s: server answered %d of %d existence checks", batch[0].key, len(resp.Responses), n)
		}
		for i, r := range resp.Responses {
			if rr := r.GetResponseRange(); rr != nil && len(rr.Kvs) > 0 {
				skipped++
			} else {
				retry = append(retry, batch[i])
			}
		}
		if len(retry) == n {
			// The guard failed yet every key reads as absent: they are
			// being created and deleted under us. Retry, but not forever.
			if stalls++; stalls > 5 {
				return written, skipped, fmt.Errorf("import %s: keys keep changing during the import", batch[0].key)
			}
		} else {
			stalls = 0
		}
	}
	return written, skipped, nil
}

func (b *v3Backend) search(dir string, match matcher, inValues bool, limit int, rev int64) ([]*Node, bool, error) {
	timeout := b.timeout * 10
	if timeout < 30*time.Second {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	prefix := withTrail(dir)
	opts := atRev(rev, clientv3.WithPrefix())
	if !inValues {
		// Path-only search never looks at values; keep the sweep keys-only.
		opts = append(opts, clientv3.WithKeysOnly())
	}
	resp, err := b.cli.Get(ctx, prefix, opts...)
	if err != nil {
		return nil, false, err
	}

	clusterID := fmt.Sprintf("%d", resp.Header.GetClusterId())
	var out []*Node
	for _, kv := range resp.Kvs {
		key := string(kv.Key)
		if strings.HasSuffix(key, "/"+dirMarker) {
			continue
		}
		if !match.key(key) && !(inValues && match.value(string(kv.Value))) {
			continue
		}
		if len(out) >= limit {
			return out, true, nil
		}
		out = append(out, &Node{
			Name:      normPath(key),
			Value:     string(kv.Value),
			ClusterId: clusterID,
			LeaseID:   kv.Lease,
		})
	}
	return out, false, nil
}

// isCompactedErr reports whether err is etcd's "required revision has been
// compacted" — the normal end of a history walk on clusters with compaction.
func isCompactedErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, rpctypes.ErrCompacted) {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "compacted")
}

// history walks a key's MVCC past: starting from the current KeyValue it
// repeatedly fetches the key at ModRevision-1 — the state one write earlier —
// collecting versions newest-first. The walk ends at the key's creation
// (Version == 1), at limit entries (truncated = true), or where compaction
// has erased older revisions (returned without error: it IS the end of the
// retrievable history). Only the key's current incarnation is covered — a
// delete+recreate starts a fresh history.
//
// Walking costs a round trip per version (100 versions over a 140 ms link
// took 14 s), so when the incarnation is recent enough the versions are
// first fetched in one go by replaying the key's writes through a watch
// (historyByWatch); the walk then only covers what the replay could not —
// the value that was live at a compaction point, or everything when the
// replay is unavailable or too expensive for the server.
func (b *v3Backend) history(key string, limit int) ([]*Revision, bool, error) {
	timeout := b.timeout * 10
	if timeout < 30*time.Second {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	if limit < 1 {
		limit = 1
	}
	k := normPath(key)
	resp, err := b.cli.Get(ctx, k)
	if err != nil {
		return nil, false, err
	}
	if resp.Count == 0 {
		return nil, false, fmt.Errorf("key not found: %s", k)
	}

	kv := resp.Kvs[0]
	revs := []*Revision{{Rev: kv.ModRevision, Version: kv.Version, Value: string(kv.Value)}}

	if kv.Version > 1 && limit > 1 {
		if replayed := b.historyByWatch(ctx, k, kv, resp.Header.GetRevision(), limit); len(replayed) > 0 {
			revs = replayed
			oldest := replayed[len(replayed)-1]
			kv = &mvccpb.KeyValue{ModRevision: oldest.Rev, Version: oldest.Version}
		}
	}

	for kv.Version > 1 && len(revs) < limit {
		prev, err := b.cli.Get(ctx, k, clientv3.WithRev(kv.ModRevision-1))
		if err != nil {
			if isCompactedErr(err) {
				break
			}
			return nil, false, err
		}
		if prev.Count == 0 {
			// Version promised an older write but the server has none —
			// treat like compaction and return what was gathered.
			break
		}
		kv = prev.Kvs[0]
		revs = append(revs, &Revision{Rev: kv.ModRevision, Version: kv.Version, Value: string(kv.Value)})
	}
	return revs, kv.Version > 1 && len(revs) >= limit, nil
}

// historyByWatch replays the writes of key's current incarnation (cur is
// its live KeyValue, storeRev the revision it was read at) with a watch
// starting at its creation, and returns the newest limit of them, newest
// first, ending at cur. If the start has been compacted the replay resumes
// at the compaction point and returns the versions from there on; the
// caller walks on for the rest. nil means "no replay": no watcher, a span
// too long to make the server scan, or a watch that failed — the caller
// falls back to the walk.
func (b *v3Backend) historyByWatch(ctx context.Context, key string, cur *mvccpb.KeyValue, storeRev int64, limit int) []*Revision {
	if b.watcher == nil || storeRev-cur.CreateRevision > historyWatchSpan {
		return nil
	}
	wctx, cancel := context.WithTimeout(ctx, b.timeout*2)
	defer cancel()
	start := cur.CreateRevision
	var got []*Revision // oldest first; trimmed to the newest limit
	for attempt := 0; attempt < 2; attempt++ {
		got = got[:0]
		restart := false
		wch := b.watcher.Watch(wctx, key, clientv3.WithRev(start), clientv3.WithFilterDelete())
	recv:
		for resp := range wch {
			if resp.CompactRevision > cur.ModRevision {
				// Compacted past the live version: nothing of this
				// incarnation is left to replay, and a watch from there
				// would only sit until the timeout (review finding).
				return nil
			}
			if resp.CompactRevision > 0 {
				start = resp.CompactRevision
				restart = true
				break
			}
			if resp.Err() != nil {
				return nil
			}
			for _, ev := range resp.Events {
				kv := ev.Kv
				if ev.Type != clientv3.EventTypePut || kv == nil || kv.CreateRevision != cur.CreateRevision {
					continue
				}
				if kv.ModRevision > cur.ModRevision {
					break recv
				}
				got = append(got, &Revision{Rev: kv.ModRevision, Version: kv.Version, Value: string(kv.Value)})
				if len(got) > limit {
					got = got[1:]
				}
				if kv.ModRevision == cur.ModRevision {
					break recv
				}
			}
		}
		if restart {
			continue
		}
		// The replay must reach the version that was read, or it is not the
		// same history (or the watch was cut short).
		if len(got) == 0 || got[len(got)-1].Rev != cur.ModRevision {
			return nil
		}
		out := make([]*Revision, len(got))
		for i, r := range got {
			out[len(got)-1-i] = r
		}
		return out
	}
	return nil
}

func (b *v3Backend) authStatus() (bool, bool, error) {
	if b.c == nil {
		return false, false, fmt.Errorf("auth status requires a live etcd client")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	resp, err := b.c.Auth.AuthStatus(ctx)
	if err == nil {
		return resp.Enabled, true, nil
	}

	s := err.Error()
	// If the server rejected the call due to auth, auth must be enabled.
	if strings.Contains(strings.ToLower(s), "permission denied") ||
		strings.Contains(strings.ToLower(s), "unauthorized") {
		return true, true, nil
	}
	return false, false, err
}

type v2Backend struct {
	api     clientv2.KeysAPI
	client  clientv2.Client
	timeout time.Duration
}

func newV2Backend(opts Options) (*v2Backend, error) {
	timeout := time.Duration(opts.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Second
	}

	cfg := clientv2.Config{
		Endpoints: []string{"http://" + opts.hostPort()},
	}
	if opts.Username != "" {
		cfg.Username = opts.Username
		cfg.Password = opts.Password
	}

	cli, err := clientv2.New(cfg)
	if err != nil {
		return nil, err
	}
	return &v2Backend{api: clientv2.NewKeysAPI(cli), client: cli, timeout: timeout}, nil
}

func (b *v2Backend) proto() string { return "v2" }

// probe checks reachability with a non-recursive root listing, which v2
// serves cheaply (single level, no subtree walk).
func (b *v2Backend) probe() error {
	_, err := b.ls("/", 0)
	return err
}

// noRevisions rejects a historical read on the v2 store, which keeps no past
// revisions at all. Serving current data under a historical label would be
// worse than refusing: every value on screen would be a lie.
func noRevisions(rev int64) error {
	if rev > 0 {
		return fmt.Errorf("browsing revision %d requires etcd v3 (the v2 store keeps no past revisions)", rev)
	}
	return nil
}

func (b *v2Backend) revision() (int64, error) {
	return 0, fmt.Errorf("revisions require etcd v3 (the v2 store has no store revision)")
}

func (b *v2Backend) ls(directory string, rev int64) ([]*Node, error) {
	if err := noRevisions(rev); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	resp, err := b.api.Get(ctx, directory,
		&clientv2.GetOptions{Sort: true, Recursive: false})
	if err != nil {
		if clientv2.IsKeyNotFound(err) {
			return []*Node{}, nil
		}
		return nil, err
	}

	var nds []*Node
	for _, n := range resp.Node.Nodes {
		nds = append(nds, &Node{
			Name:      n.Key,
			ClusterId: resp.ClusterID,
			IsDir:     n.Dir,
			Value:     n.Value,
			TTL:       n.TTL,
		})
	}
	return nds, nil
}

func (b *v2Backend) get(key string, rev int64) (*Node, error) {
	if err := noRevisions(rev); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	resp, err := b.api.Get(ctx, normPath(key), nil)
	if err != nil {
		return nil, err
	}
	return &Node{
		Name:      resp.Node.Key,
		ClusterId: resp.ClusterID,
		IsDir:     resp.Node.Dir,
		Value:     resp.Node.Value,
		TTL:       resp.Node.TTL,
		CreateRev: int64(resp.Node.CreatedIndex),
		ModRev:    int64(resp.Node.ModifiedIndex),
	}, nil
}

func (b *v2Backend) set(key, value string) error {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	_, err := b.api.Set(ctx, normPath(key), value, nil)
	return err
}

func (b *v2Backend) setTTL(key, value string, ttlSeconds, _, expectModRev int64) error {
	// v2 has native per-key TTL, so a TTL change is the same conditional
	// write as a value edit with the new TTL.
	return b.setKeep(key, value, 0, ttlSeconds, expectModRev)
}

// setKeep updates the value while keeping the key's expiry by re-applying the
// remaining TTL (0 = permanent). v2 has no leases, so leaseID is ignored.
func (b *v2Backend) setKeep(key, value string, _, ttlSeconds, expectModRev int64) error {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	k := normPath(key)
	opts := &clientv2.SetOptions{}
	if ttlSeconds > 0 {
		opts.TTL = time.Duration(ttlSeconds) * time.Second
	}
	if expectModRev > 0 {
		// v2's native compare-and-swap: the server refuses the write unless the
		// key's ModifiedIndex still equals PrevIndex.
		opts.PrevIndex = uint64(expectModRev)
	}
	_, err := b.api.Set(ctx, k, value, opts)
	if err == nil || expectModRev <= 0 {
		return err
	}
	var e clientv2.Error
	if !errors.As(err, &e) {
		return err
	}
	switch e.Code {
	case clientv2.ErrorCodeTestFailed:
		ce := &ConflictError{Key: k, Expected: expectModRev}
		if cur, gerr := b.api.Get(ctx, k, nil); gerr == nil && cur.Node != nil {
			ce.Actual = int64(cur.Node.ModifiedIndex)
		}
		return ce
	case clientv2.ErrorCodeKeyNotFound:
		return &ConflictError{Key: k, Expected: expectModRev, Deleted: true}
	}
	return err
}

func (b *v2Backend) create(path, value string, isDir bool) error {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	p := normPath(path)
	opts := &clientv2.SetOptions{PrevExist: clientv2.PrevNoExist, Dir: isDir}
	if isDir {
		value = ""
	}
	_, err := b.api.Set(ctx, p, value, opts)
	return v2Exists(err, p)
}

func (b *v2Backend) mkdir(directory string) error {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	_, err := b.api.Set(ctx, normPath(directory), "",
		&clientv2.SetOptions{Dir: true, PrevExist: clientv2.PrevIgnore})
	return err
}

func (b *v2Backend) del(key string) error {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	_, err := b.api.Delete(ctx, normPath(key), nil)
	return err
}

func (b *v2Backend) deldir(key string) error {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout*2)
	defer cancel()
	_, err := b.api.Delete(ctx, normPath(key),
		&clientv2.DeleteOptions{Dir: true, Recursive: true})
	return err
}

func (b *v2Backend) treeTimeout() time.Duration {
	timeout := b.timeout * 4
	if timeout < 20*time.Second {
		timeout = 20 * time.Second
	}
	return timeout
}

// copyTree replicates the whole subtree at srcDir under dstDir, TTLs
// included. It always creates dstDir explicitly first — without that an
// empty source directory would produce nothing at all (and, for rename,
// then vanish with the delete).
//
// v2 has no transactions, so a tree is copied one node per request. Each
// request gets its own timeout: a single deadline for the whole tree failed
// any tree of more than ~140 nodes over a 140 ms link half-way through.
func (b *v2Backend) copyTree(srcDir, dstDir string) error {
	ctx, cancel := context.WithTimeout(context.Background(), b.treeTimeout())
	resp, err := b.api.Get(ctx, srcDir, &clientv2.GetOptions{Recursive: true})
	cancel()
	if err != nil {
		return err
	}

	mkOpts := &clientv2.SetOptions{Dir: true, PrevExist: clientv2.PrevIgnore}
	if resp.Node.TTL > 0 {
		mkOpts.TTL = time.Duration(resp.Node.TTL) * time.Second
	}
	if err := b.setOne(dstDir, "", mkOpts); err != nil {
		return err
	}

	return b.v2CopyNodes(resp.Node.Nodes, srcDir, dstDir)
}

// v2Parallel bounds how many v2 requests a bulk operation keeps in flight.
// v2 has no transactions, so a tree copy or an import is one request per
// key; issued one after another they cost a round trip each (200 keys over a
// 140 ms link: 28 s). A handful in flight divides that wall time without
// changing what is sent.
const v2Parallel = 8

// runParallel calls fn(0..n-1) with at most v2Parallel calls at once. After
// the first error no new call starts; that error is returned once the calls
// already running have finished.
func runParallel(n int, fn func(i int) error) error {
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		first error
	)
	sem := make(chan struct{}, v2Parallel)
	for i := 0; i < n; i++ {
		mu.Lock()
		failed := first != nil
		mu.Unlock()
		if failed {
			break
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(i int) {
			defer func() { <-sem; wg.Done() }()
			if err := fn(i); err != nil {
				mu.Lock()
				if first == nil {
					first = err
				}
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	return first
}

// setOne is a single Set under its own per-request timeout.
func (b *v2Backend) setOne(key, value string, opts *clientv2.SetOptions) error {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
	defer cancel()
	_, err := b.api.Set(ctx, key, value, opts)
	return err
}

func (b *v2Backend) renameDir(oldDir, newDir string) error {
	if err := renameDirGuard(oldDir, newDir); err != nil {
		return err
	}
	oldDir, newDir = normPath(oldDir), normPath(newDir)
	if err := b.copyTree(oldDir, newDir); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), b.treeTimeout())
	defer cancel()
	_, err := b.api.Delete(ctx, oldDir, &clientv2.DeleteOptions{Dir: true, Recursive: true})
	return err
}

func (b *v2Backend) copyDir(srcDir, dstDir string) error {
	if err := copyDirGuard(srcDir, dstDir); err != nil {
		return err
	}
	return b.copyTree(normPath(srcDir), normPath(dstDir))
}

func (b *v2Backend) copyKey(src, dst string) error {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout*2)
	defer cancel()

	s, d := normPath(src), normPath(dst)
	if s == d {
		return fmt.Errorf("source and target are the same key: %s", s)
	}
	resp, err := b.api.Get(ctx, s, nil)
	if err != nil {
		return err
	}
	// Carry the remaining TTL along so the copy expires with the original,
	// and only onto a free path (the server's create check, no read first).
	opts := &clientv2.SetOptions{PrevExist: clientv2.PrevNoExist}
	if resp.Node.TTL > 0 {
		opts.TTL = time.Duration(resp.Node.TTL) * time.Second
	}
	_, err = b.api.Set(ctx, d, resp.Node.Value, opts)
	return v2Exists(err, d)
}

// v2Exists maps the server's "already exists" to *ExistsError.
func v2Exists(err error, path string) error {
	var e clientv2.Error
	if errors.As(err, &e) && e.Code == clientv2.ErrorCodeNodeExist {
		return &ExistsError{Path: path}
	}
	return err
}

// v2CopyNodes recursively copies nodes from oldDir prefix to newDir prefix,
// re-applying each node's remaining TTL so a rename does not silently make
// expiring entries permanent.
//
// Directories are created first, parents before children and one at a time
// (an explicit create is what carries a directory's own TTL; a key written
// first would create its directory implicitly, without one). The keys, the
// bulk of any tree, then go out v2Parallel at a time.
func (b *v2Backend) v2CopyNodes(nodes clientv2.Nodes, oldDir, newDir string) error {
	var dirs, keys []*clientv2.Node
	var walk func(clientv2.Nodes)
	walk = func(ns clientv2.Nodes) {
		for _, n := range ns {
			if n.Dir {
				dirs = append(dirs, n)
				walk(n.Nodes)
			} else {
				keys = append(keys, n)
			}
		}
	}
	walk(nodes)
	for _, n := range dirs {
		opts := &clientv2.SetOptions{Dir: true, PrevExist: clientv2.PrevIgnore}
		if n.TTL > 0 {
			opts.TTL = time.Duration(n.TTL) * time.Second
		}
		if err := b.setOne(newDir+strings.TrimPrefix(n.Key, oldDir), "", opts); err != nil {
			return err
		}
	}
	return runParallel(len(keys), func(i int) error {
		n := keys[i]
		var opts *clientv2.SetOptions
		if n.TTL > 0 {
			opts = &clientv2.SetOptions{TTL: time.Duration(n.TTL) * time.Second}
		}
		return b.setOne(newDir+strings.TrimPrefix(n.Key, oldDir), n.Value, opts)
	})
}

func (b *v2Backend) renameKey(oldKey, newKey string) error {
	ctx, cancel := context.WithTimeout(context.Background(), b.timeout*2)
	defer cancel()
	if normPath(oldKey) == normPath(newKey) {
		// Set-then-Delete of the same key would delete it.
		return fmt.Errorf("source and target are the same key: %s", normPath(oldKey))
	}
	resp, err := b.api.Get(ctx, normPath(oldKey), nil)
	if err != nil {
		return err
	}
	// Preserve the key's remaining TTL across the rename; create only.
	opts := &clientv2.SetOptions{PrevExist: clientv2.PrevNoExist}
	if resp.Node.TTL > 0 {
		opts.TTL = time.Duration(resp.Node.TTL) * time.Second
	}
	if _, err := b.api.Set(ctx, normPath(newKey), resp.Node.Value, opts); err != nil {
		return v2Exists(err, normPath(newKey))
	}
	_, err = b.api.Delete(ctx, normPath(oldKey), &clientv2.DeleteOptions{PrevIndex: resp.Node.ModifiedIndex})
	if err != nil {
		return fmt.Errorf("copied to %s, but could not remove %s: %w", newKey, oldKey, err)
	}
	return nil
}

func (b *v2Backend) export(dir string, rev int64) (map[string]string, error) {
	if err := noRevisions(rev); err != nil {
		return nil, err
	}
	timeout := b.timeout * 10
	if timeout < 30*time.Second {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	resp, err := b.api.Get(ctx, normPath(dir), &clientv2.GetOptions{Recursive: true})
	if err != nil {
		if clientv2.IsKeyNotFound(err) {
			return map[string]string{}, nil
		}
		return nil, err
	}
	result := make(map[string]string)
	v2collectKeys(resp.Node.Nodes, result)
	return result, nil
}

// importItems writes one key per request (v2 has no transactions). Without
// overwrite the existence check rides on the write itself — a create that
// the server refuses because the node exists — instead of a read first.
// importItems writes one create (or set) per key, v2Parallel at a time.
func (b *v2Backend) importItems(items []kvPair, overwrite bool) (written, skipped int, err error) {
	var mu sync.Mutex
	err = runParallel(len(items), func(i int) error {
		it := items[i]
		ctx, cancel := context.WithTimeout(context.Background(), b.timeout)
		defer cancel()
		var opts *clientv2.SetOptions
		if !overwrite {
			opts = &clientv2.SetOptions{PrevExist: clientv2.PrevNoExist}
		}
		_, serr := b.api.Set(ctx, it.key, it.value, opts)
		mu.Lock()
		defer mu.Unlock()
		if serr != nil {
			var e clientv2.Error
			if !overwrite && errors.As(serr, &e) && e.Code == clientv2.ErrorCodeNodeExist {
				skipped++
				return nil
			}
			return fmt.Errorf("import %s: %w", it.key, serr)
		}
		written++
		return nil
	})
	return written, skipped, err
}

func v2collectKeys(nodes clientv2.Nodes, result map[string]string) {
	for _, n := range nodes {
		if n.Dir {
			v2collectKeys(n.Nodes, result)
		} else {
			result[n.Key] = n.Value
		}
	}
}

func (b *v2Backend) search(dir string, match matcher, inValues bool, limit int, rev int64) ([]*Node, bool, error) {
	if err := noRevisions(rev); err != nil {
		return nil, false, err
	}
	timeout := b.timeout * 10
	if timeout < 30*time.Second {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	resp, err := b.api.Get(ctx, normPath(dir), &clientv2.GetOptions{Recursive: true, Sort: true})
	if err != nil {
		if clientv2.IsKeyNotFound(err) {
			return nil, false, nil
		}
		return nil, false, err
	}

	var out []*Node
	truncated := false
	var walk func(nodes clientv2.Nodes) bool // false = stop, limit reached
	walk = func(nodes clientv2.Nodes) bool {
		for _, n := range nodes {
			if n.Dir {
				if !walk(n.Nodes) {
					return false
				}
				continue
			}
			if !match.key(n.Key) && !(inValues && match.value(n.Value)) {
				continue
			}
			if len(out) >= limit {
				truncated = true
				return false
			}
			out = append(out, &Node{
				Name:      n.Key,
				Value:     n.Value,
				TTL:       n.TTL,
				ClusterId: resp.ClusterID,
			})
		}
		return true
	}
	walk(resp.Node.Nodes)
	return out, truncated, nil
}

// dirSummary on v2 is one non-recursive listing: v2 has real directories, so
// counting a level never touches what lies below it.
func (b *v2Backend) dirSummary(dir string, rev int64, _ int) (DirSummary, error) {
	nodes, err := b.ls(withTrail(dir), rev)
	if err != nil {
		return DirSummary{}, err
	}
	s := DirSummary{Total: -1, Complete: true}
	for _, n := range nodes {
		if n.IsDir {
			s.Subdirs++
		} else {
			s.Keys++
		}
	}
	return s, nil
}

// history is v3-only: the v2 store keeps a per-key modifiedIndex but no
// previous values, so there is nothing to walk.
func (b *v2Backend) history(string, int) ([]*Revision, bool, error) {
	return nil, false, fmt.Errorf("revision history requires etcd v3 (the v2 store does not retain previous key values)")
}

func (b *v2Backend) authStatus() (enabled bool, known bool, err error) {
	cfg := clientv2.Config{
		Endpoints: b.client.Endpoints(),
	}

	cli, err := clientv2.New(cfg)
	if err != nil {
		return false, false, err
	}
	api := clientv2.NewKeysAPI(cli)

	timeout := b.timeout
	if timeout > 3*time.Second {
		timeout = 3 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	_, err = api.Get(ctx, "/", nil)
	if err == nil {
		return false, true, nil
	}

	msg := strings.ToLower(err.Error())

	switch {
	case strings.Contains(msg, "unauthorized"),
		strings.Contains(msg, "authentication"),
		strings.Contains(msg, "permission denied"),
		strings.Contains(msg, "401"):
		return true, true, nil

	case clientv2.IsKeyNotFound(err):
		return false, true, nil
	}

	return false, false, err
}
