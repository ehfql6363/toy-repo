// Package search filters parsed entries and merges them across files in time order.
package search

import (
	"errors"
	"sort"
	"time"

	"github.com/ehfql6363/toy-repo/log-analyzer/internal/parser"
)

// MaxPatternLen is the longest text or regex pattern accepted.
const MaxPatternLen = 1000

// maxRanges caps the highlighted matches returned per entry.
const maxRanges = 50

// Source is one file's entries. Entries must not change while searched.
type Source struct {
	ID      string
	Name    string
	Entries []parser.Entry
}

// Query describes what to keep. Zero values mean "no filter".
type Query struct {
	Levels        []parser.Level // empty: every level
	From, To      time.Time      // inclusive bounds on the entry's sort key
	Text          string         // substring, or a regex when Regex is set
	Regex         bool
	CaseSensitive bool
	WholeWord     bool // match only where the text is not part of a longer word
}

// Hit is one matching entry.
type Hit struct {
	SourceID   string
	SourceName string
	Entry      *parser.Entry // points into the Source's entries
	Ranges     [][2]int      // byte offsets of text matches in Entry.Message
}

// Result holds every hit of a query, in time order.
type Result struct {
	Hits []Hit
	// LevelCounts counts the entries that pass every filter except the
	// level filter, so the UI can show what each level would add.
	LevelCounts map[parser.Level]int
}

// Page returns hits[offset:offset+limit], clamped to the hits there are.
func (r *Result) Page(offset, limit int) []Hit {
	offset = min(max(offset, 0), len(r.Hits))
	end := len(r.Hits)
	if limit >= 0 && limit < end-offset {
		end = offset + limit
	}
	return r.Hits[offset:end]
}

// Run filters sources with q and returns every hit, ordered by sort key.
// Ties keep source order, then line order. Entries from files without any
// timestamp come last.
func Run(sources []Source, q Query) (Result, error) {
	m, err := newMatcher(q)
	if err != nil {
		return Result{}, err
	}
	levels := map[parser.Level]bool{}
	for _, l := range q.Levels {
		levels[l] = true
	}
	timeFilter := !q.From.IsZero() || !q.To.IsZero()

	res := Result{LevelCounts: map[parser.Level]int{}}
	for _, src := range sources {
		for i := range src.Entries {
			e := &src.Entries[i]
			if timeFilter {
				if e.SortKey.IsZero() ||
					(!q.From.IsZero() && e.SortKey.Before(q.From)) ||
					(!q.To.IsZero() && e.SortKey.After(q.To)) {
					continue
				}
			}
			var ranges [][2]int
			if m != nil {
				if ranges = m.findAll(e.Message, maxRanges); ranges == nil {
					continue
				}
			}
			res.LevelCounts[e.Level]++
			if len(levels) > 0 && !levels[e.Level] {
				continue
			}
			res.Hits = append(res.Hits, Hit{SourceID: src.ID, SourceName: src.Name, Entry: e, Ranges: ranges})
		}
	}

	hits := res.Hits
	sort.SliceStable(hits, func(i, j int) bool {
		a, b := hits[i].Entry.SortKey, hits[j].Entry.SortKey
		if a.IsZero() || b.IsZero() {
			return !a.IsZero() && b.IsZero()
		}
		return a.Before(b)
	})
	return res, nil
}

// ErrPatternTooLong is returned for a pattern over MaxPatternLen bytes.
var ErrPatternTooLong = errors.New("search pattern is too long")

// Contains reports whether any entry's message has text, ignoring case.
// It stops at the first match.
func Contains(sources []Source, text string) (bool, error) {
	m, err := newMatcher(Query{Text: text})
	if err != nil || m == nil {
		return false, err
	}
	for _, src := range sources {
		for i := range src.Entries {
			if m.findAll(src.Entries[i].Message, 1) != nil {
				return true, nil
			}
		}
	}
	return false, nil
}
