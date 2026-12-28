package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strconv"
	"strings"

	"golang.org/x/term"

	"github.com/nexusriot/etcd-walker/pkg/config"
	"github.com/nexusriot/etcd-walker/pkg/model"
)

// applyEnv overlays the connection settings found in the environment on cfg,
// so resolve sees them above the config file and below the flags. ETCDCTL_* is
// read so a shell set up for etcdctl works as it is; the tool's own
// ETCD_WALKER_* names win over it. cfg is not modified. notes are things worth
// telling the user before the UI takes the screen.
//
// hostGiven means -host is on the command line. An endpoint is one thing: its
// port and scheme must not be combined with a host that came from elsewhere, so
// ETCDCTL_ENDPOINTS is ignored as a whole when the host is set more
// specifically.
func applyEnv(cfg *config.Config, getenv func(string) string, hostGiven bool) (out *config.Config, notes []string, err error) {
	out = &config.Config{}
	if cfg != nil {
		*out = *cfg
	}
	if out.Password != "" && out.PasswordFile != "" {
		return nil, nil, errors.New("config sets both password and password_file; keep one")
	}

	str := func(dst *string, names ...string) bool {
		for _, n := range names {
			if v := getenv(n); v != "" {
				*dst = v
				return true
			}
		}
		return false
	}
	boolean := func(dst *bool, names ...string) error {
		for _, n := range names {
			if v := getenv(n); v != "" {
				b, perr := strconv.ParseBool(v)
				if perr != nil {
					return fmt.Errorf("%s: %q is not a boolean", n, v)
				}
				*dst = b
				return nil
			}
		}
		return nil
	}

	// TLS material implies TLS, as it does for etcdctl; an explicit scheme or
	// ETCD_WALKER_TLS below overrides that.
	ca := str(&out.TLSCAFile, "ETCD_WALKER_TLS_CA", "ETCDCTL_CACERT")
	crt := str(&out.TLSCertFile, "ETCD_WALKER_TLS_CERT", "ETCDCTL_CERT")
	key := str(&out.TLSKeyFile, "ETCD_WALKER_TLS_KEY", "ETCDCTL_KEY")
	if ca || crt || key {
		out.TLSEnabled = true
	}
	if eps := getenv("ETCDCTL_ENDPOINTS"); eps != "" && !hostGiven && getenv("ETCD_WALKER_HOST") == "" {
		first, rest, _ := strings.Cut(eps, ",")
		scheme, host, port, perr := parseEndpoint(first)
		if perr != nil {
			return nil, nil, fmt.Errorf("ETCDCTL_ENDPOINTS: %w", perr)
		}
		out.Host, out.Port = host, port
		switch scheme {
		case "https":
			out.TLSEnabled = true
		case "http":
			out.TLSEnabled = false
		}
		if strings.TrimSpace(rest) != "" {
			notes = append(notes, fmt.Sprintf("ETCDCTL_ENDPOINTS lists several endpoints; using the first, %s", strings.TrimSpace(first)))
		}
	}
	str(&out.Host, "ETCD_WALKER_HOST")
	str(&out.Port, "ETCD_WALKER_PORT")
	str(&out.Protocol, "ETCD_WALKER_PROTOCOL")
	if err := boolean(&out.TLSEnabled, "ETCD_WALKER_TLS"); err != nil {
		return nil, nil, err
	}
	if err := boolean(&out.TLSSkipVerify, "ETCD_WALKER_TLS_SKIP_VERIFY", "ETCDCTL_INSECURE_SKIP_TLS_VERIFY"); err != nil {
		return nil, nil, err
	}
	if v := getenv("ETCD_WALKER_TIMEOUT"); v != "" {
		n, perr := strconv.Atoi(v)
		if perr != nil || n <= 0 {
			return nil, nil, fmt.Errorf("ETCD_WALKER_TIMEOUT: %q is not a positive number of seconds", v)
		}
		out.TimeoutSeconds = n
	}

	// Credentials. Whatever this layer says about the password replaces both of
	// the config's ways of giving one.
	password := func(v string) { out.Password, out.PasswordFile = v, "" }
	cfgUser := out.Username
	if user := getenv("ETCDCTL_USER"); user != "" && getenv("ETCD_WALKER_USERNAME") == "" {
		// etcdctl's form is user[:password]; with ETCDCTL_PASSWORD set the
		// whole string is the user name.
		pw := getenv("ETCDCTL_PASSWORD")
		if pw == "" {
			user, pw, _ = strings.Cut(user, ":")
		}
		out.Username = user
		if pw != "" {
			password(pw)
		}
	}
	str(&out.Username, "ETCD_WALKER_USERNAME")
	if out.Username != cfgUser && cfg != nil && out.Password == cfg.Password && out.PasswordFile == cfg.PasswordFile {
		password("") // the config's password belongs to the config's user
	}
	pw, file := getenv("ETCD_WALKER_PASSWORD"), getenv("ETCD_WALKER_PASSWORD_FILE")
	switch {
	case pw != "" && file != "":
		return nil, nil, errors.New("ETCD_WALKER_PASSWORD and ETCD_WALKER_PASSWORD_FILE are both set; keep one")
	case pw != "":
		password(pw)
	case file != "":
		out.Password, out.PasswordFile = "", file
	}
	return out, notes, nil
}

// parseEndpoint splits an etcdctl endpoint: host:port with an optional http://
// or https:// in front.
func parseEndpoint(ep string) (scheme, host, port string, err error) {
	ep = strings.TrimSpace(ep)
	rest := ep
	if s, r, ok := strings.Cut(ep, "://"); ok {
		scheme, rest = strings.ToLower(s), strings.TrimSuffix(r, "/")
		if scheme != "http" && scheme != "https" {
			return "", "", "", fmt.Errorf("%q: unsupported scheme %q", ep, scheme)
		}
	}
	host, port, err = net.SplitHostPort(rest)
	if err != nil || host == "" || port == "" {
		return "", "", "", fmt.Errorf("%q is not host:port", ep)
	}
	return scheme, host, port, nil
}

// resolvePassword settles the password. The most specific place that says
// anything wins: the command line, then the environment, then the config (the
// last two already merged into cfg). prompt is asked only when a user name is
// set and nothing gave a password at all.
func resolvePassword(opts model.Options, cfg *config.Config, f cliFlags, prompt func(user string) (string, error)) (string, error) {
	switch {
	case f.password.set && f.passwordFile.set:
		return "", errors.New("-password and -password-file are both given; keep one")
	case f.password.set:
		return opts.Password, nil // an explicit -password '' is an answer too
	case f.passwordFile.set:
		return readPasswordFile(f.passwordFile.value)
	case cfg != nil && cfg.PasswordFile != "":
		return readPasswordFile(cfg.PasswordFile)
	case opts.Username == "" || opts.Password != "":
		return opts.Password, nil
	}
	return prompt(opts.Username)
}

// readPasswordFile returns the file's content without its trailing line break.
func readPasswordFile(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("password file: %w", err)
	}
	pw := strings.TrimRight(string(raw), "\r\n")
	if pw == "" {
		return "", fmt.Errorf("password file %s is empty", path)
	}
	return pw, nil
}

// promptPassword asks on the terminal without echoing.
func promptPassword(user string) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return "", fmt.Errorf("user %q has no password and there is no terminal to ask on; use -password-file or ETCD_WALKER_PASSWORD", user)
	}
	// Ctrl+C still kills the process while the echo is off; put the terminal
	// back first or the user's shell is left typing blind.
	if state, err := term.GetState(fd); err == nil {
		sig := make(chan os.Signal, 1)
		done := make(chan struct{})
		signal.Notify(sig, os.Interrupt)
		defer func() { signal.Stop(sig); close(done) }()
		go func() {
			select {
			case <-sig:
				_ = term.Restore(fd, state)
				fmt.Fprintln(os.Stderr)
				os.Exit(130)
			case <-done:
			}
		}()
	}
	fmt.Fprintf(os.Stderr, "Password for etcd user %s: ", user)
	pw, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return "", fmt.Errorf("reading password: %w", err)
	}
	return string(pw), nil
}
