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
	"fmt"
	"io"
	"math"
	"regexp"
	"sort"
	"strconv"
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
	SortKey time.Time // Time, or else the last timestamp seen above it in the same file
	Level   Level
	Format  string
	Message string // text shown and searched; continuation lines joined by "\n"
}

// Parser parses log text. Timestamps without a zone are read in Loc.
type Parser struct {
	Loc *time.Location
}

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
		if len(entries) > 0 && isContinuation(line) {
			cont = append(cont, line)
			continue
		}
		flush()

		e := parseLine(line, loc)
		e.Line = lineNo
		if !e.Time.IsZero() {
			lastTime = e.Time
		}
		e.SortKey = lastTime
		entries = append(entries, e)
	}
	flush()
	if err := sc.Err(); err != nil {
		if err == bufio.ErrTooLong {
			return entries, lineNo, fmt.Errorf("line %d is longer than %d bytes", lineNo+1, MaxLineBytes)
		}
		return entries, lineNo, err
	}
	return entries, lineNo, nil
}

// isContinuation reports whether line belongs to the entry above it.
func isContinuation(line string) bool {
	switch line[0] {
	case ' ', '\t':
		return true
	}
	return strings.HasPrefix(line, "Caused by:") || strings.HasPrefix(line, "at ")
}

func parseLine(line string, loc *time.Location) Entry {
	if line[0] == '{' {
		if e, ok := parseJSON(line, loc); ok {
			return e
		}
	}
	// Cheap first-byte checks keep most lines away from the regexes.
	if c := line[0]; c == '[' || (c >= '0' && c <= '9') {
		if e, ok := parseApp(line, loc); ok {
			return e
		}
	}
	if line[0] != '[' && strings.Contains(line, " [") {
		if e, ok := parseAccess(line); ok {
			return e
		}
	}
	return Entry{Format: FormatPlain, Level: levelFromTokens(line), Message: line}
}

// appRe matches "2026-12-10 06:10:38", "2026-12-10T06:10:38.123Z",
// "2026-12-10 06:10:38,123 +0900" and similar at the start of a line,
// optionally inside square brackets.
var appRe = regexp.MustCompile(`^\[?(\d{4}-\d{2}-\d{2})[ T](\d{2}:\d{2}:\d{2})([.,]\d{1,9})?\s?(Z|[+-]\d{2}:?\d{2})?\]?(?:\s+|$)`)

func parseApp(line string, loc *time.Location) (Entry, bool) {
	m := appRe.FindStringSubmatch(line)
	if m == nil {
		return Entry{}, false
	}
	t, ok := buildTime(m[1], m[2], m[3], m[4], loc)
	if !ok {
		return Entry{}, false
	}
	rest := line[len(m[0]):]
	return Entry{Time: t, Level: levelFromTokens(rest), Format: FormatApp, Message: rest}, true
}

func buildTime(date, clock, frac, zone string, loc *time.Location) (time.Time, bool) {
	s := date + "T" + clock
	if frac != "" {
		s += "." + frac[1:]
	}
	if zone == "" {
		t, err := time.ParseInLocation("2006-01-02T15:04:05", s, loc)
		return t, err == nil
	}
	if zone != "Z" && len(zone) == 5 { // +0900 -> +09:00
		zone = zone[:3] + ":" + zone[3:]
	}
	t, err := time.Parse("2006-01-02T15:04:05Z07:00", s+zone)
	return t, err == nil
}

// accessRe matches the Nginx/Apache common and combined log formats.
var accessRe = regexp.MustCompile(`^(\S+) \S+ \S+ \[([^\]]+)\] "([^"]*)" (\d{3}) (\S+)`)

func parseAccess(line string) (Entry, bool) {
	m := accessRe.FindStringSubmatch(line)
	if m == nil {
		return Entry{}, false
	}
	t, err := time.Parse("02/Jan/2006:15:04:05 -0700", m[2])
	if err != nil {
		return Entry{}, false
	}
	status, _ := strconv.Atoi(m[4])
	level := LevelInfo
	switch {
	case status >= 500:
		level = LevelError
	case status >= 400:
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
		if m := appRe.FindStringSubmatch(x); m != nil && len(m[0]) == len(strings.TrimSpace(x)) {
			return buildTime(m[1], m[2], m[3], m[4], loc)
		}
		t, err := time.Parse(time.RFC3339Nano, x)
		return t, err == nil
	case float64:
		if x <= 0 || math.IsInf(x, 0) || math.IsNaN(x) {
			return time.Time{}, false
		}
		if x > 1e12 { // milliseconds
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
