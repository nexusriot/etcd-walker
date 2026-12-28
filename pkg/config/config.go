package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

const (
	// DefaultPath is the system-wide config, tried last (see Discover).
	DefaultPath = "/etc/etcd-walker/config.json"
	// EnvPath names the variable that points at a config file.
	EnvPath = "ETCD_WALKER_CONFIG"
)

// Config describes what can be set in JSON config.
type Config struct {
	Host     string `json:"host"`
	Port     string `json:"port"`
	Protocol string `json:"protocol"` // "v2", "v3", "auto"
	Debug    bool   `json:"debug"`
	Username string `json:"username"`
	Password string `json:"password"`
	// PasswordFile holds the password instead of the config itself. Setting
	// both is an error: which one wins would be a guess.
	PasswordFile string `json:"password_file"`

	// TLS options (v3 only)
	TLSEnabled    bool   `json:"tls_enabled"`
	TLSCAFile     string `json:"tls_ca_file"`
	TLSCertFile   string `json:"tls_cert_file"`
	TLSKeyFile    string `json:"tls_key_file"`
	TLSSkipVerify bool   `json:"tls_skip_verify"`

	// TimeoutSeconds for etcd operations (0 = default 5s)
	TimeoutSeconds int `json:"timeout_seconds"`

	// ReadOnly refuses every mutating action for the whole session.
	ReadOnly bool `json:"read_only"`

	// ProtectedPrefixes are paths whose subtrees require a typed confirmation
	// before any write — e.g. ["/registry"] on a Kubernetes cluster. A bare
	// "/" protects the entire keyspace.
	ProtectedPrefixes []string `json:"protected_prefixes"`

	// DryRun records what each mutation would do without performing it.
	DryRun bool `json:"dry_run"`

	// SnapshotBeforeDelete saves a directory's subtree to a local file before
	// deleting it. It is a pointer because the default is *on*: an absent key
	// must mean "keep the protection", not "false".
	SnapshotBeforeDelete *bool `json:"snapshot_before_delete"`

	// DualPane starts the browser with two panes side by side.
	DualPane bool `json:"dual_pane"`

	// Live starts with live refresh on: panes re-list as the cluster changes.
	Live bool `json:"live"`

	// TTLWarningSeconds highlights keys expiring within this many seconds. A
	// pointer because the default is not zero: 0 turns the warnings off.
	TTLWarningSeconds *int `json:"ttl_warning_seconds"`

	// MaxRequestBytes is the server's --max-request-bytes (0 = etcd's default).
	MaxRequestBytes int `json:"max_request_bytes"`
}

// Discover returns the config file to use when -config was not given:
// $ETCD_WALKER_CONFIG, then the user's own file, then the system-wide one. The
// first that exists is used alone; files are never merged.
//
// A file named by the variable must exist. It was asked for by name, and it may
// be the one that sets read_only, so falling through to another file (or to
// the defaults) would be the unsafe guess.
func Discover(getenv func(string) string) (string, error) {
	if p := getenv(EnvPath); p != "" {
		if _, err := os.Stat(p); err != nil {
			return "", fmt.Errorf("%s: %w", EnvPath, err)
		}
		return p, nil
	}
	if p := userPath(getenv); p != "" {
		// Anything but "not there" (permission denied, say) selects the file,
		// so Load reports it instead of it being skipped unnoticed.
		if _, err := os.Stat(p); err == nil || !os.IsNotExist(err) {
			return p, nil
		}
	}
	return DefaultPath, nil
}

// userPath is $XDG_CONFIG_HOME/etcd-walker/config.json, with ~/.config standing
// in when the variable is unset or relative (the XDG spec says to ignore that).
func userPath(getenv func(string) string) string {
	dir := getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(dir) {
		home := getenv("HOME")
		if home == "" {
			h, err := os.UserHomeDir()
			if err != nil {
				return ""
			}
			home = h
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "etcd-walker", "config.json")
}

// Load tries to read and unmarshal config from the given path.
// If the file does not exist, it returns (nil, nil).
func Load(path string) (*Config, error) {
	if path == "" {
		path = DefaultPath
	}

	finfo, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("stat %s: %w", path, err)
	}
	if finfo.IsDir() {
		return nil, fmt.Errorf("config path %s is a directory, expected file", path)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}

	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("unmarshal %s: %w", filepath.Base(path), err)
	}
	return &cfg, nil
}
