package telegram

import (
	"fmt"
	"strings"
	"time"

	"frigate-telegram-poller/internal/domain"
)

// timeLayout renders e.g. 2026-12-18T05:46:17.220Z (UTC, millisecond precision).
const timeLayout = "2006-01-02T15:04:05.000Z07:00"

// FormatMessage renders an event as the plain-text Telegram message.
func FormatMessage(ev domain.Event) string {
	id := orUnknown(ev.ID)
	title := "Frigate Event: " + orUnknown(ev.Label)
	if ev.SubLabel != "" {
		title += " (" + ev.SubLabel + ")"
	}

	lines := []string{
		title,
		"Camera: " + orUnknown(ev.Camera),
		"Event ID: " + id,
	}
	if ev.Score != nil {
		lines = append(lines, fmt.Sprintf("Score: %.2f", *ev.Score))
	}
	if ev.SubLabel != "" && ev.SubLabelScore != nil {
		lines = append(lines, fmt.Sprintf("Sub-label score: %.2f", *ev.SubLabelScore))
	}
	lines = append(lines, fmt.Sprintf("Clip: %t | Snapshot: %t", ev.HasClip, ev.HasSnapshot))
	if !ev.StartTime.IsZero() || !ev.EndTime.IsZero() {
		lines = append(lines, fmt.Sprintf("Window: %s -> %s", fmtTime(ev.StartTime), fmtTime(ev.EndTime)))
	}
	return strings.Join(lines, "\n")
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

func fmtTime(t time.Time) string {
	if t.IsZero() {
		return "n/a"
	}
	return t.UTC().Format(timeLayout)
}
