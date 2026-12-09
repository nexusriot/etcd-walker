//go:build integration

package model

import (
	"os"
	"strings"
	"testing"
)

// A user whose role covers only part of the keyspace — the usual
// multi-tenant setup — against a real auth-enabled etcd:
//
//	ETCD_WALKER_TEST_SCOPED_ENDPOINT  host:port of an auth-enabled etcd
//	ETCD_WALKER_TEST_SCOPED_USER      a user with readwrite on --prefix /app/
//	ETCD_WALKER_TEST_SCOPED_PASSWORD
//	ETCD_WALKER_TEST_ONEKEY_USER      a user with read on the single key /cfg/k
//	ETCD_WALKER_TEST_ONEKEY_PASSWORD  (/cfg/k = "secret" and /cfg/k/child must exist)
func scopedModel(t *testing.T, userVar, passVar string) *Model {
	t.Helper()
	ep, user := os.Getenv("ETCD_WALKER_TEST_SCOPED_ENDPOINT"), os.Getenv(userVar)
	if ep == "" || user == "" {
		t.Skip("ETCD_WALKER_TEST_SCOPED_ENDPOINT / " + userVar + " not set")
	}
	host, port, _ := strings.Cut(ep, ":")
	m, err := NewModel(Options{Host: host, Port: port, Protocol: "v3", Username: user,
		Password: os.Getenv(passVar), TimeoutSeconds: 5})
	if err != nil {
		t.Fatalf("a scoped user could not connect: %v", err)
	}
	return m
}

func TestIntegrationScopedRoleCanWork(t *testing.T) {
	m := scopedModel(t, "ETCD_WALKER_TEST_SCOPED_USER", "ETCD_WALKER_TEST_SCOPED_PASSWORD")
	if err := m.Ping(); err != nil {
		t.Errorf("ping as a scoped user: %v", err)
	}
	if _, err := m.Ls("/"); err == nil || !isPermissionDenied(err) {
		t.Errorf("listing / as a scoped user = %v; want permission denied", err)
	}
	if err := m.Set("/app/it-scoped", "v"); err != nil {
		t.Fatal(err)
	}
	defer m.Del("/app/it-scoped")
	if n, err := m.Get("/app/it-scoped"); err != nil || n.Value != "v" {
		t.Fatalf("get inside the scope = %+v, %v", n, err)
	}
	// "/app" itself is outside the "/app/" grant, yet it is the user's own
	// directory: jumping to it must resolve it as one.
	if n, err := m.Get("/app"); err != nil || !n.IsDir {
		t.Errorf("get /app as its scoped user = %+v, %v; want the directory", n, err)
	}
	if _, err := m.Get("/other"); err == nil || !isPermissionDenied(err) {
		t.Errorf("get outside the scope = %v; want permission denied", err)
	}
	if _, err := m.Ls("/app"); err != nil {
		t.Errorf("listing the scope: %v", err)
	}
	w, _, err := m.Import(map[string]string{"/app/imp/a": "1", "/app/imp/b": "2"}, false)
	if err != nil || w != 2 {
		t.Errorf("import inside the scope = %d, %v", w, err)
	}
	if err := m.RenameDir("/app/imp", "/app/imp2"); err != nil {
		t.Errorf("rename inside the scope: %v", err)
	}
	_ = m.DelDir("/app/imp2")
}

// A role granted one exact key: the combined key+children read is refused
// for the children, and get must fall back to reading the key alone.
func TestIntegrationOneKeyRoleCanReadItsKey(t *testing.T) {
	m := scopedModel(t, "ETCD_WALKER_TEST_ONEKEY_USER", "ETCD_WALKER_TEST_ONEKEY_PASSWORD")
	n, err := m.Get("/cfg/k")
	if err != nil || n.Value != "secret" {
		t.Fatalf("get of the one permitted key = %+v, %v", n, err)
	}
}
