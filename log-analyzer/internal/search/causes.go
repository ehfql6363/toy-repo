package search

import (
	"sort"
	"strings"
	"time"
	"unicode"
)

// CauseLookback is how far before the searched window Causes looks.
const CauseLookback = 30 * time.Minute

// Cause is an entry that may explain an incident, with why it was picked.
type Cause struct {
	Hit
	Reason string // Korean, for the UI
	score  int
}

// changeWords mark lines that report a change someone or something made.
// The real cause of an incident is often one such INFO line.
var changeWords = []struct{ word, reason string }{
	{"설정", "설정 변경"}, {"config", "설정 변경"}, {"reload", "설정 변경"}, {"리로드", "설정 변경"},
	{"변경", "변경"}, {"changed", "변경"}, {"updated", "변경"}, {"->", "변경"},
	{"deploy", "배포"}, {"배포", "배포"}, {"release", "배포"}, {"version", "배포"}, {"버전", "배포"},
	{"restart", "재시작"}, {"재시작", "재시작"}, {"rollback", "롤백"}, {"롤백", "롤백"},
	{"alter table", "DDL"}, {"drop ", "DDL"}, {"truncate", "DDL"}, {"ddl", "DDL"}, {"migration", "DDL"},
	{"policy", "정책 변경"}, {"정책", "정책 변경"}, {"disabled", "정책 변경"},
	{"수동", "수동 작업"}, {"manual", "수동 작업"}, {"requestedby", "수동 작업"}, {"by=", "수동 작업"}, {" by ", "수동 작업"},
	{"등록", "등록/삭제"}, {"삭제", "등록/삭제"},
	{"점검", "점검/전환"}, {"maintenance", "점검/전환"}, {"failover", "점검/전환"}, {"전환", "점검/전환"},
}

// Causes returns up to limit entries from [from-CauseLookback, to] that
// are rare there, best first. A message counts as rare when its template
// (digits and key=value values blanked) occurs at most twice in the window:
// routine traffic and repeated noise share a template, a one-off change
// does not. Lines naming a change score higher. Levels are ignored on
// purpose: legacy code logs the real cause at INFO.
func Causes(sources []Source, from, to time.Time, limit int) []Cause {
	from = from.Add(-CauseLookback)
	var inWindow []Hit
	var templates []string
	counts := map[string]int{}
	for _, src := range sources {
		for i := range src.Entries {
			e := &src.Entries[i]
			if e.SortKey.IsZero() || e.SortKey.Before(from) || e.SortKey.After(to) {
				continue
			}
			t := template(e.Message)
			inWindow = append(inWindow, Hit{SourceID: src.ID, SourceName: src.Name, Entry: e})
			templates = append(templates, t)
			counts[t]++
		}
	}

	var out []Cause
	for i, h := range inWindow {
		if counts[templates[i]] > 2 {
			continue
		}
		c := Cause{Hit: h, Reason: "드문 메시지", score: 1}
		lower := strings.ToLower(firstLine(h.Entry.Message))
		var reasons []string
		for _, w := range changeWords {
			// "변경" adds nothing next to "설정 변경".
			if strings.Contains(lower, w.word) && !strings.Contains(strings.Join(reasons, ","), w.reason) {
				reasons = append(reasons, w.reason)
				c.score += 3
			}
		}
		if reasons != nil {
			c.Reason = strings.Join(reasons, ", ")
		}
		out = append(out, c)
	}
	// Best score first; among equals, the latest, which is nearest the incident.
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].score != out[j].score {
			return out[i].score > out[j].score
		}
		return out[i].Entry.SortKey.After(out[j].Entry.SortKey)
	})
	return out[:min(limit, len(out))]
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// template blanks what varies between lines of the same kind: digits,
// the value after "=" (all of it when bracketed), and quoted text. "user=42 took 5ms" and
// "user=7 took 12ms" give the same template. Only the first line counts,
// so stack traces of the same error match.
func template(msg string) string {
	var b strings.Builder
	inValue, inQuote := false, false
	var closer rune // set while skipping a bracketed value such as params=[a, b]
	for _, r := range firstLine(msg) {
		switch {
		case closer != 0:
			if r == closer {
				closer = 0
			}
			continue
		case inValue && b.String()[b.Len()-1] == '*' && strings.ContainsRune("[{(", r):
			closer = map[rune]rune{'[': ']', '{': '}', '(': ')'}[r]
			inValue = false
			continue
		case inQuote:
			inQuote = r != '"'
			continue
		case r == '"':
			inQuote = true
			b.WriteString(`"*"`)
			continue
		case inValue:
			if !strings.ContainsRune(" ,;}])&", r) {
				continue
			}
			inValue = false
		case r == '=':
			inValue = true
			b.WriteString("=*")
			continue
		case unicode.IsDigit(r):
			if s := b.String(); s == "" || s[len(s)-1] != '0' {
				b.WriteByte('0')
			}
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
