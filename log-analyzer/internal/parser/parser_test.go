package parser

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

var kst = time.FixedZone("KST", 9*3600)

func TestParseLine(t *testing.T) {
	tests := []struct {
		name   string
		line   string
		time   time.Time // zero means no timestamp expected
		level  Level
		format string
		msg    string
	}{
		{
			name: "app space separated", line: "2026-12-10 06:10:38 ERROR [main] db down",
			time: time.Date(2026, 12, 10, 6, 10, 38, 0, kst), level: LevelError, format: FormatApp, msg: "ERROR [main] db down",
		},
		{
			name: "app comma millis (log4j)", line: "2026-12-10 06:10:38,123 WARN  slow query",
			time: time.Date(2026, 12, 10, 6, 10, 38, 123e6, kst), level: LevelWarn, format: FormatApp, msg: "WARN  slow query",
		},
		{
			name: "app ISO with Z", line: "2026-12-10T06:10:38.5Z [info] started",
			time: time.Date(2026, 12, 10, 6, 10, 38, 5e8, time.UTC), level: LevelInfo, format: FormatApp, msg: "[info] started",
		},
		{
			name: "app zone without colon", line: "2026-12-10 06:10:38 +0000 DEBUG x",
			time: time.Date(2026, 12, 10, 6, 10, 38, 0, time.UTC), level: LevelDebug, format: FormatApp, msg: "DEBUG x",
		},
		{
			name: "app bracketed time, level after thread", line: "[2026-12-10 06:10:38] [worker-1] FATAL out of memory",
			time: time.Date(2026, 12, 10, 6, 10, 38, 0, kst), level: LevelFatal, format: FormatApp, msg: "[worker-1] FATAL out of memory",
		},
		{
			name: "app level alias in capitals", line: "2026-12-10 06:10:38 ERR boom",
			time: time.Date(2026, 12, 10, 6, 10, 38, 0, kst), level: LevelError, format: FormatApp, msg: "ERR boom",
		},
		{
			name: "app no level", line: "2026-12-10 06:10:38 hello",
			time: time.Date(2026, 12, 10, 6, 10, 38, 0, kst), level: LevelUnknown, format: FormatApp, msg: "hello",
		},
		{
			name: "access 200", line: `127.0.0.1 - - [10/Dec/2026:06:10:38 +0000] "GET / HTTP/1.1" 200 612 "-" "curl/8.0"`,
			time: time.Date(2026, 12, 10, 6, 10, 38, 0, time.UTC), level: LevelInfo, format: FormatAccess,
			msg: `127.0.0.1 - - [10/Dec/2026:06:10:38 +0000] "GET / HTTP/1.1" 200 612 "-" "curl/8.0"`,
		},
		{
			name: "access 404 is warn", line: `10.0.0.1 - bob [10/Dec/2026:06:10:38 +0900] "GET /x HTTP/1.1" 404 0`,
			time: time.Date(2026, 12, 10, 6, 10, 38, 0, kst), level: LevelWarn, format: FormatAccess,
			msg: `10.0.0.1 - bob [10/Dec/2026:06:10:38 +0900] "GET /x HTTP/1.1" 404 0`,
		},
		{
			name: "access 503 is error", line: `10.0.0.1 - - [10/Dec/2026:06:10:38 +0000] "POST /api HTTP/1.1" 503 -`,
			time: time.Date(2026, 12, 10, 6, 10, 38, 0, time.UTC), level: LevelError, format: FormatAccess,
			msg: `10.0.0.1 - - [10/Dec/2026:06:10:38 +0000] "POST /api HTTP/1.1" 503 -`,
		},
		{
			name: "json with extra fields", line: `{"time":"2026-12-10T06:10:38Z","level":"warn","msg":"retry","attempt":3,"host":"a"}`,
			time: time.Date(2026, 12, 10, 6, 10, 38, 0, time.UTC), level: LevelWarn, format: FormatJSON, msg: "retry attempt=3 host=a",
		},
		{
			name: "json pino numeric level and epoch millis", line: `{"level":50,"time":1796883038000,"msg":"failed"}`,
			time: time.UnixMilli(1796883038000), level: LevelError, format: FormatJSON, msg: "failed",
		},
		{
			name: "json epoch seconds with fraction", line: `{"ts":1796883038.25,"msg":"s"}`,
			time: time.Unix(1796883038, 25e7), format: FormatJSON, msg: "s",
		},
		{
			name: "json epoch microseconds", line: `{"ts":1796883038000000,"msg":"us"}`,
			time: time.UnixMicro(1796883038000000), format: FormatJSON, msg: "us",
		},
		{
			name: "json epoch nanoseconds", line: `{"ts":1796883038000000000,"msg":"ns"}`,
			time: time.Unix(0, 1796883038000000000), format: FormatJSON, msg: "ns",
		},
		{
			name: "json epoch out of range is ignored", line: `{"ts":1e20,"msg":"big"}`,
			format: FormatJSON, msg: "big ts=100000000000000000000",
		},
		{
			name: "json without msg keeps raw line", line: `{"severity":"ERROR","event":"x"}`,
			level: LevelError, format: FormatJSON, msg: `{"severity":"ERROR","event":"x"}`,
		},
		{
			name: "invalid json falls back to plain", line: `{not json ERROR`,
			level: LevelError, format: FormatPlain, msg: `{not json ERROR`,
		},
		{
			name: "plain with level word", line: "Error: connection refused",
			level: LevelError, format: FormatPlain, msg: "Error: connection refused",
		},
		{
			name: "plain English alias word is not a level", line: "everything is fine",
			level: LevelUnknown, format: FormatPlain, msg: "everything is fine",
		},
		{
			name: "plain alias in capitals is a level", line: "SEVERE: disk full",
			level: LevelError, format: FormatPlain, msg: "SEVERE: disk full",
		},
		{
			name: "invalid date is plain", line: "2026-13-45 99:99:99 ERROR x",
			level: LevelError, format: FormatPlain, msg: "2026-13-45 99:99:99 ERROR x",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := parseLine(tt.line, kst)
			if !e.Time.Equal(tt.time) {
				t.Errorf("time = %v, want %v", e.Time, tt.time)
			}
			if e.Level != tt.level {
				t.Errorf("level = %q, want %q", e.Level, tt.level)
			}
			if e.Format != tt.format {
				t.Errorf("format = %q, want %q", e.Format, tt.format)
			}
			if e.Message != tt.msg {
				t.Errorf("message = %q, want %q", e.Message, tt.msg)
			}
		})
	}
}

func TestParseMultiline(t *testing.T) {
	input := "\uFEFF2026-12-10 06:10:38 ERROR request failed\r\n" +
		"java.lang.IllegalStateException: boom\n" +
		"\tat com.example.A.run(A.java:10)\n" +
		"Caused by: java.io.IOException\n" +
		"  ... 3 more\n" +
		"\n" +
		"2026-12-10 06:10:39 INFO next\n" +
		"no timestamp here\n"
	entries, lines, err := Parser{Loc: kst}.Parse(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if lines != 8 {
		t.Errorf("lines = %d, want 8", lines)
	}
	if len(entries) != 4 {
		t.Fatalf("got %d entries, want 4: %+v", len(entries), entries)
	}

	// The exception line has no leading space, so it is its own plain entry;
	// the indented and "Caused by" lines merge into it.
	if got := entries[0].Message; got != "ERROR request failed" {
		t.Errorf("entry 0 message = %q", got)
	}
	wantTrace := "java.lang.IllegalStateException: boom\n\tat com.example.A.run(A.java:10)\nCaused by: java.io.IOException\n  ... 3 more"
	if got := entries[1].Message; got != wantTrace {
		t.Errorf("entry 1 message = %q, want %q", got, wantTrace)
	}
	if entries[1].Line != 2 || entries[2].Line != 7 || entries[3].Line != 8 {
		t.Errorf("line numbers = %d, %d, %d", entries[1].Line, entries[2].Line, entries[3].Line)
	}

	// Entries without a timestamp sort with the last timestamp above them.
	if !entries[1].Time.IsZero() || !entries[1].SortKey.Equal(entries[0].Time) {
		t.Errorf("entry 1 time/sortkey = %v / %v", entries[1].Time, entries[1].SortKey)
	}
	if !entries[3].SortKey.Equal(entries[2].Time) {
		t.Errorf("entry 3 sortkey = %v, want %v", entries[3].SortKey, entries[2].Time)
	}
}

func TestParseJavaFrameVersusProse(t *testing.T) {
	input := "2026-12-10 06:10:38 ERROR x\n" +
		"at com.example.A.run(A.java:10)\n" +
		"at least one worker failed\n"
	entries, _, err := Parser{Loc: kst}.Parse(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[1].Message != "at least one worker failed" {
		t.Fatalf("entries = %+v", entries)
	}
}

func TestParseBackfillsLeadingSortKeys(t *testing.T) {
	input := "banner\nstarting\n2026-12-10 06:10:38 INFO up\nplain\n"
	entries, _, err := Parser{Loc: kst}.Parse(strings.NewReader(input))
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(2026, 12, 10, 6, 10, 38, 0, kst)
	for i, e := range entries {
		if !e.SortKey.Equal(first) {
			t.Errorf("entry %d sortkey = %v, want %v", i, e.SortKey, first)
		}
	}

	entries, _, _ = Parser{Loc: kst}.Parse(strings.NewReader("a\nb\n"))
	for i, e := range entries {
		if !e.SortKey.IsZero() {
			t.Errorf("untimed file: entry %d sortkey = %v, want zero", i, e.SortKey)
		}
	}
}

func TestParseLeadingContinuationIsOwnEntry(t *testing.T) {
	entries, _, err := Parser{Loc: kst}.Parse(strings.NewReader("  indented first\nnext\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Message != "  indented first" {
		t.Fatalf("entries = %+v", entries)
	}
}

func TestParseTooLongLine(t *testing.T) {
	input := "ok\n" + strings.Repeat("x", MaxLineBytes+1) + "\n"
	_, _, err := Parser{}.Parse(strings.NewReader(input))
	if err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("err = %v, want a line-2 length error", err)
	}
}

func FuzzParse(f *testing.F) {
	f.Add("2026-12-10 06:10:38 ERROR x\n\tat y\n")
	f.Add(`{"time":1e300,"level":-1,"msg":5}`)
	f.Add(`1.2.3.4 - - [10/Dec/2026:06:10:38 +0000] "GET / HTTP/1.1" 200 1`)
	f.Add("[2026-12-10T06:10:38.123456789+09:00]")
	f.Add("\r\n\uFEFF \t")
	f.Fuzz(func(t *testing.T, data string) {
		entries, lines, err := Parser{Loc: kst}.Parse(strings.NewReader(data))
		if err != nil {
			return
		}
		prev := 0
		for _, e := range entries {
			if e.Line <= prev || e.Line > lines {
				t.Fatalf("line %d out of order or range (prev %d, lines %d)", e.Line, prev, lines)
			}
			prev = e.Line
			if !e.Time.IsZero() && !e.SortKey.Equal(e.Time) {
				t.Fatalf("sortkey %v differs from time %v", e.SortKey, e.Time)
			}
		}
	})
}

func BenchmarkParse(b *testing.B) {
	var sb strings.Builder
	for i := 0; i < 100000; i++ {
		switch i % 4 {
		case 0:
			fmt.Fprintf(&sb, "2026-12-10 06:%02d:%02d,123 INFO [main] request %d handled in 12ms\n", i/60%60, i%60, i)
		case 1:
			fmt.Fprintf(&sb, "127.0.0.1 - - [10/Dec/2026:06:10:38 +0000] \"GET /item/%d HTTP/1.1\" 200 512 \"-\" \"curl\"\n", i)
		case 2:
			fmt.Fprintf(&sb, "{\"time\":\"2026-12-10T06:10:38Z\",\"level\":\"error\",\"msg\":\"failed %d\",\"code\":500}\n", i)
		default:
			sb.WriteString("\tat com.example.Service.call(Service.java:42)\n")
		}
	}
	data := sb.String()
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := (Parser{Loc: time.UTC}).Parse(strings.NewReader(data)); err != nil {
			b.Fatal(err)
		}
	}
}
