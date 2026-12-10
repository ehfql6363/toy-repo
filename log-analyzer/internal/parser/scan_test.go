package parser

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The regexes the scanners replace. They are the reference: the scanners
// must accept exactly the same lines and return the same groups.
var (
	appRe    = regexp.MustCompile(`^\[?(\d{4}-\d{2}-\d{2})[ T](\d{2}:\d{2}:\d{2})([.,]\d{1,9})?\s?(Z|[+-]\d{2}:?\d{2})?\]?(?:\s+|$)`)
	accessRe = regexp.MustCompile(`^(\S+) \S+ \S+ \[([^\]]+)\] "([^"]*)" (\d{3}) (\S+)`)
)

// refBuildTime is the time.Parse based version of buildTime.
func refBuildTime(st stamp, loc *time.Location) (time.Time, bool) {
	s := st.date + "T" + st.clock
	if st.frac != "" {
		s += "." + st.frac[1:]
	}
	if st.zone == "" {
		t, err := time.ParseInLocation("2006-01-02T15:04:05", s, loc)
		return t, err == nil
	}
	zone := st.zone
	if zone != "Z" && len(zone) == 5 {
		zone = zone[:3] + ":" + zone[3:]
	}
	t, err := time.Parse("2006-01-02T15:04:05Z07:00", s+zone)
	return t, err == nil
}

func checkAppStamp(t *testing.T, line string) {
	t.Helper()
	m := appRe.FindStringSubmatch(line)
	st, n, ok := scanAppStamp(line)
	if (m != nil) != ok {
		t.Fatalf("%q: regex match %v, scanner %v", line, m != nil, ok)
	}
	if !ok {
		return
	}
	got := []string{line[:n], st.date, st.clock, st.frac, st.zone}
	for i, want := range m {
		if got[i] != want {
			t.Fatalf("%q: group %d = %q, regex %q", line, i, got[i], want)
		}
	}
	t1, ok1 := buildTime(st, kst)
	t2, ok2 := refBuildTime(st, kst)
	if ok1 != ok2 || !t1.Equal(t2) {
		t.Fatalf("%q: buildTime = %v %v, time.Parse = %v %v", line, t1, ok1, t2, ok2)
	}
}

func checkAccess(t *testing.T, line string) {
	t.Helper()
	m := accessRe.FindStringSubmatch(line)
	f, ok := scanAccess(line)
	if (m != nil) != ok {
		t.Fatalf("%q: regex match %v, scanner %v", line, m != nil, ok)
	}
	if !ok {
		return
	}
	if status, _ := strconv.Atoi(m[4]); f.stamp != m[2] || f.status != status {
		t.Fatalf("%q: scanner %+v, regex stamp %q status %q", line, f, m[2], m[4])
	}
	t1, ok1 := parseAccessTime(f.stamp)
	t2, err := time.Parse("02/Jan/2006:15:04:05 -0700", f.stamp)
	// time.Parse also takes a one-digit hour; the scanner wants the fixed
	// 26-byte form that servers write. Otherwise they must agree.
	if ok1 && (err != nil || !t1.Equal(t2)) {
		t.Fatalf("%q: parseAccessTime = %v, time.Parse = %v %v", f.stamp, t1, t2, err)
	}
	if !ok1 && err == nil && len(f.stamp) == 26 {
		t.Fatalf("%q: parseAccessTime rejected what time.Parse accepts", f.stamp)
	}
}

var stampSeeds = []string{
	"2026-12-10 06:10:38 ERROR x",
	"2026-12-10T06:10:38.5Z [info]",
	"2026-12-10 06:10:38,123 +0900 DEBUG",
	"2026-12-10 06:10:38 +09:00",
	"[2026-12-10 06:10:38] x",
	"[2026-12-10 06:10:38 ]x",
	"2026-12-10 06:10:38 +0900x",
	"2026-12-10 06:10:38Zx",
	"2026-12-10 06:10:38.1234567890 x",
	"2026-12-10 06:10:38.",
	"2026-12-10 06:10:38\t\tx",
	"2026-12-10 06:10:38",
	"2026-02-30 06:10:38 bad day",
	"2026-12-10 24:00:00 bad hour",
	"2026-12-10 06:10:38 +25:00 bad zone",
	"2026-12-10 06:10:38 -24:60 edge zone",
	"2026-12-10 6:10:38",
	"2026/12/10 06:10:38",
}

var accessSeeds = []string{
	`127.0.0.1 - - [10/Dec/2026:06:10:38 +0000] "GET / HTTP/1.1" 200 612 "-" "curl/8.0"`,
	`10.0.0.1 - bob [10/dec/2026:06:10:38 +0900] "GET /x HTTP/1.1" 404 0`,
	`1.2.3.4 - - [31/Feb/2026:06:10:38 +0000] "GET / HTTP/1.1" 200 1`,
	`1.2.3.4 - - [10/Dec/2026:6:10:38 +0000] "GET / HTTP/1.1" 200 1`,
	`1.2.3.4 - - [] "GET / HTTP/1.1" 200 1`,
	`1.2.3.4 - - [x] "" 200 1`,
	`1.2.3.4 - - [x] "" 2000 1`,
	`1.2.3.4 - - [x] "" 200  1`,
	`1.2.3.4  - - [x] "" 200 1`,
	"1.2.3.4\t- - [x] \"\" 200 1",
}

func TestScannersMatchRegexes(t *testing.T) {
	for _, s := range stampSeeds {
		checkAppStamp(t, s)
	}
	for _, s := range accessSeeds {
		checkAccess(t, s)
	}
}

func FuzzScanAppStamp(f *testing.F) {
	for _, s := range stampSeeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) { checkAppStamp(t, s) })
}

func FuzzScanAccess(f *testing.F) {
	for _, s := range accessSeeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if strings.ContainsRune(s, '\n') { // lines never contain newlines
			return
		}
		checkAccess(t, s)
	})
}
