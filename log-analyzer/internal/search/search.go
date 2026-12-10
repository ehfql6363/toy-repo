// Package search filters parsed entries and merges them across files in time order.
package search

import (
	"errors"
	"regexp"
	"sort"
	"time"

	"github.com/ehfql6363/toy-repo/log-analyzer/internal/parser"
)

// MaxPatternLen is the longest text or regex pattern accepted.
const MaxPatternLen = 1000

// maxRanges caps the highlighted matches returned per entry.
const maxRanges = 50

// Source is one file's entries.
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
}

// Hit is one matching entry.
type Hit struct {
	SourceID   string
	SourceName string
	Entry      parser.Entry
	Ranges     [][2]int // byte offsets of text matches in Entry.Message
}

// Result is a page of hits.
type Result struct {
	Total int
	Hits  []Hit
	// LevelCounts counts the entries that pass every filter except the
	// level filter, so the UI can show what each level would add.
	LevelCounts map[parser.Level]int
}

// Run filters sources with q and returns hits[offset:offset+limit] in time order.
// Entries are ordered by sort key; ties keep source order, then line order.
func Run(sources []Source, q Query, offset, limit int) (Result, error) {
	re, err := compile(q)
	if err != nil {
		return Result{}, err
	}
	levels := map[parser.Level]bool{}
	for _, l := range q.Levels {
		levels[l] = true
	}
	timeFilter := !q.From.IsZero() || !q.To.IsZero()

	res := Result{LevelCounts: map[parser.Level]int{}}
	var hits []Hit
	for _, src := range sources {
		for _, e := range src.Entries {
			if timeFilter {
				if e.SortKey.IsZero() ||
					(!q.From.IsZero() && e.SortKey.Before(q.From)) ||
					(!q.To.IsZero() && e.SortKey.After(q.To)) {
					continue
				}
			}
			var ranges [][2]int
			if re != nil {
				idx := re.FindAllStringIndex(e.Message, maxRanges)
				if idx == nil {
					continue
				}
				ranges = make([][2]int, len(idx))
				for i, r := range idx {
					ranges[i] = [2]int{r[0], r[1]}
				}
			}
			res.LevelCounts[e.Level]++
			if len(levels) > 0 && !levels[e.Level] {
				continue
			}
			hits = append(hits, Hit{SourceID: src.ID, SourceName: src.Name, Entry: e, Ranges: ranges})
		}
	}

	// Stable: hits are already in source order, then line order.
	sort.SliceStable(hits, func(i, j int) bool {
		return hits[i].Entry.SortKey.Before(hits[j].Entry.SortKey)
	})

	res.Total = len(hits)
	if offset < 0 {
		offset = 0
	}
	if offset > len(hits) {
		offset = len(hits)
	}
	end := len(hits)
	if limit >= 0 && offset+limit < end {
		end = offset + limit
	}
	res.Hits = hits[offset:end]
	return res, nil
}

// ErrPatternTooLong is returned for a pattern over MaxPatternLen bytes.
var ErrPatternTooLong = errors.New("search pattern is too long")

// compile returns nil when there is no text filter. Go's regexp runs in
// linear time, so user patterns cannot cause catastrophic backtracking.
func compile(q Query) (*regexp.Regexp, error) {
	if q.Text == "" {
		return nil, nil
	}
	if len(q.Text) > MaxPatternLen {
		return nil, ErrPatternTooLong
	}
	pattern := q.Text
	if !q.Regex {
		pattern = regexp.QuoteMeta(pattern)
	}
	if !q.CaseSensitive {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	return re, nil
}
