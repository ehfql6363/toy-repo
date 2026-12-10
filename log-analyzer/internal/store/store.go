// Package store keeps uploaded, parsed files in memory.
package store

import (
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/ehfql6363/toy-repo/log-analyzer/internal/parser"
	"github.com/ehfql6363/toy-repo/log-analyzer/internal/search"
)

// EntryOverhead is the estimated memory one parsed entry takes besides its
// text: the Entry struct, string headers and slice growth (measured: 20
// million two-byte lines took about 7.5 GB, about 375 bytes each), plus 64
// bytes for the search hit that points to it in the cached search result.
const EntryOverhead = 448

// ErrMemoryLimit is returned by AddAll when the files do not fit.
var ErrMemoryLimit = errors.New("memory limit reached")

// File is one uploaded log file. Treat it as read-only once added.
type File struct {
	ID          string
	Name        string
	Size        int64 // bytes read, after gzip decompression
	Lines       int
	Entries     []parser.Entry
	Uploaded    time.Time
	First, Last time.Time // earliest and latest timestamps; zero if none
	LevelCounts map[parser.Level]int
}

// NewFile builds a File and its summary fields from parsed entries.
func NewFile(name string, size int64, lines int, entries []parser.Entry) *File {
	f := &File{
		Name:        name,
		Size:        size,
		Lines:       lines,
		Entries:     entries,
		Uploaded:    time.Now(),
		LevelCounts: map[parser.Level]int{},
	}
	for _, e := range entries {
		f.LevelCounts[e.Level]++
		if e.Time.IsZero() {
			continue
		}
		if f.First.IsZero() || e.Time.Before(f.First) {
			f.First = e.Time
		}
		if e.Time.After(f.Last) {
			f.Last = e.Time
		}
	}
	return f
}

// Cost estimates the memory f takes.
func (f *File) Cost() int64 { return f.Size + int64(len(f.Entries))*EntryOverhead }

// Store is safe for concurrent use.
type Store struct {
	mu      sync.RWMutex
	files   []*File
	seq     int
	version uint64 // changes on every Add and Delete
	used    int64  // sum of the files' Cost
}

// New returns an empty store.
func New() *Store { return &Store{} }

// Add assigns f an ID and stores it, without a memory limit.
func (s *Store) Add(f *File) {
	_ = s.AddAll([]*File{f}, 0)
}

// AddAll stores every file, or none of them when their cost would take the
// store's total past limit bytes. A limit of 0 means no limit.
func (s *Store) AddAll(files []*File, limit int64) error {
	var cost int64
	for _, f := range files {
		cost += f.Cost()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit > 0 && s.used+cost > limit {
		return ErrMemoryLimit
	}
	for _, f := range files {
		s.seq++
		f.ID = strconv.Itoa(s.seq)
		s.files = append(s.files, f)
	}
	s.used += cost
	s.version++
	return nil
}

// Used returns the estimated memory of the stored files.
func (s *Store) Used() int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.used
}

// List returns the files in upload order.
func (s *Store) List() []*File {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]*File(nil), s.files...)
}

// Delete removes a file and reports whether it existed.
func (s *Store) Delete(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, f := range s.files {
		if f.ID == id {
			s.files = append(s.files[:i:i], s.files[i+1:]...)
			s.used -= f.Cost()
			s.version++
			return true
		}
	}
	return false
}

// Sources returns the files with the given IDs, in upload order, as search
// sources, and the store version they were taken at. With no IDs it returns
// every file. Unknown IDs are ignored.
func (s *Store) Sources(ids []string) ([]search.Source, uint64) {
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []search.Source
	for _, f := range s.files {
		if len(want) == 0 || want[f.ID] {
			out = append(out, search.Source{ID: f.ID, Name: f.Name, Entries: f.Entries})
		}
	}
	return out, s.version
}
