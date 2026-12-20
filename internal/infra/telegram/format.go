package telegram

import (
	"fmt"
	"strings"
	"time"

	"frigate-telegram-poller/internal/domain"
)

// FormatMessage renders an event as the plain-text Telegram message.
// Times are shown in loc; the window shows the date once when it stays within one day.
func FormatMessage(ev domain.Event, loc *time.Location) string {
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
		window := "Window: " + formatRange(ev.StartTime, ev.EndTime, loc, tlMillis)
		if z := zoneName(firstNonZero(ev.StartTime, ev.EndTime), loc); z != "" {
			window += " (" + z + ")"
		}
		lines = append(lines, window)
	}
	return strings.Join(lines, "\n")
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}
