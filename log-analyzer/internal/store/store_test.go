package store

import (
	"strings"
	"testing"
	"time"

	"github.com/ehfql6363/toy-repo/log-analyzer/internal/parser"
	"github.com/ehfql6363/toy-repo/log-analyzer/internal/search"
)

func TestNewFileSummary(t *testing.T) {
	entries, lines, err := parser.Parser{Loc: time.UTC}.Parse(strings.NewReader(
		"2026-12-10 06:00:05 ERROR b\nplain\n2026-12-10 06:00:01 INFO a\n"))
	if err != nil {
		t.Fatal(err)
	}
	f := NewFile("x.log", 10, lines, entries)
	if !f.First.Equal(time.Date(2026, 12, 10, 6, 0, 1, 0, time.UTC)) || !f.Last.Equal(time.Date(2026, 12, 10, 6, 0, 5, 0, time.UTC)) {
		t.Errorf("first/last = %v / %v", f.First, f.Last)
	}
	if f.LevelCounts[parser.LevelError] != 1 || f.LevelCounts[parser.LevelInfo] != 1 || f.LevelCounts[parser.LevelUnknown] != 1 {
		t.Errorf("counts = %v", f.LevelCounts)
	}
}

func TestStore(t *testing.T) {
	s := New()
	a, b, c := NewFile("a", 0, 0, nil), NewFile("b", 0, 0, nil), NewFile("c", 0, 0, nil)
	s.Add(a)
	s.Add(b)
	s.Add(c)
	if a.ID == b.ID || b.ID == c.ID {
		t.Fatalf("IDs not unique: %q %q %q", a.ID, b.ID, c.ID)
	}

	all, v1 := s.Sources(nil)
	if got := names(all); got != "a,b,c" {
		t.Errorf("all sources = %s", got)
	}
	sel, _ := s.Sources([]string{c.ID, a.ID, "nope"})
	if got := names(sel); got != "a,c" {
		t.Errorf("selected sources = %s, want upload order a,c", got)
	}

	if !s.Delete(b.ID) || s.Delete(b.ID) {
		t.Error("delete should succeed once")
	}
	if _, v2 := s.Sources(nil); v2 == v1 {
		t.Error("version did not change after delete")
	}
	if got := len(s.List()); got != 2 {
		t.Errorf("len after delete = %d", got)
	}

	// IDs are never reused after a delete.
	d := NewFile("d", 0, 0, nil)
	s.Add(d)
	if d.ID == b.ID {
		t.Errorf("ID %q reused", d.ID)
	}
}

func names(src []search.Source) string {
	var out []string
	for _, s := range src {
		out = append(out, s.Name)
	}
	return strings.Join(out, ",")
}
