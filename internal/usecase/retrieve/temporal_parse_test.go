package retrieve

import (
	"testing"
	"time"
	_ "time/tzdata"
)

func TestParseTimeRange(t *testing.T) {
	// Wednesday 17 December 2026, 15:04 UTC.
	now := time.Date(2026, 12, 17, 15, 4, 0, 0, time.UTC)
	day := func(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, time.UTC) }
	cases := []struct {
		query      string
		start, end time.Time
	}{
		{"what did I decide yesterday?", day(2026, 12, 16), day(2026, 12, 17)},
		{"hôm qua tôi đã quyết định gì?", day(2026, 12, 16), day(2026, 12, 17)},
		{"the day before yesterday", day(2026, 12, 15), day(2026, 12, 16)},
		{"hôm kia mình bàn gì", day(2026, 12, 15), day(2026, 12, 16)},
		{"notes from today", day(2026, 12, 17), day(2026, 12, 18)},
		{"hôm nay", day(2026, 12, 17), day(2026, 12, 18)},
		{"what happened last week", day(2026, 12, 7), day(2026, 12, 14)},
		{"tuần trước làm gì", day(2026, 12, 7), day(2026, 12, 14)},
		{"tuần này", day(2026, 12, 14), day(2026, 12, 21)},
		{"last month", day(2026, 11, 1), day(2026, 12, 1)},
		{"tháng trước", day(2026, 11, 1), day(2026, 12, 1)},
		{"năm ngoái", day(2025, 1, 1), day(2026, 1, 1)},
		{"3 days ago", day(2026, 12, 14), day(2026, 12, 15)},
		{"3 tháng trước", day(2026, 9, 1), day(2026, 10, 1)},
		{"2 tuần trước", day(2026, 11, 30), day(2026, 12, 7)},
		{"what did we ship in March", day(2026, 3, 1), day(2026, 4, 1)},
		{"tháng 3 năm 2025", day(2025, 3, 1), day(2025, 4, 1)},
		{"tháng ba", day(2026, 3, 1), day(2026, 4, 1)},
		{"in 2024", day(2024, 1, 1), day(2025, 1, 1)},
		{"last 7 days", now.AddDate(0, 0, -7), now},
		{"7 ngày qua", now.AddDate(0, 0, -7), now},
	}
	for _, c := range cases {
		got, ok := ParseTimeRange(c.query, now)
		if !ok {
			t.Errorf("%q: no range", c.query)
			continue
		}
		if !got.Start.Equal(c.start) || !got.End.Equal(c.end) {
			t.Errorf("%q: got [%s, %s) via %q, want [%s, %s)", c.query, got.Start, got.End, got.Phrase, c.start, c.end)
		}
	}
}

func TestParseTimeRangeIgnoresNonTemporalText(t *testing.T) {
	now := time.Date(2026, 12, 17, 15, 4, 0, 0, time.UTC)
	for _, q := range []string{
		"which database do we use",
		"you may use postgres",          // "may" the verb
		"todays_report.md is missing",   // no word boundary
		"chạy thử ba lần",               // "ba" without "tháng"
		"năm người trong nhóm",          // "năm" = five
		"the weekly sync is on Mondays", // "week" inside a word
	} {
		if r, ok := ParseTimeRange(q, now); ok {
			t.Errorf("%q: unexpected range %q", q, r.Phrase)
		}
	}
}

// Some zones move the clock at midnight, so a day can start at 01:00.
func TestWindowsWhereTheClockSkipsOrRepeatsMidnight(t *testing.T) {
	// A past year: a later release of the time zone database can still change
	// the clocks of a year that is not over.
	utc := func(m time.Month, d, h int) time.Time { return time.Date(2025, m, d, h, 0, 0, 0, time.UTC) }
	for _, c := range []struct {
		zone, query string
		month       time.Month
		today       int
		start, end  time.Time
	}{
		// Chile skips 00:00 to 01:00 on 7 September, from UTC-4 to UTC-3.
		{"America/Santiago", "today", 9, 7, utc(9, 7, 4), utc(9, 8, 3)},
		{"America/Santiago", "yesterday", 9, 8, utc(9, 7, 4), utc(9, 8, 3)},
		{"America/Santiago", "yesterday", 9, 7, utc(9, 6, 4), utc(9, 7, 4)},
		{"America/Santiago", "3 days ago", 9, 10, utc(9, 7, 4), utc(9, 8, 3)},
		{"America/Santiago", "last week", 9, 10, utc(9, 1, 4), utc(9, 8, 3)},
		{"America/Santiago", "this month", 9, 20, utc(9, 1, 4), utc(10, 1, 3)},
		// Cuba skips the same hour on 9 March, from UTC-5 to UTC-4.
		{"America/Havana", "today", 3, 9, utc(3, 9, 5), utc(3, 10, 4)},
		{"America/Havana", "yesterday", 3, 10, utc(3, 9, 5), utc(3, 10, 4)},
		{"America/Havana", "yesterday", 3, 9, utc(3, 8, 5), utc(3, 9, 5)},
		// On 2 November Cuba has 00:00 twice; the day starts at the first.
		{"America/Havana", "today", 11, 2, utc(11, 2, 4), utc(11, 3, 5)},
		{"America/Havana", "yesterday", 11, 3, utc(11, 2, 4), utc(11, 3, 5)},
	} {
		loc, err := time.LoadLocation(c.zone)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := ParseTimeRange(c.query, time.Date(2025, c.month, c.today, 12, 0, 0, 0, loc))
		if !ok || !got.Start.Equal(c.start) || !got.End.Equal(c.end) {
			t.Errorf("%s, %q on %d/%d: [%s, %s), want [%s, %s)", c.zone, c.query, c.today, c.month, got.Start.UTC(), got.End.UTC(), c.start, c.end)
		}
	}
}
