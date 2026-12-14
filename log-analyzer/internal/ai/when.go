package ai

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Small models get dates and hours wrong often (a 3B model put "9시쯤" at
// 07:40), so the time window is read from the question with these rules
// when they apply, and the model's guess is used only when they do not.

var (
	reAgo      = regexp.MustCompile(`(\d+)\s*(분|시간)\s*전`)
	reMonthDay = regexp.MustCompile(`(\d{1,2})\s*월\s*(\d{1,2})\s*일`)
	reDaysAgo  = regexp.MustCompile(`(\d+)\s*일\s*전`)
	reClock    = regexp.MustCompile(`(\d{1,2}|열두|열한|열|한|두|세|네|다섯|여섯|일곱|여덟|아홉)\s*시(?:\s*(반|\d{1,2}\s*분))?`)
	rePeriod   = regexp.MustCompile(`오전|오후|아침|새벽|저녁|밤|낮`)
	// reTimeWords: a question without any of these names no time, so a time from the model is made up.
	reTimeWords = regexp.MustCompile(`\d|오전|오후|아침|새벽|저녁|밤|낮|점심|지난|요일|주말|시|분|어제|오늘|그제|그저께|방금|아까|전에`)
)

// genericWords match nearly every failure line; the level filter already covers them.
var genericWords = map[string]bool{"error": true, "errors": true, "에러": true, "오류": true, "문제": true, "problem": true, "issue": true}

var koreanHours = map[string]int{
	"한": 1, "두": 2, "세": 3, "네": 4, "다섯": 5, "여섯": 6,
	"일곱": 7, "여덟": 8, "아홉": 9, "열": 10, "열한": 11, "열두": 12,
}

// timeWindow returns the window a Korean question names, in now's
// location. ok is false when the question names no day or time it knows.
func timeWindow(q string, now time.Time) (from, to time.Time, ok bool) {
	if m := reAgo.FindStringSubmatch(q); m != nil {
		n, _ := strconv.Atoi(m[1])
		if m[2] == "분" {
			return now.Add(-time.Duration(n+5) * time.Minute), now, true
		}
		at := now.Add(-time.Duration(n) * time.Hour)
		end := at.Add(30 * time.Minute)
		if end.After(now) {
			end = now
		}
		return at.Add(-30 * time.Minute), end, true
	}
	switch {
	case strings.Contains(q, "방금"):
		return now.Add(-15 * time.Minute), now, true
	case strings.Contains(q, "아까"):
		return now.Add(-2 * time.Hour), now, true
	}

	day, hasDay := dayOf(q, now)
	if !hasDay {
		day = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	}
	m := reClock.FindStringSubmatch(q)
	if m == nil {
		if !hasDay {
			return time.Time{}, time.Time{}, false
		}
		return day, day.Add(24*time.Hour - time.Second), true
	}

	hour, ok := koreanHours[m[1]]
	if !ok {
		hour, _ = strconv.Atoi(m[1])
	}
	minute, exact := 0, m[2] != ""
	if m[2] == "반" {
		minute = 30
	} else if exact {
		minute, _ = strconv.Atoi(strings.TrimSpace(strings.TrimSuffix(m[2], "분")))
	}
	if hour > 24 || minute > 59 {
		return time.Time{}, time.Time{}, false
	}
	hour = to24(hour, rePeriod.FindString(q))

	at := day.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute)
	pad := 30 * time.Minute
	if exact {
		pad = 10 * time.Minute
	}
	return at.Add(-pad), at.Add(pad), true
}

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
		n, _ := strconv.Atoi(m[1])
		return today.AddDate(0, 0, -n), true
	}
	for _, w := range []struct {
		word string
		days int
	}{{"그저께", -2}, {"그제", -2}, {"어제", -1}, {"오늘", 0}} {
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
	default:
		// shortcut: a bare "3시" is read as 15:00 (office hours); ask the user if this misleads.
		if h >= 1 && h <= 6 {
			return h + 12
		}
	}
	return h
}
