package model

import (
	"testing"
)

func TestMatcher(t *testing.T) {
	for _, tc := range []struct {
		q    string
		mode MatchMode
		s    string
		want bool
	}{
		{"CONF", MatchSubstring, "/app/config", true},
		{"a.c", MatchSubstring, "/abc", false},
		{"*.JSON", MatchGlob, "/app/x.json", true},
		{"*.json", MatchGlob, "/app/x.json.bak", false},
		{"conf*", MatchGlob, "/conf/other", false},
		{"/app/*", MatchGlob, "/app/x", true},
		{"/app/*", MatchGlob, "/app/x/y", false},
		{"/app/**", MatchGlob, "/app/x/y", true},
		{"/app/*", MatchGlob, "/z/app/x", false},
		{"app/*", MatchGlob, "/z/app/x", true},
		{"app/*", MatchGlob, "/zapp/x", false},
		{"k?", MatchGlob, "/k1", true},
		{"k[0-9]", MatchGlob, "/k5", true},
		{"k[!0-9]", MatchGlob, "/k5", false},
		{"k[]]", MatchGlob, "/k]", true},
		{"a.c", MatchGlob, "/abc", false},
		{`^/app/\d+$`, MatchRegex, "/app/42", true},
		{"APP", MatchRegex, "/app/42", true},
	} {
		m, err := newMatcher(tc.q, tc.mode)
		if err != nil {
			t.Errorf("%q: %v", tc.q, err)
			continue
		}
		if got := m.key(tc.s); got != tc.want {
			t.Errorf("mode %d %q on %q = %v", tc.mode, tc.q, tc.s, got)
		}
	}
	// In a value '/' is plain text and there is no last segment.
	m, _ := newMatcher("http*", MatchGlob)
	if !m.value("http://a/b\nmore") || m.value("see http://a") {
		t.Error("glob on values")
	}
	for q, mode := range map[string]MatchMode{"(": MatchRegex, "[a": MatchGlob, "[z-a]": MatchGlob} {
		if _, err := newMatcher(q, mode); err == nil {
			t.Errorf("%q was accepted", q)
		}
	}
}
