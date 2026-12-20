package telegram

import (
	"fmt"
	"time"
)

const (
	dateLayout = "2006-01-02"
	tlMinutes  = "15:04"
	tlSeconds  = "15:04:05"
	tlMillis   = "15:04:05.000"
)

// formatRange renders a time range in loc. When both ends fall on the same
// local day the date is written once:
//
//	2026-12-18 07:46:17 → 07:46:25
//	2026-12-18 23:59:50 → 2026-12-19 00:00:10
//
// tl is the time layout (tlMinutes, tlSeconds or tlMillis).
func formatRange(start, end time.Time, loc *time.Location, tl string) string {
	if loc == nil {
		loc = time.UTC
	}
	full := dateLayout + " " + tl
	switch {
	case start.IsZero() && end.IsZero():
		return "n/a"
	case start.IsZero():
		return "n/a → " + end.In(loc).Format(full)
	case end.IsZero():
		return start.In(loc).Format(full) + " → n/a"
	}
	s, e := start.In(loc), end.In(loc)
	if sameDay(s, e) {
		return s.Format(full) + " → " + e.Format(tl)
	}
	return s.Format(full) + " → " + e.Format(full)
}

func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

// zoneName returns the zone abbreviation of t in loc (e.g. "CET"), or "" for a zero time.
func zoneName(t time.Time, loc *time.Location) string {
	if t.IsZero() {
		return ""
	}
	if loc == nil {
		loc = time.UTC
	}
	return t.In(loc).Format("MST")
}

func firstNonZero(a, b time.Time) time.Time {
	if !a.IsZero() {
		return a
	}
	return b
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}
