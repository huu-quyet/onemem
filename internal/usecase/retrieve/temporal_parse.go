package retrieve

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// TimeRange is a half-open window [Start, End) that a query names, such as
// "yesterday", "tuần trước" or "in March".
type TimeRange struct {
	Start time.Time
	End   time.Time
	// Phrase is the text that matched, for debugging and tests.
	Phrase string
}

// Contains reports whether t falls inside the window.
func (r TimeRange) Contains(t time.Time) bool {
	return !t.IsZero() && !t.Before(r.Start) && t.Before(r.End)
}

// The parser is rule based on purpose: it runs on the recall hot path, where no
// model may be called, and the phrases people use for time are few. Hindsight
// runs a temporal retriever alongside its lexical and semantic ones; this is
// the same idea without a model. Boundaries are Unicode aware because Go's \b
// only knows ASCII letters, and Vietnamese words carry diacritics.
const (
	pre  = `(?:^|[^\p{L}\p{N}])`
	post = `(?:$|[^\p{L}\p{N}])`
)

var (
	reNAgo    = regexp.MustCompile(pre + `(\d{1,3})\s*(days?|weeks?|months?|years?)\s+ago` + post)
	reLastN   = regexp.MustCompile(pre + `(?:last|past)\s+(\d{1,3})\s*(days?|weeks?|months?)` + post)
	reViNAgo  = regexp.MustCompile(pre + `(\d{1,3})\s*(ngày|tuần|tháng|năm)\s+(?:trước|về trước)` + post)
	reViLastN = regexp.MustCompile(pre + `(\d{1,3})\s*(ngày|tuần|tháng)\s+(?:qua|gần đây|vừa qua)` + post)
	reViMonth = regexp.MustCompile(pre + `tháng\s+(\d{1,2}|một|hai|ba|tư|bốn|năm|sáu|bảy|tám|chín|mười một|mười hai|mười)` +
		`(?:\s+năm\s+(\d{4}))?` + post)
	reEnMonth = regexp.MustCompile(pre + `(?:in\s+)?(january|february|march|april|may|june|july|august|september|october|november|december)` +
		`(?:\s+(\d{4}))?` + post)
	reYear = regexp.MustCompile(pre + `(?:in|năm)\s+(\d{4})` + post)
)

// fixedPhrases are matched longest first so "day before yesterday" wins over
// "yesterday" and "hôm kia" never reads as "hôm".
var fixedPhrases = []struct {
	re   *regexp.Regexp
	kind string
}{
	{regexp.MustCompile(pre + `(?:the\s+)?day\s+before\s+yesterday` + post), "day-2"},
	{regexp.MustCompile(pre + `hôm\s+kia` + post), "day-2"},
	{regexp.MustCompile(pre + `yesterday` + post), "day-1"},
	{regexp.MustCompile(pre + `hôm\s+qua` + post), "day-1"},
	{regexp.MustCompile(pre + `today` + post), "day0"},
	{regexp.MustCompile(pre + `hôm\s+nay` + post), "day0"},
	{regexp.MustCompile(pre + `last\s+week` + post), "week-1"},
	{regexp.MustCompile(pre + `tuần\s+(?:trước|rồi)` + post), "week-1"},
	{regexp.MustCompile(pre + `this\s+week` + post), "week0"},
	{regexp.MustCompile(pre + `tuần\s+này` + post), "week0"},
	{regexp.MustCompile(pre + `last\s+month` + post), "month-1"},
	{regexp.MustCompile(pre + `tháng\s+(?:trước|rồi)` + post), "month-1"},
	{regexp.MustCompile(pre + `this\s+month` + post), "month0"},
	{regexp.MustCompile(pre + `tháng\s+này` + post), "month0"},
	{regexp.MustCompile(pre + `last\s+year` + post), "year-1"},
	{regexp.MustCompile(pre + `năm\s+(?:ngoái|trước|rồi)` + post), "year-1"},
	{regexp.MustCompile(pre + `this\s+year` + post), "year0"},
	{regexp.MustCompile(pre + `năm\s+nay` + post), "year0"},
}

var viMonthWords = map[string]int{
	"một": 1, "hai": 2, "ba": 3, "tư": 4, "bốn": 4, "năm": 5, "sáu": 6,
	"bảy": 7, "tám": 8, "chín": 9, "mười": 10, "mười một": 11, "mười hai": 12,
}

var enMonths = map[string]time.Month{
	"january": 1, "february": 2, "march": 3, "april": 4, "may": 5, "june": 6, "july": 7,
	"august": 8, "september": 9, "october": 10, "november": 11, "december": 12,
}

// ParseTimeRange finds the first time window a query names, relative to now in
// now's location. Weeks start on Monday. A bare month means its most recent
// occurrence that has started. ok is false when the query names no window.
func ParseTimeRange(text string, now time.Time) (TimeRange, bool) {
	s := strings.ToLower(text)
	if s == "" || !mayNameTime(s) {
		return TimeRange{}, false
	}
	// Relative counts first: "3 tháng trước" must not read as "tháng trước".
	if m := reNAgo.FindStringSubmatch(s); m != nil {
		return nAgo(now, m[1], unitOf(m[2]), strings.TrimSpace(m[0]))
	}
	if m := reViNAgo.FindStringSubmatch(s); m != nil {
		return nAgo(now, m[1], unitOf(m[2]), strings.TrimSpace(m[0]))
	}
	if m := reLastN.FindStringSubmatch(s); m != nil {
		return lastN(now, m[1], unitOf(m[2]), strings.TrimSpace(m[0]))
	}
	if m := reViLastN.FindStringSubmatch(s); m != nil {
		return lastN(now, m[1], unitOf(m[2]), strings.TrimSpace(m[0]))
	}
	for _, p := range fixedPhrases {
		if loc := p.re.FindString(s); loc != "" {
			return fixed(now, p.kind, strings.TrimSpace(loc)), true
		}
	}
	if m := reViMonth.FindStringSubmatch(s); m != nil {
		month, err := strconv.Atoi(m[1])
		if err != nil {
			month = viMonthWords[m[1]]
		}
		if month >= 1 && month <= 12 {
			return monthRange(now, time.Month(month), m[2], strings.TrimSpace(m[0])), true
		}
	}
	if m := reEnMonth.FindStringSubmatch(s); m != nil {
		// "may" is also a verb: only trust it with "in" or a year.
		if m[1] != "may" || strings.Contains(m[0], "in ") || m[2] != "" {
			return monthRange(now, enMonths[m[1]], m[2], strings.TrimSpace(m[0])), true
		}
	}
	if m := reYear.FindStringSubmatch(s); m != nil {
		y, _ := strconv.Atoi(m[1])
		if y >= 1970 && y <= 9999 {
			start, end := unitWindow(noon(y, 1, 1, now.Location()), "year")
			return TimeRange{Start: start, End: end, Phrase: strings.TrimSpace(m[0])}, true
		}
	}
	return TimeRange{}, false
}

// timeHints are substrings every rule needs; a query without any of them skips
// the regular expressions, which keeps the common case to a few Contains calls.
var timeHints = []string{
	"ago", "last", "past", "this", "today", "yesterday", "in ",
	"january", "february", "march", "april", "may", "june", "july", "august",
	"september", "october", "november", "december",
	"hôm", "tuần", "tháng", "năm", "ngày",
}

func mayNameTime(s string) bool {
	for _, h := range timeHints {
		if strings.Contains(s, h) {
			return true
		}
	}
	return false
}

func unitOf(word string) string {
	switch {
	case strings.HasPrefix(word, "day"), word == "ngày":
		return "day"
	case strings.HasPrefix(word, "week"), word == "tuần":
		return "week"
	case strings.HasPrefix(word, "month"), word == "tháng":
		return "month"
	default:
		return "year"
	}
}

// Calendar arithmetic is done at noon, which every day has. Some zones move the
// clock at midnight, and a date built or shifted there can land on the day
// before.
func noon(y int, m time.Month, d int, loc *time.Location) time.Time {
	return time.Date(y, m, d, 12, 0, 0, 0, loc)
}

func noonOf(t time.Time) time.Time {
	y, m, d := t.Date()
	return noon(y, m, d, t.Location())
}

// startOfDay is the first instant of the day of t: 00:00, or 01:00 where the
// clock skips midnight.
func startOfDay(t time.Time) time.Time {
	y, m, d := t.Date()
	start := time.Date(y, m, d, 0, 0, 0, 0, t.Location())
	if start.Day() != d {
		// The day begins where the zone in force at noon does.
		start, _ = noon(y, m, d, t.Location()).ZoneBounds()
	}
	return start
}

func startOfWeek(t time.Time) time.Time {
	day := noonOf(t)
	offset := (int(day.Weekday()) + 6) % 7 // Monday = 0
	return day.AddDate(0, 0, -offset)
}

func startOfMonth(t time.Time) time.Time {
	y, m, _ := t.Date()
	return noon(y, m, 1, t.Location())
}

func startOfYear(t time.Time) time.Time {
	return noon(t.Year(), 1, 1, t.Location())
}

// unitWindow returns the calendar unit that contains t.
func unitWindow(t time.Time, unit string) (time.Time, time.Time) {
	var first, next time.Time
	switch unit {
	case "day":
		first = noonOf(t)
		next = first.AddDate(0, 0, 1)
	case "week":
		first = startOfWeek(t)
		next = first.AddDate(0, 0, 7)
	case "month":
		first = startOfMonth(t)
		next = first.AddDate(0, 1, 0)
	default:
		first = startOfYear(t)
		next = first.AddDate(1, 0, 0)
	}
	return startOfDay(first), startOfDay(next)
}

func shift(t time.Time, unit string, n int) time.Time {
	switch unit {
	case "day":
		return noonOf(t).AddDate(0, 0, n)
	case "week":
		return noonOf(t).AddDate(0, 0, 7*n)
	case "month":
		// Shift from the first of the month so "1 month ago" on 31 March is
		// February, not 3 March.
		return startOfMonth(t).AddDate(0, n, 0)
	default:
		return noonOf(t).AddDate(n, 0, 0)
	}
}

func fixed(now time.Time, kind, phrase string) TimeRange {
	unit := map[byte]string{'d': "day", 'w': "week", 'm': "month", 'y': "year"}[kind[0]]
	n := 0
	if i := strings.IndexByte(kind, '-'); i >= 0 {
		n, _ = strconv.Atoi(kind[i:])
	}
	start, end := unitWindow(shift(now, unit, n), unit)
	return TimeRange{Start: start, End: end, Phrase: phrase}
}

// nAgo is the calendar unit N units back: "3 days ago" is that whole day.
func nAgo(now time.Time, count, unit, phrase string) (TimeRange, bool) {
	n, err := strconv.Atoi(count)
	if err != nil || n < 0 {
		return TimeRange{}, false
	}
	start, end := unitWindow(shift(now, unit, -n), unit)
	return TimeRange{Start: start, End: end, Phrase: phrase}, true
}

// lastN is the rolling window that ends now: "last 7 days".
func lastN(now time.Time, count, unit, phrase string) (TimeRange, bool) {
	n, err := strconv.Atoi(count)
	if err != nil || n <= 0 {
		return TimeRange{}, false
	}
	var start time.Time
	switch unit {
	case "day":
		start = now.AddDate(0, 0, -n)
	case "week":
		start = now.AddDate(0, 0, -7*n)
	default:
		start = now.AddDate(0, -n, 0)
	}
	return TimeRange{Start: start, End: now, Phrase: phrase}, true
}

// monthRange is the named month of the given year, or of the latest year in
// which that month has already started.
func monthRange(now time.Time, month time.Month, year, phrase string) TimeRange {
	y := now.Year()
	if year != "" {
		y, _ = strconv.Atoi(year)
	} else if month > now.Month() {
		y--
	}
	start, end := unitWindow(noon(y, month, 1, now.Location()), "month")
	return TimeRange{Start: start, End: end, Phrase: phrase}
}
