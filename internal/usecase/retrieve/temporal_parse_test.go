package retrieve

import (
	"testing"
	"time"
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
