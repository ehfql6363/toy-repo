package search

import (
	"reflect"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

// The literal matchers must find exactly what a quoted regex finds.
func checkLiteral(t *testing.T, text, s string, caseSensitive bool) {
	t.Helper()
	// Search text arrives through JSON, which always yields valid UTF-8.
	if text == "" || len(text) > MaxPatternLen || !utf8.ValidString(text) {
		return
	}
	m, err := newMatcher(Query{Text: text, CaseSensitive: caseSensitive})
	if err != nil {
		t.Fatal(err)
	}
	pattern := regexp.QuoteMeta(text)
	if !caseSensitive {
		pattern = "(?i)" + pattern
	}
	ref := regexMatcher{regexp.MustCompile(pattern)}
	got, want := m.findAll(s, maxRanges), ref.findAll(s, maxRanges)
	if !reflect.DeepEqual(got, want) {
		if !caseSensitive && (strings.ContainsRune(s, 'K') || strings.ContainsRune(s, 'ſ')) {
			return // documented difference of asciiFoldMatcher
		}
		t.Fatalf("text %q in %q (case %v): got %v, regex %v (%T)", text, s, caseSensitive, got, want, m)
	}
}

func TestLiteralMatchersMatchRegex(t *testing.T) {
	cases := []struct{ text, s string }{
		{"db", "ERROR Db db DB dB"},
		{"aa", "aaaaa"},
		{"x", ""},
		{"연결", "연결 실패 연결"},
		{"Straße", "STRASSE straße STRAßE"},
		{"a.b", "aXb a.b A.B"},
		{"Ä", "ä Ä"},
		{"zz", "z"},
	}
	for _, c := range cases {
		checkLiteral(t, c.text, c.s, false)
		checkLiteral(t, c.text, c.s, true)
	}
}

func TestMatcherChoice(t *testing.T) {
	tests := []struct {
		q    Query
		want string
	}{
		{Query{Text: "db"}, "search.asciiFoldMatcher"},
		{Query{Text: "db", CaseSensitive: true}, "search.exactMatcher"},
		{Query{Text: "연결 500"}, "search.exactMatcher"},
		{Query{Text: "Ä"}, "search.regexMatcher"},
		{Query{Text: "d.", Regex: true}, "search.regexMatcher"},
	}
	for _, tt := range tests {
		m, err := newMatcher(tt.q)
		if err != nil {
			t.Fatal(err)
		}
		if got := reflect.TypeOf(m).String(); got != tt.want {
			t.Errorf("%+v: matcher %s, want %s", tt.q, got, tt.want)
		}
	}
}

func FuzzLiteralMatchers(f *testing.F) {
	f.Add("db", "ERROR Db db DB", false)
	f.Add("연결", "연결 실패", true)
	f.Add("K", "K k K", false)
	f.Fuzz(func(t *testing.T, text, s string, caseSensitive bool) {
		checkLiteral(t, text, s, caseSensitive)
	})
}

func BenchmarkMatch(b *testing.B) {
	line := strings.Repeat("2026-12-10 06:10:38 INFO [main] request handled in 12ms user=42 ", 3) + "Connection Timeout"
	for _, bc := range []struct {
		name string
		m    matcher
	}{
		{"asciiFold", asciiFoldMatcher("timeout")},
		{"regex(?i)", regexMatcher{regexp.MustCompile("(?i)timeout")}},
		{"exact", exactMatcher("Timeout")},
		{"regex", regexMatcher{regexp.MustCompile("Timeout")}},
	} {
		b.Run(bc.name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				bc.m.findAll(line, maxRanges)
			}
		})
	}
}
