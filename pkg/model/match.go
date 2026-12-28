package model

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

// MatchMode says how a search query is read. Every mode ignores case.
type MatchMode int

const (
	// MatchSubstring looks for the query anywhere in the text.
	MatchSubstring MatchMode = iota
	// MatchGlob matches whole names: * and ? stop at '/', ** does not, and
	// [a-z] / [!a-z] are character classes. A pattern without '/' is matched
	// against the key's last segment, one with '/' against the whole path (or
	// its tail, unless the pattern starts with '/').
	MatchGlob
	// MatchRegex is an unanchored Go (RE2) regular expression.
	MatchRegex
)

// matcher is a compiled query. Paths and values are matched separately because
// a glob treats '/' as a separator in one and as plain text in the other.
type matcher struct {
	key, value func(string) bool
}

func newMatcher(query string, mode MatchMode) (matcher, error) {
	switch mode {
	case MatchSubstring:
		q := strings.ToLower(query)
		has := func(s string) bool { return strings.Contains(strings.ToLower(s), q) }
		return matcher{key: has, value: has}, nil
	case MatchGlob:
		onKey, err := compileGlob(query, true)
		if err != nil {
			return matcher{}, err
		}
		onValue, err := compileGlob(query, false)
		if err != nil {
			return matcher{}, err
		}
		key := onKey.MatchString
		if !strings.Contains(query, "/") {
			key = func(s string) bool { return onKey.MatchString(path.Base(s)) }
		}
		return matcher{key: key, value: onValue.MatchString}, nil
	case MatchRegex:
		re, err := regexp.Compile("(?i)" + query)
		if err != nil {
			return matcher{}, fmt.Errorf("invalid regular expression: %w", err)
		}
		return matcher{key: re.MatchString, value: re.MatchString}, nil
	}
	return matcher{}, fmt.Errorf("unknown match mode %d", mode)
}

// compileGlob translates a glob to a regular expression.
func compileGlob(glob string, isPath bool) (*regexp.Regexp, error) {
	anyChars, anyChar, start := ".*", ".", "^"
	if isPath {
		anyChars, anyChar = "[^/]*", "[^/]"
		if strings.Contains(glob, "/") && !strings.HasPrefix(glob, "/") {
			start = "(?:^|/)"
		}
	}
	var b strings.Builder
	b.WriteString("(?is)" + start)
	rs := []rune(glob)
	for i := 0; i < len(rs); i++ {
		switch rs[i] {
		case '*':
			if i+1 < len(rs) && rs[i+1] == '*' {
				i++
				b.WriteString(".*")
			} else {
				b.WriteString(anyChars)
			}
		case '?':
			b.WriteString(anyChar)
		case '[':
			// The closing bracket; one right after the opening is literal.
			j := i + 1
			if j < len(rs) && rs[j] == '!' {
				j++
			}
			for j++; j < len(rs) && rs[j] != ']'; j++ {
			}
			if j >= len(rs) {
				return nil, fmt.Errorf("invalid glob %q: missing ]", glob)
			}
			set, neg := string(rs[i+1:j]), ""
			if strings.HasPrefix(set, "!") {
				set, neg = set[1:], "^"
			}
			// Only '-' keeps its meaning inside the class.
			set = strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`, `^`, `\^`).Replace(set)
			b.WriteString("[" + neg + set + "]")
			i = j
		default:
			b.WriteString(regexp.QuoteMeta(string(rs[i])))
		}
	}
	b.WriteString("$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil, fmt.Errorf("invalid glob %q", glob)
	}
	return re, nil
}
