package search

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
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
		m, err := compileRegex(q.Text, q.CaseSensitive)
		if err != nil || !q.WholeWord {
			return m, err
		}
		return wholeWordRegex{m.(regexMatcher)}, nil
	}
	var lit literal
	switch {
	case q.CaseSensitive || !hasCase(q.Text):
		lit = exactLiteral(q.Text)
	case isASCII(q.Text):
		lit = asciiFoldLiteral(strings.ToLower(q.Text))
	default:
		m, err := compileRegex(regexp.QuoteMeta(q.Text), false)
		if err != nil || !q.WholeWord {
			return m, err
		}
		return wholeWordRegex{m.(regexMatcher)}, nil
	}
	return literalMatcher{lit: lit, wholeWord: q.WholeWord}, nil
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

// literal finds a fixed text. index returns the first match in s and its
// length, or -1.
type literal interface {
	index(s string) (int, int)
}

// literalMatcher finds a literal's matches, left to right, without overlap.
// With wholeWord, a match counts only when it does not touch a word
// character on either side; a rejected match does not hide a later,
// overlapping one.
type literalMatcher struct {
	lit       literal
	wholeWord bool
}

func (m literalMatcher) findAll(s string, n int) [][2]int {
	var out [][2]int
	for pos := 0; pos <= len(s) && len(out) < n; {
		i, size := m.lit.index(s[pos:])
		if i < 0 {
			break
		}
		start, end := pos+i, pos+i+size
		if m.wholeWord && !isWordMatch(s, start, end) {
			_, step := utf8.DecodeRuneInString(s[start:])
			pos = start + max(step, 1)
			continue
		}
		out = append(out, [2]int{start, end})
		pos = end
	}
	return out
}

// exactLiteral matches its text byte for byte.
type exactLiteral string

func (l exactLiteral) index(s string) (int, int) { return strings.Index(s, string(l)), len(l) }

// asciiFoldLiteral matches its lower-case ASCII text ignoring ASCII case.
// Unlike (?i) in a regex, it does not match the Kelvin sign (U+212A) for
// "k" or the long s (U+017F) for "s"; log text does not use them.
type asciiFoldLiteral string

func (l asciiFoldLiteral) index(s string) (int, int) {
	p := string(l)
	first := p[0]
	firstUpper := first
	if first >= 'a' && first <= 'z' {
		firstUpper = first - 32
	}
	for i := 0; i+len(p) <= len(s); {
		// Jump to the next byte that can start a match.
		j := strings.IndexByte(s[i:], first)
		if firstUpper != first {
			if k := strings.IndexByte(s[i:], firstUpper); k >= 0 && (j < 0 || k < j) {
				j = k
			}
		}
		if j < 0 {
			return -1, 0
		}
		i += j
		if i+len(p) > len(s) {
			return -1, 0
		}
		if equalFoldASCII(s[i:i+len(p)], p) {
			return i, len(p)
		}
		i++
	}
	return -1, 0
}

// wholeWordRegex keeps the regex matches that are whole words. Go's \b only
// knows ASCII word characters, so the check is done here instead. Matches
// are those of FindAll, so a rejected match can hide an overlapping one.
type wholeWordRegex struct{ m regexMatcher }

func (w wholeWordRegex) findAll(s string, n int) [][2]int {
	var out [][2]int
	for _, r := range w.m.findAll(s, -1) {
		if r[1] > r[0] && isWordMatch(s, r[0], r[1]) {
			out = append(out, r)
			if len(out) == n {
				break
			}
		}
	}
	return out
}

// isWordChar reports whether r is part of a word: a letter (Hangul
// included), a digit or "_".
func isWordChar(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r)
}

// isWordMatch reports whether s[start:end] has no word character right
// before or right after it.
func isWordMatch(s string, start, end int) bool {
	if start > 0 {
		if r, _ := utf8.DecodeLastRuneInString(s[:start]); isWordChar(r) {
			return false
		}
	}
	if end < len(s) {
		if r, _ := utf8.DecodeRuneInString(s[end:]); isWordChar(r) {
			return false
		}
	}
	return true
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
