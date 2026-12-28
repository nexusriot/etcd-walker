package main

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	log "github.com/sirupsen/logrus"

	"github.com/nexusriot/etcd-walker/pkg/config"
	"github.com/nexusriot/etcd-walker/pkg/controller"
	"github.com/nexusriot/etcd-walker/pkg/model"
	"github.com/nexusriot/etcd-walker/pkg/version"
)

type stringFlag struct {
	value string
	set   bool
}

func (f *stringFlag) String() string { return f.value }
func (f *stringFlag) Set(s string) error {
	f.value = s
	f.set = true
	return nil
}

type boolFlag struct {
	value bool
	set   bool
}

func (f *boolFlag) String() string { return strconv.FormatBool(f.value) }

// IsBoolFlag makes the flag package accept the bare `-read-only` form, the way
// every other Go tool spells a boolean. Without it, flag.Var treats the value
// as requiring an argument and `-read-only` fails with "flag needs an
// argument" — which is exactly how the docs spell it. `-read-only=false`
// keeps working, which is what makes "explicitly turn a config setting off"
// possible.
func (f *boolFlag) IsBoolFlag() bool { return true }

func (f *boolFlag) Set(s string) error {
	v, err := strconv.ParseBool(s)
	if err != nil {
		return err
	}
	f.value = v
	f.set = true
	return nil
}

// countFlag is a non-negative integer flag. A bad value is a usage error.
type countFlag struct {
	value int
	set   bool
}

func (f *countFlag) String() string { return strconv.Itoa(f.value) }
func (f *countFlag) Set(s string) error {
	v, err := strconv.Atoi(s)
	if err != nil || v < 0 {
		return fmt.Errorf("want a non-negative whole number")
	}
	f.value, f.set = v, true
	return nil
}

// splitPrefixes parses the comma-separated -protect value, dropping empties so
// a trailing comma or a bare "" does not become a prefix that matches nothing
// (or, worse, everything).
func splitPrefixes(raw string) []string {
	var out []string
	for _, p := range strings.Split(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// cliFlags bundles every command-line flag so the precedence rules can be
// resolved (and tested) as one pure step.
type cliFlags struct {
	host, port, protocol      *stringFlag
	username, password        *stringFlag
	passwordFile              *stringFlag
	tlsCA, tlsCert, tlsKey    *stringFlag
	timeout, protect          *stringFlag
	debug, tls, tlsSkipVerify *boolFlag
	readOnly, dryRun          *boolFlag
	noSnapshot, dual          *boolFlag
	live                      *boolFlag
	ttlWarn, maxRequestBytes  *countFlag
	// configPath is empty unless -config was given: see config.Discover.
	configPath *string
	// showVersion prints the version and exits before any config is read or
	// any connection attempted, so it works on a box with no etcd at all.
	showVersion *bool
}

// session is what resolve produces beyond the connection options and the
// policy: the settings that shape this run of the UI itself.
type session struct {
	debug bool
	dual  bool
	live  bool
	// ttlWarn is how close to expiry a key is highlighted; 0 is off.
	ttlWarn time.Duration
}

// defaultTTLWarning is the expiry-warning window when nothing sets one.
const defaultTTLWarning = 30 * time.Second

// registerFlags declares every flag on fs and returns the bundle wired to it.
//
// Registration and bundling live in ONE function on purpose: when they were
// two lists — flag.Var calls in main() plus a struct literal handing them to
// resolve() — dropping a field from the literal still compiled, still passed
// the whole test suite, and nil-panicked on startup. Now there is nowhere to
// forget, and tests construct the same bundle main() runs.
func registerFlags(fs *flag.FlagSet) cliFlags {
	f := cliFlags{
		host: &stringFlag{}, port: &stringFlag{}, protocol: &stringFlag{},
		username: &stringFlag{}, password: &stringFlag{}, passwordFile: &stringFlag{},
		tlsCA: &stringFlag{}, tlsCert: &stringFlag{}, tlsKey: &stringFlag{},
		timeout: &stringFlag{}, protect: &stringFlag{},
		debug: &boolFlag{}, tls: &boolFlag{}, tlsSkipVerify: &boolFlag{},
		readOnly: &boolFlag{}, dryRun: &boolFlag{},
		noSnapshot: &boolFlag{}, dual: &boolFlag{}, live: &boolFlag{},
		ttlWarn: &countFlag{}, maxRequestBytes: &countFlag{},
	}
	fs.Var(f.host, "host", "etcd host (e.g. 127.0.0.1)")
	fs.Var(f.port, "port", "etcd port (e.g. 2379)")
	fs.Var(f.protocol, "protocol", "etcd protocol: v2, v3, auto (default: auto)")
	fs.Var(f.debug, "debug", "enable debug logging")
	fs.Var(f.username, "username", "etcd auth username")
	fs.Var(f.password, "password", "etcd auth password (visible in ps: prefer -password-file, ETCD_WALKER_PASSWORD or the prompt)")
	fs.Var(f.passwordFile, "password-file", "read the etcd auth password from this file")
	fs.Var(f.tls, "tls", "enable TLS/HTTPS for etcd v3")
	fs.Var(f.tlsCA, "tls-ca", "path to CA certificate file for TLS")
	fs.Var(f.tlsCert, "tls-cert", "path to client certificate file for mutual TLS")
	fs.Var(f.tlsKey, "tls-key", "path to client key file for mutual TLS")
	fs.Var(f.tlsSkipVerify, "tls-skip-verify", "skip TLS server certificate verification (insecure)")
	fs.Var(f.timeout, "timeout", "etcd operation timeout in seconds (default: 5)")
	fs.Var(f.readOnly, "read-only", "refuse every mutating action for this session")
	fs.Var(f.dryRun, "dry-run", "record what each change would do without performing it")
	fs.Var(f.protect, "protect", "comma-separated prefixes needing a typed confirmation before any write (e.g. /registry)")
	fs.Var(f.noSnapshot, "no-snapshot", "do not save an undo snapshot before deleting a directory")
	fs.Var(f.live, "live", "start with live refresh on: panes re-list as the cluster changes (Ctrl+L toggles)")
	fs.Var(f.dual, "dual", "start with two panes side by side (Tab switches, Ctrl+B toggles)")
	fs.Var(f.ttlWarn, "ttl-warning", "highlight keys expiring within this many seconds (default: 30, 0 = off)")
	fs.Var(f.maxRequestBytes, "max-request-bytes", "the server's --max-request-bytes; larger values are refused before sending (default: 1572864)")
	f.showVersion = fs.Bool("version", false, "print the version and exit")
	f.configPath = fs.String("config", "", "config file, optional (default: $"+config.EnvPath+", then ~/.config/etcd-walker/config.json, then "+config.DefaultPath+")")
	return f
}

// resolve applies the precedence — hard-coded defaults, then the config file
// (already overlaid with the environment by applyEnv), then any flag explicitly given on the command line — and splits
// the result into the connection options and the session policy.
//
// It is separated from main() because this is the one part of startup with
// real logic: ~20 fields each needing "config unless the flag was set", where
// a single copy-paste puts a value in the wrong field and nothing complains.
func resolve(cfg *config.Config, f cliFlags) (model.Options, controller.Policy, session) {
	opts := model.Options{
		Host:     "127.0.0.1",
		Port:     "2379",
		Protocol: "auto",
	}
	// Undo snapshots default ON: the protection is only worth having if it is
	// what you get without asking.
	policy := controller.Policy{SnapshotBeforeDelete: true}
	sess := session{ttlWarn: defaultTTLWarning}

	if cfg != nil {
		if cfg.Host != "" {
			opts.Host = cfg.Host
		}
		if cfg.Port != "" {
			opts.Port = cfg.Port
		}
		if cfg.Protocol != "" {
			opts.Protocol = cfg.Protocol
		}
		if cfg.Username != "" {
			opts.Username = cfg.Username
		}
		if cfg.Password != "" {
			opts.Password = cfg.Password
		}
		sess.debug = cfg.Debug
		sess.dual = cfg.DualPane
		sess.live = cfg.Live
		if cfg.TTLWarningSeconds != nil {
			sess.ttlWarn = time.Duration(max(*cfg.TTLWarningSeconds, 0)) * time.Second
		}
		opts.MaxRequestBytes = max(cfg.MaxRequestBytes, 0)
		opts.TLSEnabled = cfg.TLSEnabled
		opts.TLSCAFile = cfg.TLSCAFile
		opts.TLSCertFile = cfg.TLSCertFile
		opts.TLSKeyFile = cfg.TLSKeyFile
		opts.TLSSkipVerify = cfg.TLSSkipVerify
		opts.TimeoutSeconds = cfg.TimeoutSeconds
		policy.ReadOnly = cfg.ReadOnly
		policy.DryRun = cfg.DryRun
		policy.ProtectedPrefixes = cfg.ProtectedPrefixes
		if cfg.SnapshotBeforeDelete != nil {
			policy.SnapshotBeforeDelete = *cfg.SnapshotBeforeDelete
		}
	}

	// CLI flags take precedence over config file values.
	if f.host.set && f.host.value != "" {
		opts.Host = f.host.value
	}
	if f.port.set && f.port.value != "" {
		opts.Port = f.port.value
	}
	if f.protocol.set && f.protocol.value != "" {
		opts.Protocol = f.protocol.value
	}
	if f.username.set {
		opts.Username = f.username.value
	}
	if f.password.set {
		opts.Password = f.password.value
	}
	if f.debug.set {
		sess.debug = f.debug.value
	}
	if f.dual.set {
		sess.dual = f.dual.value
	}
	if f.live.set {
		sess.live = f.live.value
	}
	if f.ttlWarn.set {
		sess.ttlWarn = time.Duration(f.ttlWarn.value) * time.Second
	}
	if f.maxRequestBytes.set {
		opts.MaxRequestBytes = f.maxRequestBytes.value
	}
	// The flag is spelled as the negation, so -no-snapshot turns the default
	// off and -no-snapshot=false turns it back on over a config that disabled it.
	if f.noSnapshot.set {
		policy.SnapshotBeforeDelete = !f.noSnapshot.value
	}
	if f.tls.set {
		opts.TLSEnabled = f.tls.value
	}
	if f.tlsCA.set {
		opts.TLSCAFile = f.tlsCA.value
	}
	if f.tlsCert.set {
		opts.TLSCertFile = f.tlsCert.value
	}
	if f.tlsKey.set {
		opts.TLSKeyFile = f.tlsKey.value
	}
	if f.tlsSkipVerify.set {
		opts.TLSSkipVerify = f.tlsSkipVerify.value
	}
	if f.timeout.set && f.timeout.value != "" {
		if v, err := strconv.Atoi(f.timeout.value); err == nil && v > 0 {
			opts.TimeoutSeconds = v
		}
	}
	if f.readOnly.set {
		policy.ReadOnly = f.readOnly.value
	}
	if f.dryRun.set {
		policy.DryRun = f.dryRun.value
	}
	// -protect replaces the configured list rather than adding to it, so a
	// session can always be reasoned about from its own command line.
	if f.protect.set {
		policy.ProtectedPrefixes = splitPrefixes(f.protect.value)
	}
	return opts, policy, sess
}

// fail reports a startup problem and exits with the usage status.
func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "etcd-walker: "+format+"\n", args...)
	os.Exit(2)
}

func main() {
	f := registerFlags(flag.CommandLine)
	flag.Parse()

	if *f.showVersion {
		fmt.Println(version.String())
		return
	}

	path := *f.configPath
	if path == "" {
		p, err := config.Discover(os.Getenv)
		if err != nil {
			fail("cannot use config: %v", err)
		}
		path = p
	}
	cfg, err := config.Load(path)
	if err != nil {
		// Fail closed. A config that exists but cannot be read or parsed may be
		// the one that sets read_only or protected_prefixes; carrying on with
		// the defaults ran the session read-write and unprotected, behind a
		// warning the TUI immediately painted over. A missing file is not an
		// error (Load returns nil, nil), so the no-config case is unaffected.
		fail("cannot use config: %v\nFix or remove the file, or point -config at another one.", err)
	}
	cfg, notes, err := applyEnv(cfg, os.Getenv, f.host.set && f.host.value != "")
	if err != nil {
		fail("%v", err)
	}
	for _, n := range notes {
		fmt.Fprintf(os.Stderr, "etcd-walker: %s\n", n)
	}
	opts, policy, sess := resolve(cfg, f)
	if opts.Password, err = resolvePassword(opts, cfg, f, promptPassword); err != nil {
		fail("%v", err)
	}

	log.SetOutput(os.Stderr)

	if sess.debug {
		log.SetLevel(log.DebugLevel)
	}

	log.WithFields(log.Fields{
		"host":        opts.Host,
		"port":        opts.Port,
		"protocol":    opts.Protocol,
		"debug":       sess.debug,
		"tls":         opts.TLSEnabled,
		"timeout_sec": opts.TimeoutSeconds,
		"read_only":   policy.ReadOnly,
		"dry_run":     policy.DryRun,
		"snapshots":   policy.SnapshotBeforeDelete,
		"dual_pane":   sess.dual,
		"live":        sess.live,
		"protected":   len(policy.ProtectedPrefixes),
		"config":      path,
	}).Debug("Starting etcd-walker")

	ctrl := controller.NewController(opts, policy)
	ctrl.SetTTLWarning(sess.ttlWarn)
	ctrl.SetDualPane(sess.dual)
	ctrl.SetLive(sess.live)
	if err := ctrl.Run(); err != nil {
		log.WithError(err).Error("etcd-walker exited with error")
		os.Exit(1)
	}
}
