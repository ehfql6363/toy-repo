package ai

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Small models get dates and hours wrong often (a 3B model put "9시쯤" at
// 07:40), so the time window is read from the question with these rules
// when they apply, and the model's guess is used only when they do not.

var (
	reAgo      = regexp.MustCompile(`(\d+|열두|열한|열|한|두|세|네|다섯|여섯|일곱|여덟|아홉)\s*(분|시간)\s*(전|째|동안)`)
	reMonthDay = regexp.MustCompile(`(\d{1,2})\s*월\s*(\d{1,2})\s*일`)
	reDaysAgo  = regexp.MustCompile(`(\d+\s*일|이틀|사흘|나흘)\s*전`)
	reWeekday  = regexp.MustCompile(`(지난\s*주\s*|지난\s*)?([월화수목금토일])요일`)
	reHHMM     = regexp.MustCompile(`\b(\d{1,2}):(\d{2})\b`)
	reRange    = regexp.MustCompile(`부터|에서|사이|까지|~`)
	// reClock also captures the syllable right after the match, so "시스템"
	// or "한 시간" can be told apart from a clock time.
	reClock  = regexp.MustCompile(`(\d{1,2}|열두|열한|열|한|두|세|네|다섯|여섯|일곱|여덟|아홉)\s*시(?:\s*(반|\d{1,2}\s*분(?:\s*전)?))?(\p{Hangul})?`)
	rePeriod = regexp.MustCompile(`오전|오후|아침|새벽|저녁|밤|낮`)
	// reTimeWords: a question without any of these names no time, so a time
	// from the model is made up. No bare 시 or 분: they are in 시스템, 분석.
	reTimeWords = regexp.MustCompile(`\d\s*(시|분|월|일)|\d[:/.-]\d|오전|오후|아침|새벽|저녁|밤|낮|점심|지난|요일|주말|어제|어젯|오늘|그제|그저께|방금|아까|정오|자정|이틀|사흘|나흘`)
)

// genericWords match nearly every failure line; the level filter already covers them.
var genericWords = map[string]bool{"error": true, "errors": true, "에러": true, "오류": true, "문제": true, "problem": true, "issue": true}

// clockEnds are the syllables that may follow "N시" in a time ("3시쯤",
// "3시에", "3시부터"). Any other syllable makes it a word: 시간, 시스템, 시작.
const clockEnds = "쯤경에부까께즈무정전이후사와랑은는도의"

var koreanHours = map[string]int{
	"한": 1, "두": 2, "세": 3, "네": 4, "다섯": 5, "여섯": 6,
	"일곱": 7, "여덟": 8, "아홉": 9, "열": 10, "열한": 11, "열두": 12,
}

// timeWindow returns the window a Korean question names, in now's
// location. ok is false when the question names no day or time it knows.
func timeWindow(q string, now time.Time) (from, to time.Time, ok bool) {
	cs := clocks(q)
	var span time.Duration // "20분 동안" said with a clock time: how long from it
	// "5분 전" right after "9시" is "9시 5분 전" (8:55): the clock rule reads it.
	if loc := reAgo.FindStringSubmatchIndex(q); loc != nil && !strings.HasSuffix(strings.TrimSpace(q[:loc[0]]), "시") {
		m := []string{q[loc[2]:loc[3]], q[loc[4]:loc[5]], q[loc[6]:loc[7]]}
		n, ok := koreanHours[m[0]]
		if !ok {
			n, _ = strconv.Atoi(m[0])
		}
		d := time.Minute
		if m[1] == "시간" {
			d = time.Hour
		}
		back := time.Duration(n) * d
		since := strings.HasPrefix(strings.TrimSpace(q[loc[1]:]), "부터")
		switch {
		case m[2] != "전" && len(cs) > 0: // "10시 50분부터 20분 동안"
			span = back
		case m[1] == "분" || m[2] != "전" || since: // "N분 전", "N시간째", "N시간 전부터": from then until now
			return now.Add(-back - 5*time.Minute), now, true
		default:
			at := now.Add(-back)
			end := at.Add(30 * time.Minute)
			if end.After(now) {
				end = now
			}
			return at.Add(-30 * time.Minute), end, true
		}
	}
	if span == 0 {
		switch {
		case strings.Contains(q, "방금"):
			return now.Add(-15 * time.Minute), now, true
		case strings.Contains(q, "아까"):
			return now.Add(-2 * time.Hour), now, true
		}
	}

	day, hasDay := dayOf(q, now)
	if !hasDay {
		day = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	}
	period := rePeriod.FindString(q)
	if len(cs) == 0 {
		if p, ok := periodHours[period]; ok { // "어젯밤에", "새벽에" with no hour
			return day.Add(time.Duration(p[0]) * time.Hour), day.Add(time.Duration(p[1])*time.Hour - time.Second), true
		}
		if !hasDay {
			return time.Time{}, time.Time{}, false
		}
		return day, day.Add(24*time.Hour - time.Second), true
	}

	at := cs[0].on(day, period)
	switch {
	case len(cs) > 1 && reRange.MatchString(q): // "1시부터 2시 사이"
		end := cs[1].on(day, period)
		if !end.After(at) { // "밤 11시부터 새벽 1시까지" crosses midnight
			end = end.Add(24 * time.Hour)
		}
		return at.Add(-5 * time.Minute), end.Add(5 * time.Minute), true
	case span > 0:
		return at.Add(-5 * time.Minute), at.Add(span + 5*time.Minute), true
	}
	pad := 30 * time.Minute
	if cs[0].exact {
		pad = 10 * time.Minute
	}
	return at.Add(-pad), at.Add(pad), true
}

// clock is a time of day said in a question, before the part of day is applied.
type clock struct {
	hour, minute int
	exact        bool // minutes were said
	fixed        bool // 정오, 자정: no part of day applies
	pos          int
}

func (c clock) on(day time.Time, period string) time.Time {
	h := c.hour
	if !c.fixed {
		h = to24(h, period)
	}
	return day.Add(time.Duration(h)*time.Hour + time.Duration(c.minute)*time.Minute)
}

// clocks returns the clock times in q, in the order they are said.
func clocks(q string) []clock {
	var out []clock
	for _, loc := range reClock.FindAllStringSubmatchIndex(q, -1) {
		get := func(i int) string {
			if loc[2*i] < 0 {
				return ""
			}
			return q[loc[2*i]:loc[2*i+1]]
		}
		hourWord, mins, next := get(1), get(2), get(3)
		if mins == "" && next != "" && !strings.Contains(clockEnds, next) {
			continue // 시간, 시스템, 시작
		}
		hour, ok := koreanHours[hourWord]
		if !ok {
			hour, _ = strconv.Atoi(hourWord)
		}
		c := clock{hour: hour, exact: mins != "", pos: loc[0]}
		if mins == "반" {
			c.minute = 30
		} else if c.exact {
			num, rest, _ := strings.Cut(mins, "분")
			c.minute, _ = strconv.Atoi(strings.TrimSpace(num))
			if strings.TrimSpace(rest) == "전" { // "9시 5분 전" is 8:55
				c.hour, c.minute = c.hour-1, 60-c.minute
			}
		}
		out = append(out, c)
	}
	for _, m := range reHHMM.FindAllStringSubmatchIndex(q, -1) {
		h, _ := strconv.Atoi(q[m[2]:m[3]])
		mi, _ := strconv.Atoi(q[m[4]:m[5]])
		out = append(out, clock{hour: h, minute: mi, exact: true, pos: m[0]})
	}
	for word, h := range map[string]int{"정오": 12, "자정": 24} {
		if i := strings.Index(q, word); i >= 0 {
			out = append(out, clock{hour: h, fixed: true, pos: i})
		}
	}
	out = slices.DeleteFunc(out, func(c clock) bool { return c.hour < 0 || c.hour > 24 || c.minute > 59 })
	slices.SortFunc(out, func(a, b clock) int { return a.pos - b.pos })
	return out
}

// periodHours is the window for a part of day said with no hour. No 낮:
// alone it is usually 낮다 ("응답률이 낮아요").
var periodHours = map[string][2]int{
	"새벽": {0, 6}, "아침": {6, 10}, "오전": {6, 12}, "오후": {12, 18}, "저녁": {18, 22}, "밤": {20, 24},
}

var weekdays = map[string]int{"일": 0, "월": 1, "화": 2, "수": 3, "목": 4, "금": 5, "토": 6}

// dayOf finds the day a question names, at midnight.
func dayOf(q string, now time.Time) (time.Time, bool) {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	if m := reMonthDay.FindStringSubmatch(q); m != nil {
		mo, _ := strconv.Atoi(m[1])
		d, _ := strconv.Atoi(m[2])
		if mo < 1 || mo > 12 || d < 1 || d > 31 {
			return time.Time{}, false
		}
		t := time.Date(now.Year(), time.Month(mo), d, 0, 0, 0, 0, now.Location())
		if t.After(today) { // "12월 30일" asked in January means last year
			t = t.AddDate(-1, 0, 0)
		}
		return t, true
	}
	if m := reDaysAgo.FindStringSubmatch(q); m != nil {
		n, ok := map[string]int{"이틀": 2, "사흘": 3, "나흘": 4}[m[1]]
		if !ok {
			n, _ = strconv.Atoi(strings.TrimSpace(strings.TrimSuffix(m[1], "일")))
		}
		return today.AddDate(0, 0, -n), true
	}
	if m := reWeekday.FindStringSubmatch(q); m != nil {
		wd, cur := weekdays[m[2]], int(today.Weekday())
		if strings.Contains(m[1], "주") { // 지난주 금요일: in the week (Mon-Sun) before this one
			monday := today.AddDate(0, 0, -((cur + 6) % 7))
			return monday.AddDate(0, 0, -7+(wd+6)%7), true
		}
		back := (cur - wd + 7) % 7 // the latest such day, today included
		if back == 0 && m[1] != "" {
			back = 7 // "지난 월요일" asked on a Monday
		}
		return today.AddDate(0, 0, -back), true
	}
	for _, w := range []struct {
		word string
		days int
	}{{"그저께", -2}, {"그제", -2}, {"어제", -1}, {"어젯", -1}, {"오늘", 0}} {
		if strings.Contains(q, w.word) {
			return today.AddDate(0, 0, w.days), true
		}
	}
	return time.Time{}, false
}

// to24 turns a spoken hour into 0-23 using the part of day said with it.
func to24(h int, period string) int {
	switch period {
	case "오전", "아침", "새벽":
		if h == 12 {
			return 0
		}
	case "오후", "저녁", "낮":
		if h < 12 {
			return h + 12
		}
	case "밤":
		switch {
		case h == 12:
			return 24 // midnight at the end of the day
		case h >= 6:
			return h + 12
		}
	}
	return h // no 오전/오후 or other part of day: read as 24-hour time, "3시" is 03:00
}
