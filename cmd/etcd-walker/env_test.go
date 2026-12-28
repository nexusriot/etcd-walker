package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nexusriot/etcd-walker/pkg/config"
	"github.com/nexusriot/etcd-walker/pkg/model"
)

func env(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }

func TestApplyEnv(t *testing.T) {
	base := config.Config{Host: "cfg", Port: "1", Username: "root", Password: "rootpw"}
	cases := []struct {
		name      string
		cfg       *config.Config
		env       map[string]string
		hostGiven bool
		want      func(c *config.Config) bool
	}{
		{"nothing set keeps the config", &base, nil, false, func(c *config.Config) bool {
			return c.Host == "cfg" && c.Port == "1" && c.Password == "rootpw"
		}},
		{"no config at all", nil, map[string]string{"ETCDCTL_ENDPOINTS": "h:9"}, false, func(c *config.Config) bool {
			return c.Host == "h" && c.Port == "9" && !c.TLSEnabled
		}},
		{"https endpoint turns TLS on", &base, map[string]string{"ETCDCTL_ENDPOINTS": "https://h:9/"}, false, func(c *config.Config) bool {
			return c.Host == "h" && c.Port == "9" && c.TLSEnabled
		}},
		{"http endpoint turns it off", &config.Config{TLSEnabled: true}, map[string]string{"ETCDCTL_ENDPOINTS": "http://h:9"}, false, func(c *config.Config) bool {
			return !c.TLSEnabled
		}},
		{"bare endpoint leaves the config's TLS on", &config.Config{TLSEnabled: true}, map[string]string{"ETCDCTL_ENDPOINTS": "h:9"}, false, func(c *config.Config) bool {
			return c.TLSEnabled
		}},
		{"ipv6", nil, map[string]string{"ETCDCTL_ENDPOINTS": "[::1]:9"}, false, func(c *config.Config) bool {
			return c.Host == "::1" && c.Port == "9"
		}},
		{"-host drops the whole endpoint", &base, map[string]string{"ETCDCTL_ENDPOINTS": "https://h:9"}, true, func(c *config.Config) bool {
			return c.Host == "cfg" && c.Port == "1" && !c.TLSEnabled
		}},
		{"own names win", nil, map[string]string{"ETCDCTL_ENDPOINTS": "https://h:9", "ETCD_WALKER_HOST": "own", "ETCD_WALKER_PORT": "7",
			"ETCDCTL_CACERT": "a", "ETCD_WALKER_TLS_CA": "b"}, false, func(c *config.Config) bool {
			return c.Host == "own" && c.Port == "7" && c.TLSCAFile == "b"
		}},
		{"certificates imply TLS", nil, map[string]string{"ETCDCTL_CACERT": "ca", "ETCDCTL_CERT": "crt", "ETCDCTL_KEY": "key"}, false, func(c *config.Config) bool {
			return c.TLSEnabled && c.TLSCAFile == "ca" && c.TLSCertFile == "crt" && c.TLSKeyFile == "key"
		}},
		{"explicit TLS off beats them", nil, map[string]string{"ETCDCTL_CACERT": "ca", "ETCD_WALKER_TLS": "false"}, false, func(c *config.Config) bool {
			return !c.TLSEnabled
		}},
		{"user:password, colons kept", &base, map[string]string{"ETCDCTL_USER": "bob:p:w"}, false, func(c *config.Config) bool {
			return c.Username == "bob" && c.Password == "p:w"
		}},
		{"separate password", nil, map[string]string{"ETCDCTL_USER": "a:b", "ETCDCTL_PASSWORD": "pw"}, false, func(c *config.Config) bool {
			return c.Username == "a:b" && c.Password == "pw"
		}},
		{"another user does not get the config's password", &base, map[string]string{"ETCDCTL_USER": "bob"}, false, func(c *config.Config) bool {
			return c.Username == "bob" && c.Password == ""
		}},
		{"own username ignores etcdctl's password", nil, map[string]string{"ETCDCTL_USER": "a:b", "ETCD_WALKER_USERNAME": "bob"}, false, func(c *config.Config) bool {
			return c.Username == "bob" && c.Password == ""
		}},
		{"password file replaces the config's password", &base, map[string]string{"ETCD_WALKER_PASSWORD_FILE": "/f"}, false, func(c *config.Config) bool {
			return c.Password == "" && c.PasswordFile == "/f"
		}},
		{"timeout and skip-verify", nil, map[string]string{"ETCD_WALKER_TIMEOUT": "9", "ETCDCTL_INSECURE_SKIP_TLS_VERIFY": "true"}, false, func(c *config.Config) bool {
			return c.TimeoutSeconds == 9 && c.TLSSkipVerify
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _, err := applyEnv(tc.cfg, env(tc.env), tc.hostGiven)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.want(got) {
				t.Errorf("got %+v", got)
			}
		})
	}
	if base.Host != "cfg" || base.Password != "rootpw" {
		t.Error("applyEnv modified the config it was given")
	}
}

func TestApplyEnvErrors(t *testing.T) {
	for _, e := range []map[string]string{
		{"ETCDCTL_ENDPOINTS": "nohost"},
		{"ETCDCTL_ENDPOINTS": "unix://h:1"},
		{"ETCD_WALKER_TLS": "maybe"},
		{"ETCD_WALKER_TIMEOUT": "-1"},
		{"ETCD_WALKER_PASSWORD": "a", "ETCD_WALKER_PASSWORD_FILE": "b"},
	} {
		if _, _, err := applyEnv(nil, env(e), false); err == nil {
			t.Errorf("%v was accepted", e)
		}
	}
	if _, _, err := applyEnv(&config.Config{Password: "a", PasswordFile: "b"}, env(nil), false); err == nil {
		t.Error("config with password and password_file was accepted")
	}
}

func TestApplyEnvNotesExtraEndpoints(t *testing.T) {
	_, notes, err := applyEnv(nil, env(map[string]string{"ETCDCTL_ENDPOINTS": "a:1,b:2"}), false)
	if err != nil || len(notes) != 1 || !strings.Contains(notes[0], "a:1") {
		t.Errorf("notes = %v, err = %v", notes, err)
	}
}

func TestResolvePassword(t *testing.T) {
	file := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(file, []byte(" s3cret \r\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		args []string
		cfg  *config.Config
		want string
	}{
		{"prompted", []string{"-username", "u"}, nil, "typed"},
		{"no user, no prompt", nil, nil, ""},
		{"explicitly empty, no prompt", []string{"-username", "u", "-password", ""}, nil, ""},
		{"flag", []string{"-username", "u", "-password", "p"}, &config.Config{PasswordFile: "/nope"}, "p"},
		{"file flag beats config password", []string{"-username", "u", "-password-file", file}, &config.Config{Password: "c"}, " s3cret "},
		{"config file", []string{"-username", "u"}, &config.Config{PasswordFile: file}, " s3cret "},
		{"config password", []string{"-username", "u"}, &config.Config{Password: "c"}, "c"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := parseArgs(t, tc.args...)
			opts, _, _ := resolve(tc.cfg, f)
			got, err := resolvePassword(opts, tc.cfg, f, func(string) (string, error) { return "typed", nil })
			if err != nil || got != tc.want {
				t.Errorf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}

	noPrompt := func(string) (string, error) { return "", errors.New("prompted") }
	for _, args := range [][]string{
		{"-password", "a", "-password-file", file},
		{"-password-file", filepath.Join(t.TempDir(), "missing")},
		{"-password-file", os.DevNull},
	} {
		if _, err := resolvePassword(model.Options{}, nil, parseArgs(t, args...), noPrompt); err == nil {
			t.Errorf("%v was accepted", args)
		}
	}
}

func TestResolveTTLWarningAndRequestSize(t *testing.T) {
	opts, _, sess := resolve(nil, noFlags())
	if sess.ttlWarn != defaultTTLWarning || opts.RequestLimit() != model.DefaultMaxRequestBytes {
		t.Errorf("defaults: %v, %d", sess.ttlWarn, opts.RequestLimit())
	}
	zero := 0
	if _, _, sess := resolve(&config.Config{TTLWarningSeconds: &zero}, noFlags()); sess.ttlWarn != 0 {
		t.Error("ttl_warning_seconds: 0 must turn the warnings off")
	}
	opts, _, sess = resolve(&config.Config{TTLWarningSeconds: &zero, MaxRequestBytes: 5},
		parseArgs(t, "-ttl-warning", "90", "-max-request-bytes", "7"))
	if sess.ttlWarn.Seconds() != 90 || opts.MaxRequestBytes != 7 {
		t.Errorf("flags did not win: %v, %d", sess.ttlWarn, opts.MaxRequestBytes)
	}
}

// No terminal to ask on: say what to do instead of connecting without one.
func TestMissingPasswordWithoutTerminal(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "none.json")
	code, stderr := runMainSubprocess(t, "-config", cfg, "-username", "bob")
	if code != 2 || !strings.Contains(stderr, "-password-file") {
		t.Errorf("exit %d, stderr:\n%s", code, stderr)
	}
}
