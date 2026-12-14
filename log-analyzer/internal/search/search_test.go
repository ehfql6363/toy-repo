package search

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ehfql6363/toy-repo/log-analyzer/internal/parser"
)

func parse(t *testing.T, id, text string) Source {
	t.Helper()
	entries, _, err := parser.Parser{Loc: time.UTC}.Parse(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	return Source{ID: id, Name: id + ".log", Entries: entries}
}

func at(h, m, s int) time.Time { return time.Date(2026, 12, 10, h, m, s, 0, time.UTC) }

func sources(t *testing.T) []Source {
	a := parse(t, "a", ""+
		"2026-12-10 06:00:00 INFO start\n"+
		"2026-12-10 06:00:02 ERROR db timeout\n"+
		"\tat Db.query\n"+
		"2026-12-10 06:00:04 WARN retry db\n")
	b := parse(t, "b", ""+
		"2026-12-10 06:00:01 INFO hello\n"+
		"2026-12-10 06:00:02 ERROR cache miss\n"+
		"untimed line\n"+
		"2026-12-10 06:00:05 DEBUG bye\n")
	return []Source{a, b}
}

// keys renders a hit as "source:line".
func keys(hits []Hit) []string {
	var out []string
	for _, h := range hits {
		out = append(out, h.SourceID+":"+strconv.Itoa(h.Entry.Line))
	}
	return out
}

func TestRun(t *testing.T) {
	tests := []struct {
		name   string
		q      Query
		want   []string
		counts map[parser.Level]int
	}{
		{
			name: "no filter merges files by time, ties keep file order",
			want: []string{"a:1", "b:1", "a:2", "b:2", "b:3", "a:4", "b:4"},
		},
		{
			name:   "level filter, counts ignore it",
			q:      Query{Levels: []parser.Level{parser.LevelError}},
			want:   []string{"a:2", "b:2"},
			counts: map[parser.Level]int{parser.LevelInfo: 2, parser.LevelError: 2, parser.LevelWarn: 1, parser.LevelUnknown: 1, parser.LevelDebug: 1},
		},
		{
			name: "text is case-insensitive substring and searches continuation lines",
			q:    Query{Text: "DB.QUERY"},
			want: []string{"a:2"},
		},
		{
			name: "case-sensitive text",
			q:    Query{Text: "DB", CaseSensitive: true},
			want: nil,
		},
		{
			name: "text is literal unless regex is set",
			q:    Query{Text: "d.*t"},
			want: nil,
		},
		{
			name: "regex",
			q:    Query{Text: `^(error|warn)\b.*db`, Regex: true},
			want: []string{"a:2", "a:4"},
		},
		{
			name: "time range is inclusive and untimed entries use the time above them",
			q:    Query{From: at(6, 0, 2), To: at(6, 0, 4)},
			want: []string{"a:2", "b:2", "b:3", "a:4"},
		},
		{
			name: "open-ended time range",
			q:    Query{From: at(6, 0, 4)},
			want: []string{"a:4", "b:4"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := Run(sources(t), tt.q)
			if err != nil {
				t.Fatal(err)
			}
			if got := keys(res.Hits); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("hits = %v, want %v", got, tt.want)
			}
			if tt.counts != nil && !reflect.DeepEqual(res.LevelCounts, tt.counts) {
				t.Errorf("counts = %v, want %v", res.LevelCounts, tt.counts)
			}
		})
	}
}

func TestRunRanges(t *testing.T) {
	src := parse(t, "a", "2026-12-10 06:00:00 ERROR Db db DB\n")
	res, err := Run([]Source{src}, Query{Text: "db"})
	if err != nil {
		t.Fatal(err)
	}
	want := [][2]int{{6, 8}, {9, 11}, {12, 14}}
	if got := res.Hits[0].Ranges; !reflect.DeepEqual(got, want) {
		t.Errorf("ranges = %v, want %v", got, want)
	}
}

func TestRunPaging(t *testing.T) {
	tests := []struct {
		offset, limit int
		want          []string
	}{
		{0, 2, []string{"a:1", "b:1"}},
		{5, 10, []string{"a:4", "b:4"}},
		{7, 10, nil},
		{100, 10, nil},
		{-3, 1, []string{"a:1"}},
	}
	res, err := Run(sources(t), Query{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range tests {
		if got := keys(res.Page(tt.offset, tt.limit)); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("offset %d limit %d: hits = %v, want %v", tt.offset, tt.limit, got, tt.want)
		}
	}
}

func TestRunBadPattern(t *testing.T) {
	if _, err := Run(nil, Query{Text: "(", Regex: true}); err == nil {
		t.Error("want error for invalid regex")
	}
	if _, err := Run(nil, Query{Text: strings.Repeat("a", MaxPatternLen+1)}); err != ErrPatternTooLong {
		t.Errorf("err = %v, want ErrPatternTooLong", err)
	}
}

func TestUntimedFileSortsLast(t *testing.T) {
	plain := parse(t, "p", "no time 1\nno time 2\n")
	timed := parse(t, "t", "banner\n2026-12-10 06:00:00 INFO x\n")
	res, err := Run([]Source{plain, timed}, Query{})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := keys(res.Hits), []string{"t:1", "t:2", "p:1", "p:2"}; !reflect.DeepEqual(got, want) {
		t.Errorf("hits = %v, want %v", got, want)
	}
}

func TestContains(t *testing.T) {
	src := sources(t)
	for text, want := range map[string]bool{"TIMEOUT": true, "Db.query": true, "bye": true, "결제": false, "nothing": false} {
		if got, err := Contains(src, text); err != nil || got != want {
			t.Errorf("Contains(%q) = %v, %v; want %v", text, got, err, want)
		}
	}
}
