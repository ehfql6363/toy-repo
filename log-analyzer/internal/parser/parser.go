// Package parser turns raw log text into entries.
//
// Each line's format is detected on its own, so one file may mix formats.
// Supported: application logs that start with an ISO-like timestamp,
// Nginx/Apache access logs (common and combined), and JSON lines.
// Anything else is kept as a plain entry. Indented lines and Java stack
// trace lines are merged into the entry above them.
package parser

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"time"
)

// Level is a normalized log level. The empty Level means unknown.
type Level string

const (
	LevelUnknown Level = ""
	LevelTrace   Level = "TRACE"
	LevelDebug   Level = "DEBUG"
	LevelInfo    Level = "INFO"
	LevelWarn    Level = "WARN"
	LevelError   Level = "ERROR"
	LevelFatal   Level = "FATAL"
)

// Levels lists every level, unknown last.
var Levels = []Level{LevelTrace, LevelDebug, LevelInfo, LevelWarn, LevelError, LevelFatal, LevelUnknown}

// Format names the detected format of an entry's first line.
const (
	FormatApp    = "app"
	FormatAccess = "access"
	FormatJSON   = "json"
	FormatPlain  = "plain"
)

// MaxLineBytes is the longest line the parser accepts.
const MaxLineBytes = 16 << 20

// Entry is one log record. A record can span several lines.
type Entry struct {
	Line    int       // 1-based number of the record's first line
	Time    time.Time // zero when the record has no timestamp
	SortKey time.Time // Time, else the nearest timestamp above it in the file, else the first one below it; zero if the file has none
	Level   Level
	Format  string
	Message string // text shown and searched; continuation lines joined by "\n"
}

// Parser parses log text. Timestamps without a zone are read in Loc.
type Parser struct {
	Loc        *time.Location
	MaxEntries int // stop with ErrTooManyEntries past this many entries; 0 means no limit
}

// ErrTooManyEntries is returned when a file has more than MaxEntries entries.
var ErrTooManyEntries = errors.New("too many log entries")

// Parse reads r to the end. It returns the entries and the number of lines read.
func (p Parser) Parse(r io.Reader) ([]Entry, int, error) {
	loc := p.Loc
	if loc == nil {
		loc = time.Local
	}

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), MaxLineBytes)

	var (
		entries  []Entry
		lineNo   int
		lastTime time.Time
		cont     []string // continuation lines of the last entry, joined when it is complete
		inTrace  bool     // the last entry holds an open Python traceback
	)
	flush := func() {
		if len(cont) > 0 {
			last := &entries[len(entries)-1]
			last.Message = last.Message + "\n" + strings.Join(cont, "\n")
			cont = cont[:0]
		}
	}
	for sc.Scan() {
		lineNo++
		line := strings.TrimRight(sc.Text(), "\r")
		if lineNo == 1 {
			line = strings.TrimPrefix(line, "\uFEFF")
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		if len(entries) > 0 {
			if merge, trace := continues(line, inTrace); merge {
				cont = append(cont, line)
				inTrace = trace
				continue
			}
		}
		flush()
		if p.MaxEntries > 0 && len(entries) >= p.MaxEntries {
			return entries, lineNo, ErrTooManyEntries
		}
		inTrace = isTracebackStart(line)

		e := parseLine(line, loc)
		e.Line = lineNo
		if !e.Time.IsZero() {
			lastTime = e.Time
		}
		e.SortKey = lastTime
		entries = append(entries, e)
	}
	flush()
	backfillSortKeys(entries)
	if err := sc.Err(); err != nil {
		if err == bufio.ErrTooLong {
			return entries, lineNo, fmt.Errorf("line %d is longer than %d bytes", lineNo+1, MaxLineBytes)
		}
		return entries, lineNo, err
	}
	return entries, lineNo, nil
}

// backfillSortKeys gives the entries above a file's first timestamp that
// timestamp as their sort key, so a banner line stays next to its file's
// first records instead of sorting before every other file.
func backfillSortKeys(entries []Entry) {
	for i, e := range entries {
		if e.Time.IsZero() {
			continue
		}
		for j := 0; j < i; j++ {
			entries[j].SortKey = e.Time
		}
		return
	}
}

// continues reports whether line belongs to the entry above it, and
// whether a Python traceback is still open after it. inTrace says whether
// one is open before it. A line continues the entry above when it is
//   - indented,
//   - a Java stack frame, "Caused by:" line or exception header such as
//     "java.sql.SQLException: msg" or "Exception in thread "main" ...",
//   - a Python traceback's first line, the lines that chain two tracebacks,
//     or, inside a traceback, its closing "ValueError: msg" line.
func continues(line string, inTrace bool) (merge, trace bool) {
	switch {
	case line[0] == ' ' || line[0] == '\t':
		return true, inTrace
	case isTracebackStart(line):
		return true, true
	case strings.HasPrefix(line, "During handling of the above exception") ||
		strings.HasPrefix(line, "The above exception was the direct cause"):
		return true, true
	case inTrace && isPythonExceptionLine(line):
		return true, false
	case strings.HasPrefix(line, "Caused by:") || strings.HasPrefix(line, "Exception in thread ") ||
		isJavaFrame(line) || isJavaExceptionHeader(line):
		return true, false
	}
	return false, false
}

func isTracebackStart(line string) bool {
	return strings.HasPrefix(line, "Traceback (most recent call last):")
}

func isIdentByte(c byte) bool {
	return c == '_' || c == '$' || isDigit(c) || (c|0x20 >= 'a' && c|0x20 <= 'z')
}

// exceptionName returns the dotted name at the start of line when it is
// followed by ":" or the end of the line, as in "pkg.FooError: msg".
func exceptionName(line string) (string, bool) {
	i := 0
	for i < len(line) && (isIdentByte(line[i]) || line[i] == '.') {
		i++
	}
	if i == 0 || (i < len(line) && line[i] != ':') {
		return "", false
	}
	return line[:i], true
}

// isJavaExceptionHeader matches "java.sql.SQLTimeoutException: msg": a
// qualified class name ending in Exception, Error or Throwable. The dot
// keeps plain "Error: msg" log lines from being merged.
func isJavaExceptionHeader(line string) bool {
	name, ok := exceptionName(line)
	if !ok || !strings.Contains(name, ".") || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".") {
		return false
	}
	return strings.HasSuffix(name, "Exception") || strings.HasSuffix(name, "Error") || strings.HasSuffix(name, "Throwable")
}

// isPythonExceptionLine matches the last line of a traceback, such as
// "ValueError: bad value", "KeyboardInterrupt" or "requests.HTTPError: 500".
func isPythonExceptionLine(line string) bool {
	name, ok := exceptionName(line)
	return ok && ((name[0] >= 'A' && name[0] <= 'Z') || strings.Contains(name, "."))
}

// isJavaFrame reports whether line looks like "at pkg.Class.method(File.java:10)".
// Requiring the name and "(" keeps prose such as "at least one failed" apart.
func isJavaFrame(line string) bool {
	rest, ok := strings.CutPrefix(line, "at ")
	if !ok {
		return false
	}
	i := 0
	for i < len(rest) {
		c := rest[i]
		if c == '(' {
			return i > 0 && strings.Contains(rest[:i], ".")
		}
		if !(c == '.' || c == '$' || c == '_' || c == '/' || c == '<' || c == '>' ||
			isDigit(c) || (c|0x20 >= 'a' && c|0x20 <= 'z') || c >= 0x80) {
			return false
		}
		i++
	}
	return false
}

func parseLine(line string, loc *time.Location) Entry {
	if line[0] == '{' {
		if e, ok := parseJSON(line, loc); ok {
			return e
		}
	}
	if e, ok := parseApp(line, loc); ok {
		return e
	}
	if e, ok := parseAccess(line); ok {
		return e
	}
	return Entry{Format: FormatPlain, Level: levelFromTokens(line), Message: line}
}

// parseApp handles lines that start with an ISO-like timestamp, such as
// "2026-12-10 06:10:38", "2026-12-10T06:10:38.123Z" or
// "[2026-12-10 06:10:38,123 +0900]".
func parseApp(line string, loc *time.Location) (Entry, bool) {
	st, n, ok := scanAppStamp(line)
	if !ok {
		return Entry{}, false
	}
	t, ok := buildTime(st, loc)
	if !ok {
		return Entry{}, false
	}
	rest := line[n:]
	return Entry{Time: t, Level: levelFromTokens(rest), Format: FormatApp, Message: rest}, true
}

// parseAccess handles the Nginx/Apache common and combined log formats.
// The level comes from the status: 5xx is ERROR, 4xx is WARN, else INFO.
func parseAccess(line string) (Entry, bool) {
	f, ok := scanAccess(line)
	if !ok {
		return Entry{}, false
	}
	t, ok := parseAccessTime(f.stamp)
	if !ok {
		return Entry{}, false
	}
	level := LevelInfo
	switch {
	case f.status >= 500:
		level = LevelError
	case f.status >= 400:
		level = LevelWarn
	}
	return Entry{Time: t, Level: level, Format: FormatAccess, Message: line}, true
}

var (
	jsonTimeKeys  = []string{"time", "timestamp", "ts", "@timestamp", "datetime"}
	jsonLevelKeys = []string{"level", "severity", "lvl", "loglevel"}
	jsonMsgKeys   = []string{"msg", "message"}
)

func parseJSON(line string, loc *time.Location) (Entry, bool) {
	var obj map[string]any
	if err := json.Unmarshal([]byte(line), &obj); err != nil {
		return Entry{}, false
	}
	e := Entry{Format: FormatJSON}
	used := map[string]bool{}

	if k, v := pick(obj, jsonTimeKeys); k != "" {
		if t, ok := jsonTime(v, loc); ok {
			e.Time = t
			used[k] = true
		}
	}
	if k, v := pick(obj, jsonLevelKeys); k != "" {
		e.Level = jsonLevel(v)
		used[k] = true
	}
	k, v := pick(obj, jsonMsgKeys)
	msg, isString := v.(string)
	if k == "" || !isString {
		e.Message = line
		return e, true
	}
	used[k] = true

	var extra []string
	for key := range obj {
		if !used[key] {
			extra = append(extra, key)
		}
	}
	sort.Strings(extra)
	var b strings.Builder
	b.WriteString(msg)
	for _, key := range extra {
		val, err := json.Marshal(obj[key])
		if err != nil {
			continue
		}
		b.WriteString(" ")
		b.WriteString(key)
		b.WriteString("=")
		if s, ok := obj[key].(string); ok {
			b.WriteString(s)
		} else {
			b.Write(val)
		}
	}
	e.Message = b.String()
	return e, true
}

func pick(obj map[string]any, keys []string) (string, any) {
	for _, k := range keys {
		if v, ok := obj[k]; ok {
			return k, v
		}
	}
	return "", nil
}

func jsonTime(v any, loc *time.Location) (time.Time, bool) {
	switch x := v.(type) {
	case string:
		if st, n, ok := scanAppStamp(x); ok && n == len(strings.TrimSpace(x)) {
			return buildTime(st, loc)
		}
		t, err := time.Parse(time.RFC3339Nano, x)
		return t, err == nil
	case float64:
		// Epoch numbers: the unit is guessed from the size. Seconds stop at
		// 1e11 (year 5138), so larger values are ms, then µs, then ns.
		if x <= 0 || x >= 1e19 || math.IsNaN(x) {
			return time.Time{}, false
		}
		switch {
		case x >= 1e17:
			return time.Unix(0, int64(x)).In(loc), true
		case x >= 1e14:
			return time.UnixMicro(int64(x)).In(loc), true
		case x >= 1e11:
			return time.UnixMilli(int64(x)).In(loc), true
		}
		sec, frac := math.Modf(x)
		return time.Unix(int64(sec), int64(frac*1e9)).In(loc), true
	}
	return time.Time{}, false
}

// jsonLevel understands level names and the numeric levels used by
// pino and bunyan (10 trace ... 60 fatal).
func jsonLevel(v any) Level {
	switch x := v.(type) {
	case string:
		return normalizeLevel(x)
	case float64:
		switch {
		case x >= 60:
			return LevelFatal
		case x >= 50:
			return LevelError
		case x >= 40:
			return LevelWarn
		case x >= 30:
			return LevelInfo
		case x >= 20:
			return LevelDebug
		case x >= 10:
			return LevelTrace
		}
	}
	return LevelUnknown
}

var levelNames = map[string]Level{
	"TRACE": LevelTrace, "FINEST": LevelTrace, "FINER": LevelTrace,
	"DEBUG": LevelDebug, "DBG": LevelDebug, "FINE": LevelDebug,
	"INFO": LevelInfo, "INF": LevelInfo, "NOTICE": LevelInfo,
	"WARN": LevelWarn, "WARNING": LevelWarn, "WRN": LevelWarn,
	"ERROR": LevelError, "ERR": LevelError, "SEVERE": LevelError,
	"FATAL": LevelFatal, "CRITICAL": LevelFatal, "CRIT": LevelFatal, "PANIC": LevelFatal, "EMERG": LevelFatal, "ALERT": LevelFatal,
}

func normalizeLevel(s string) Level {
	return levelNames[strings.ToUpper(strings.Trim(s, "[]()<>:|-"))]
}

// levelFromTokens looks for a level name among the first few words.
// A word in capitals counts with any alias ("ERR", "NOTICE", "SEVERE").
// In other letter cases only the main names count, because aliases such as
// "fine", "notice" or "alert" are ordinary words in free text.
func levelFromTokens(s string) Level {
	const maxTokens = 6
	for i, tok := range strings.Fields(s) {
		if i == maxTokens {
			break
		}
		word := strings.Trim(tok, "[]()<>:|-")
		l := levelNames[strings.ToUpper(word)]
		if l == LevelUnknown {
			continue
		}
		if word == strings.ToUpper(word) || isMainName(word) {
			return l
		}
	}
	return LevelUnknown
}

// isMainName reports whether word is a main level name in any letter case,
// such as "error", "Warning" or "debug".
func isMainName(word string) bool {
	switch strings.ToLower(word) {
	case "trace", "debug", "info", "warn", "warning", "error", "fatal":
		return true
	}
	return false
}
