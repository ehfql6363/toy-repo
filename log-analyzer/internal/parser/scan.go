package parser

import "time"

// Hand-written scanners for the timestamp and access-log formats.
// They replace regexes on the hot path: each line is checked with a few
// byte comparisons instead of a regex engine run. scan_test.go fuzzes them
// against the equivalent regexes to keep the behaviour identical.

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// isSpace matches regexp's \s: [\t\n\f\r ].
func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r'
}

// num reads n ASCII digits at s[i:].
func num(s string, i, n int) (int, bool) {
	if i < 0 || i+n > len(s) {
		return 0, false
	}
	v := 0
	for _, c := range []byte(s[i : i+n]) {
		if !isDigit(c) {
			return 0, false
		}
		v = v*10 + int(c-'0')
	}
	return v, true
}

func byteAt(s string, i int, c byte) bool { return i < len(s) && s[i] == c }

// stamp holds the text groups of an application timestamp.
type stamp struct {
	date, clock, frac, zone string // frac keeps its leading '.' or ','
}

// scanAppStamp matches what this regex matches, from the start of s:
//
//	^\[?(\d{4}-\d{2}-\d{2})[ T](\d{2}:\d{2}:\d{2})([.,]\d{1,9})?\s?(Z|[+-]\d{2}:?\d{2})?\]?(?:\s+|$)
//
// It returns the groups and the length of the match.
func scanAppStamp(s string) (stamp, int, bool) {
	var st stamp
	i := 0
	if byteAt(s, i, '[') {
		i++
	}
	if _, ok := num(s, i, 4); !ok || !byteAt(s, i+4, '-') {
		return st, 0, false
	}
	if _, ok := num(s, i+5, 2); !ok || !byteAt(s, i+7, '-') {
		return st, 0, false
	}
	if _, ok := num(s, i+8, 2); !ok {
		return st, 0, false
	}
	st.date = s[i : i+10]
	i += 10
	if i >= len(s) || (s[i] != ' ' && s[i] != 'T') {
		return st, 0, false
	}
	i++
	for k := 0; k < 3; k++ {
		if _, ok := num(s, i+3*k, 2); !ok {
			return st, 0, false
		}
		if k < 2 && !byteAt(s, i+3*k+2, ':') {
			return st, 0, false
		}
	}
	st.clock = s[i : i+8]
	i += 8

	if i+1 < len(s) && (s[i] == '.' || s[i] == ',') && isDigit(s[i+1]) {
		j := i + 1
		for j < len(s) && j-i-1 < 9 && isDigit(s[j]) {
			j++
		}
		st.frac = s[i:j]
		i = j
	}

	// The regex prefers, in order: a space and a zone, a space alone,
	// a zone alone, neither. Try the same order and keep the first fit.
	if i < len(s) && isSpace(s[i]) {
		if z := zoneLen(s, i+1); z > 0 {
			if n, ok := scanTail(s, i+1+z); ok {
				st.zone = s[i+1 : i+1+z]
				return st, n, true
			}
		}
		if n, ok := scanTail(s, i+1); ok {
			return st, n, true
		}
	}
	if z := zoneLen(s, i); z > 0 {
		if n, ok := scanTail(s, i+z); ok {
			st.zone = s[i : i+z]
			return st, n, true
		}
	}
	if n, ok := scanTail(s, i); ok {
		return st, n, true
	}
	return st, 0, false
}

// zoneLen returns the length of Z|[+-]\d{2}:?\d{2} at s[i:], or 0.
func zoneLen(s string, i int) int {
	if i >= len(s) {
		return 0
	}
	if s[i] == 'Z' {
		return 1
	}
	if s[i] != '+' && s[i] != '-' {
		return 0
	}
	if _, ok := num(s, i+1, 2); !ok {
		return 0
	}
	if byteAt(s, i+3, ':') {
		if _, ok := num(s, i+4, 2); ok {
			return 6
		}
	}
	if _, ok := num(s, i+3, 2); ok {
		return 5
	}
	return 0
}

// scanTail matches \]?(?:\s+|$) at s[i:], preferring to take the ']'.
func scanTail(s string, i int) (int, bool) {
	if byteAt(s, i, ']') {
		if n, ok := scanSpaces(s, i+1); ok {
			return n, true
		}
	}
	return scanSpaces(s, i)
}

// scanSpaces matches (?:\s+|$) at s[i:].
func scanSpaces(s string, i int) (int, bool) {
	if i == len(s) {
		return i, true
	}
	if !isSpace(s[i]) {
		return 0, false
	}
	for i < len(s) && isSpace(s[i]) {
		i++
	}
	return i, true
}

// buildTime turns stamp groups into a time, with the range checks that
// time.Parse applies. A stamp without a zone is read in loc.
func buildTime(st stamp, loc *time.Location) (time.Time, bool) {
	year, _ := num(st.date, 0, 4)
	month, _ := num(st.date, 5, 2)
	day, _ := num(st.date, 8, 2)
	hour, _ := num(st.clock, 0, 2)
	minute, _ := num(st.clock, 3, 2)
	sec, _ := num(st.clock, 6, 2)
	if month < 1 || month > 12 || day < 1 || day > daysIn(month, year) ||
		hour >= 24 || minute >= 60 || sec >= 60 {
		return time.Time{}, false
	}

	nsec := 0
	if st.frac != "" {
		digits := st.frac[1:]
		for k := 0; k < 9; k++ {
			nsec *= 10
			if k < len(digits) {
				nsec += int(digits[k] - '0')
			}
		}
	}

	switch {
	case st.zone == "":
	case st.zone == "Z":
		loc = time.UTC
	default:
		zh, _ := num(st.zone, 1, 2)
		mi := 3
		if len(st.zone) == 6 {
			mi = 4
		}
		zm, _ := num(st.zone, mi, 2)
		if zh > 24 || zm > 60 {
			return time.Time{}, false
		}
		offset := zh*3600 + zm*60
		if st.zone[0] == '-' {
			offset = -offset
		}
		loc = fixedZone(offset)
	}
	return time.Date(year, time.Month(month), day, hour, minute, sec, nsec, loc), true
}

func daysIn(month, year int) int {
	return time.Date(year, time.Month(month)+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// fixedZone returns the zone for an offset. It returns time.UTC for zero
// offset, the way time.Parse does for "+00:00".
func fixedZone(offset int) *time.Location {
	if offset == 0 {
		return time.UTC
	}
	return time.FixedZone("", offset)
}

// accessFields holds the parts of an access-log line that the parser uses.
type accessFields struct {
	stamp  string // inside the brackets
	status int
}

// scanAccess matches what this regex matches, from the start of s:
//
//	^(\S+) \S+ \S+ \[([^\]]+)\] "([^"]*)" (\d{3}) (\S+)
func scanAccess(s string) (accessFields, bool) {
	var f accessFields
	i := 0
	for k := 0; k < 3; k++ { // client, ident, user
		start := i
		for i < len(s) && !isSpace(s[i]) {
			i++
		}
		if i == start || !byteAt(s, i, ' ') {
			return f, false
		}
		i++
	}
	if !byteAt(s, i, '[') {
		return f, false
	}
	i++
	start := i
	for i < len(s) && s[i] != ']' {
		i++
	}
	if i == start || i == len(s) {
		return f, false
	}
	f.stamp = s[start:i]
	i++
	if !byteAt(s, i, ' ') || !byteAt(s, i+1, '"') {
		return f, false
	}
	i += 2
	for i < len(s) && s[i] != '"' {
		i++
	}
	if i == len(s) || !byteAt(s, i+1, ' ') {
		return f, false
	}
	i += 2
	status, ok := num(s, i, 3)
	if !ok || !byteAt(s, i+3, ' ') || i+4 >= len(s) || isSpace(s[i+4]) {
		return f, false
	}
	f.status = status
	return f, true
}

var monthNames = map[string]time.Month{
	"Jan": 1, "Feb": 2, "Mar": 3, "Apr": 4, "May": 5, "Jun": 6,
	"Jul": 7, "Aug": 8, "Sep": 9, "Oct": 10, "Nov": 11, "Dec": 12,
}

// monthKey title-cases an ASCII month abbreviation, since time.Parse
// accepts month names in any letter case.
func monthKey(m string) string {
	b := []byte(m)
	for i, c := range b {
		if i == 0 && c >= 'a' && c <= 'z' {
			b[i] = c - 32
		} else if i > 0 && c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

// parseAccessTime parses "02/Jan/2006:15:04:05 -0700" with the range
// checks of time.Parse.
func parseAccessTime(s string) (time.Time, bool) {
	if len(s) != 26 || s[2] != '/' || s[6] != '/' || s[11] != ':' || s[14] != ':' || s[17] != ':' ||
		s[20] != ' ' || (s[21] != '+' && s[21] != '-') {
		return time.Time{}, false
	}
	day, ok1 := num(s, 0, 2)
	month, ok2 := monthNames[monthKey(s[3:6])]
	year, ok3 := num(s, 7, 4)
	hour, ok4 := num(s, 12, 2)
	minute, ok5 := num(s, 15, 2)
	sec, ok6 := num(s, 18, 2)
	zh, ok7 := num(s, 22, 2)
	zm, ok8 := num(s, 24, 2)
	if !(ok1 && ok2 && ok3 && ok4 && ok5 && ok6 && ok7 && ok8) {
		return time.Time{}, false
	}
	if day < 1 || day > daysIn(int(month), year) || hour >= 24 || minute >= 60 || sec >= 60 || zh > 24 || zm > 60 {
		return time.Time{}, false
	}
	offset := zh*3600 + zm*60
	if s[21] == '-' {
		offset = -offset
	}
	return time.Date(year, month, day, hour, minute, sec, 0, fixedZone(offset)), true
}
