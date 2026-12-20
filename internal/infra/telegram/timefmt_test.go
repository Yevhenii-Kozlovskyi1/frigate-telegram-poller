package telegram

import (
	"testing"
	"time"
)

func TestFormatRange(t *testing.T) {
	berlin := time.FixedZone("CET", 3600)
	utc := func(y int, mo time.Month, d, h, mi, s int) time.Time {
		return time.Date(y, mo, d, h, mi, s, 0, time.UTC)
	}

	tests := []struct {
		name       string
		start, end time.Time
		tl         string
		want       string
	}{
		{"same local day: date once",
			utc(2026, 12, 18, 6, 46, 17), utc(2026, 12, 18, 6, 46, 25), tlSeconds,
			"2026-12-18 07:46:17 → 07:46:25"},
		{"minutes precision",
			utc(2026, 12, 18, 6, 0, 0), utc(2026, 12, 18, 7, 0, 0), tlMinutes,
			"2026-12-18 07:00 → 08:00"},
		{"crosses local midnight: both dates",
			utc(2026, 12, 18, 22, 59, 50), utc(2026, 12, 18, 23, 0, 10), tlSeconds,
			"2026-12-18 23:59:50 → 2026-12-19 00:00:10"},
		{"same UTC day but different local days",
			utc(2026, 12, 18, 23, 30, 0), utc(2026, 12, 18, 23, 45, 0), tlMinutes,
			"2026-12-19 00:30 → 00:45"}, // both are on the 19th in CET
		{"unknown end", utc(2026, 12, 18, 6, 0, 0), time.Time{}, tlSeconds,
			"2026-12-18 07:00:00 → n/a"},
		{"unknown start", time.Time{}, utc(2026, 12, 18, 6, 0, 0), tlSeconds,
			"n/a → 2026-12-18 07:00:00"},
		{"both unknown", time.Time{}, time.Time{}, tlSeconds, "n/a"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatRange(tc.start, tc.end, berlin, tc.tl); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFormatRange_ConvertsToLocation(t *testing.T) {
	start := time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC)
	got := formatRange(start, start.Add(time.Minute), time.FixedZone("X", -5*3600), tlMinutes)
	if want := "2026-12-18 01:00 → 01:01"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestPlural(t *testing.T) {
	if plural(1, "event") != "1 event" || plural(0, "event") != "0 events" || plural(5, "event") != "5 events" {
		t.Fatal("plural is wrong")
	}
}
