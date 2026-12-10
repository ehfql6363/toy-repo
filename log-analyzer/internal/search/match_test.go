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
		{Query{Text: "db"}, "search.literalMatcher"},
		{Query{Text: "db", CaseSensitive: true}, "search.literalMatcher"},
		{Query{Text: "연결 500"}, "search.literalMatcher"},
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
		{"asciiFold", literalMatcher{lit: asciiFoldLiteral("timeout")}},
		{"regex(?i)", regexMatcher{regexp.MustCompile("(?i)timeout")}},
		{"exact", literalMatcher{lit: exactLiteral("Timeout")}},
		{"asciiFold+word", literalMatcher{lit: asciiFoldLiteral("timeout"), wholeWord: true}},
		{"regex", regexMatcher{regexp.MustCompile("Timeout")}},
	} {
		b.Run(bc.name, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				bc.m.findAll(line, maxRanges)
			}
		})
	}
}

// refWholeWord is a slow reference for whole-word literal search: try a
// match at every rune start, keep it if it is a whole word, then go on
// after it.
func refWholeWord(text, s string, caseSensitive bool, n int) [][2]int {
	pattern := "^(?:" + regexp.QuoteMeta(text) + ")"
	if !caseSensitive {
		pattern = "(?i)" + pattern
	}
	re := regexp.MustCompile(pattern)
	var out [][2]int
	for i := 0; i <= len(s) && len(out) < n; {
		if loc := re.FindStringIndex(s[i:]); loc != nil && isWordMatch(s, i, i+loc[1]) {
			out = append(out, [2]int{i, i + loc[1]})
			i += loc[1]
			continue
		}
		if i == len(s) {
			break
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return out
}

func checkWholeWord(t *testing.T, text, s string, caseSensitive bool) {
	t.Helper()
	if text == "" || len(text) > MaxPatternLen || !utf8.ValidString(text) || !utf8.ValidString(s) {
		return
	}
	m, err := newMatcher(Query{Text: text, CaseSensitive: caseSensitive, WholeWord: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := m.(literalMatcher); !ok {
		return // regex-backed; covered by TestWholeWord
	}
	got, want := m.findAll(s, maxRanges), refWholeWord(text, s, caseSensitive, maxRanges)
	if !reflect.DeepEqual(got, want) {
		if !caseSensitive && (strings.ContainsRune(s, '\u212a') || strings.ContainsRune(s, '\u017f')) {
			return
		}
		t.Fatalf("text %q in %q (case %v): got %v, reference %v", text, s, caseSensitive, got, want)
	}
}

func TestWholeWord(t *testing.T) {
	tests := []struct {
		q    Query
		s    string
		want [][2]int
	}{
		{Query{Text: "db"}, "DB db_x db1 xdb (db) db", [][2]int{{0, 2}, {17, 19}, {21, 23}}},
		{Query{Text: "DB"}, "DB가 DB 연결 한DB", [][2]int{{6, 8}}},
		{Query{Text: "aa"}, "aaa aa", [][2]int{{4, 6}}},
		{Query{Text: "연결"}, "연결실패 연결 실패", [][2]int{{13, 19}}},
		{Query{Text: "user=42"}, "user=42 user=421", [][2]int{{0, 7}}},
		{Query{Text: "Ä"}, "Ä äx ä", [][2]int{{0, 2}, {7, 9}}},
		{Query{Text: `time\w*`, Regex: true}, "timeout timer xtime", [][2]int{{0, 7}, {8, 13}}},
		{Query{Text: `x*`, Regex: true}, "abc", nil},
	}
	for _, tt := range tests {
		tt.q.WholeWord = true
		m, err := newMatcher(tt.q)
		if err != nil {
			t.Fatal(err)
		}
		if got := m.findAll(tt.s, maxRanges); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%+v in %q: got %v, want %v", tt.q, tt.s, got, tt.want)
		}
		checkWholeWord(t, tt.q.Text, tt.s, tt.q.CaseSensitive)
	}
}

func FuzzWholeWord(f *testing.F) {
	f.Add("db", "DB db_x (db) db", false)
	f.Add("aa", "aaa aa", true)
	f.Add("연결", "연결실패 연결", false)
	f.Fuzz(func(t *testing.T, text, s string, caseSensitive bool) {
		checkWholeWord(t, text, s, caseSensitive)
	})
}
