package search

import (
	"regexp"
	"strings"
	"unicode"
)

// matcher finds non-overlapping matches, left to right, like
// regexp.FindAllStringIndex. It returns nil when there is none.
type matcher interface {
	findAll(s string, n int) [][2]int
}

// newMatcher picks the cheapest matcher for q, or returns nil when q has
// no text filter. Plain text never goes through the regex engine unless it
// has non-ASCII letters with case and the search ignores case.
func newMatcher(q Query) (matcher, error) {
	if q.Text == "" {
		return nil, nil
	}
	if len(q.Text) > MaxPatternLen {
		return nil, ErrPatternTooLong
	}
	if q.Regex {
		return compileRegex(q.Text, q.CaseSensitive)
	}
	if q.CaseSensitive || !hasCase(q.Text) {
		return exactMatcher(q.Text), nil
	}
	if isASCII(q.Text) {
		return asciiFoldMatcher(strings.ToLower(q.Text)), nil
	}
	return compileRegex(regexp.QuoteMeta(q.Text), false)
}

// compileRegex builds a regex matcher. Go's regexp runs in linear time,
// so a user pattern cannot cause catastrophic backtracking.
func compileRegex(pattern string, caseSensitive bool) (matcher, error) {
	if !caseSensitive {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	return regexMatcher{re}, nil
}

type regexMatcher struct{ re *regexp.Regexp }

func (m regexMatcher) findAll(s string, n int) [][2]int {
	idx := m.re.FindAllStringIndex(s, n)
	if idx == nil {
		return nil
	}
	out := make([][2]int, len(idx))
	for i, r := range idx {
		out[i] = [2]int{r[0], r[1]}
	}
	return out
}

// exactMatcher matches its text byte for byte.
type exactMatcher string

func (m exactMatcher) findAll(s string, n int) [][2]int {
	p := string(m)
	var out [][2]int
	for pos := 0; len(out) < n; {
		i := strings.Index(s[pos:], p)
		if i < 0 {
			break
		}
		start := pos + i
		out = append(out, [2]int{start, start + len(p)})
		pos = start + len(p)
	}
	return out
}

// asciiFoldMatcher matches its lower-case ASCII text ignoring ASCII case.
// Unlike (?i) in a regex, it does not match the Kelvin sign (U+212A) for
// "k" or the long s (U+017F) for "s"; log text does not use them.
type asciiFoldMatcher string

func (m asciiFoldMatcher) findAll(s string, n int) [][2]int {
	p := string(m)
	first := p[0]
	firstUpper := first
	if first >= 'a' && first <= 'z' {
		firstUpper = first - 32
	}
	var out [][2]int
	for i := 0; i+len(p) <= len(s) && len(out) < n; {
		// Jump to the next byte that can start a match.
		j := strings.IndexByte(s[i:], first)
		if firstUpper != first {
			if k := strings.IndexByte(s[i:], firstUpper); k >= 0 && (j < 0 || k < j) {
				j = k
			}
		}
		if j < 0 {
			break
		}
		i += j
		if i+len(p) > len(s) {
			break
		}
		if equalFoldASCII(s[i:i+len(p)], p) {
			out = append(out, [2]int{i, i + len(p)})
			i += len(p)
		} else {
			i++
		}
	}
	return out
}

// equalFoldASCII compares s with the lower-case ASCII string p.
func equalFoldASCII(s, p string) bool {
	for i := 0; i < len(p); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 32
		}
		if c != p[i] {
			return false
		}
	}
	return true
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

// hasCase reports whether s has a letter with another case, such as "a"
// or "Ä". Korean, digits and punctuation have none.
func hasCase(s string) bool {
	for _, r := range s {
		if unicode.SimpleFold(r) != r {
			return true
		}
	}
	return false
}
