package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadMissingReturnsNilNil(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "does-not-exist.json"))
	if err != nil {
		t.Fatalf("missing file should not error, got %v", err)
	}
	if cfg != nil {
		t.Fatalf("missing file should return nil config, got %+v", cfg)
	}
}

func TestLoadValid(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(`{"host":"h","port":"2379","protocol":"v3","timeout_seconds":7}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(p)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg == nil || cfg.Host != "h" || cfg.Port != "2379" || cfg.Protocol != "v3" || cfg.TimeoutSeconds != 7 {
		t.Fatalf("unexpected config: %+v", cfg)
	}
}

func TestLoadInvalidJSON(t *testing.T) {
	p := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil {
		t.Fatal("expected error for malformed JSON")
	}
}

func TestLoadDirectoryIsError(t *testing.T) {
	if _, err := Load(t.TempDir()); err == nil {
		t.Fatal("expected error when path is a directory")
	}
}

// The safety settings must survive a round trip through JSON, since a
// mistyped key silently leaving read_only false is the failure that matters.
func TestLoadSafetySettings(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	body := `{"host":"h","read_only":true,"protected_prefixes":["/registry","/vault"]}`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.ReadOnly {
		t.Error("read_only not parsed")
	}
	if len(cfg.ProtectedPrefixes) != 2 || cfg.ProtectedPrefixes[0] != "/registry" {
		t.Errorf("protected_prefixes = %v", cfg.ProtectedPrefixes)
	}
}

// A config that says nothing about safety leaves the session unrestricted.
func TestLoadSafetyDefaults(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(`{"host":"h"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ReadOnly || len(cfg.ProtectedPrefixes) != 0 {
		t.Errorf("unexpected safety defaults: %+v", cfg)
	}
}

func TestDiscover(t *testing.T) {
	dir := t.TempDir()
	write := func(parts ...string) string {
		p := filepath.Join(append([]string{dir}, parts...)...)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	named := write("named.json")
	xdg := write("xdg", "etcd-walker", "config.json")
	home := write("home", ".config", "etcd-walker", "config.json")
	empty := filepath.Join(dir, "empty")

	for _, tc := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"variable first", map[string]string{EnvPath: named, "XDG_CONFIG_HOME": filepath.Join(dir, "xdg")}, named},
		{"then XDG", map[string]string{"XDG_CONFIG_HOME": filepath.Join(dir, "xdg"), "HOME": filepath.Join(dir, "home")}, xdg},
		{"~/.config without XDG", map[string]string{"HOME": filepath.Join(dir, "home")}, home},
		{"relative XDG is ignored", map[string]string{"XDG_CONFIG_HOME": "xdg", "HOME": filepath.Join(dir, "home")}, home},
		{"system-wide last", map[string]string{"XDG_CONFIG_HOME": empty, "HOME": empty}, DefaultPath},
	} {
		got, err := Discover(func(k string) string { return tc.env[k] })
		if err != nil || got != tc.want {
			t.Errorf("%s: %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
	// Named but missing: falling through could skip the file that sets read_only.
	if _, err := Discover(func(k string) string { return map[string]string{EnvPath: empty}[k] }); err == nil {
		t.Error("a missing $ETCD_WALKER_CONFIG must be an error")
	}
}
