package telegram

import (
	"fmt"
	"strings"
	"time"

	"frigate-telegram-poller/internal/domain"
)

// maxMessageBytes stays below Telegram's 4096-character limit and leaves
// headroom for the HTML tags and escaping.
const maxMessageBytes = 3800

var (
	htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
	attrEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
)

func escapeHTML(s string) string { return htmlEscaper.Replace(s) }

// FormatDigest renders the digest as one or more Telegram HTML messages:
//
//	Frigate digest · 14 events
//	2026-12-18 06:00 → 07:00 (CET)
//
//	06:00–06:15 · 5
//	person (bob) ×3 · top 0.92 · clip
//	car · 0.88 · clip
//
// "clip" is a tappable link. Events are aggregated by time range and by
// label/sub_label; the date is only repeated when the day changes. Long
// digests are split into several messages ("part i/n").
func FormatDigest(d domain.Digest, loc *time.Location) []string {
	if loc == nil {
		loc = time.UTC
	}

	header := func(part, total int) string {
		var sb strings.Builder
		sb.WriteString("<b>Frigate digest</b>")
		if total > 1 {
			fmt.Fprintf(&sb, " (part %d/%d)", part, total)
		}
		sb.WriteString(" · " + plural(d.Count, "event") + "\n")
		sb.WriteString(escapeHTML(formatRange(d.From, d.To, loc, tlMinutes)))
		if z := zoneName(d.From, loc); z != "" {
			sb.WriteString(" (" + escapeHTML(z) + ")")
		}
		sb.WriteString("\n\n")
		return sb.String()
	}

	if d.Count == 0 || len(d.Buckets) == 0 {
		return []string{header(1, 1) + "No events in this period."}
	}

	// The header already shows the digest's start date, so a bucket only
	// repeats the date when it falls on a different day than the previous one.
	day := d.From.In(loc).Format(dateLayout)
	blocks := make([][]string, 0, len(d.Buckets))
	for _, b := range d.Buckets {
		blocks = append(blocks, bucketBlock(b, loc, &day))
	}

	budget := maxMessageBytes - len(header(99, 99))
	if budget < 200 {
		budget = 200
	}

	var bodies []string
	var cur []string
	curSize := 0
	flush := func() {
		if len(cur) > 0 {
			bodies = append(bodies, strings.Join(cur, "\n\n"))
			cur, curSize = nil, 0
		}
	}
	add := func(text string) {
		n := len(text) + 2
		if len(cur) > 0 && curSize+n > budget {
			flush()
		}
		cur = append(cur, text)
		curSize += n
	}
	for _, lines := range blocks {
		text := strings.Join(lines, "\n")
		if len(text) <= budget {
			add(text)
			continue
		}
		// Oversized bucket: split it by lines, repeating its heading.
		head := lines[0]
		piece := []string{head}
		for _, l := range lines[1:] {
			if len(piece) > 1 && len(strings.Join(piece, "\n"))+len(l)+1 > budget {
				add(strings.Join(piece, "\n"))
				piece = []string{head}
			}
			piece = append(piece, l)
		}
		add(strings.Join(piece, "\n"))
	}
	flush()

	msgs := make([]string, 0, len(bodies))
	for i, body := range bodies {
		msgs = append(msgs, header(i+1, len(bodies))+body)
	}
	return msgs
}

// bucketBlock renders one time range: a bold heading followed by one line per group.
func bucketBlock(b domain.DigestBucket, loc *time.Location, day *string) []string {
	s, e := b.From.In(loc), b.To.In(loc)
	label := s.Format(tlMinutes) + "–" + e.Format(tlMinutes)
	if k := s.Format(dateLayout); k != *day {
		label = k + " " + label
		*day = k
	}
	lines := []string{fmt.Sprintf("<b>%s</b> · %d", escapeHTML(label), b.Count)}
	for _, g := range b.Groups {
		lines = append(lines, groupLine(g))
	}
	return lines
}

// groupLine renders e.g. `person (bob) ×3 · top 0.92 · <a href="...">clip</a>`.
func groupLine(g domain.DigestGroup) string {
	name := g.Label
	if name == "" {
		name = "unknown"
	}
	name = escapeHTML(name)
	if g.SubLabel != "" {
		name += " (" + escapeHTML(g.SubLabel) + ")"
	}
	if g.Count > 1 {
		name += fmt.Sprintf(" ×%d", g.Count)
	}

	parts := []string{name}
	if g.TopScore != nil {
		score := fmt.Sprintf("%.2f", *g.TopScore)
		if g.Count > 1 {
			score = "top " + score
		}
		parts = append(parts, score)
	}
	if g.ClipURL != "" {
		parts = append(parts, `<a href="`+attrEscaper.Replace(g.ClipURL)+`">clip</a>`)
	}
	return strings.Join(parts, " · ")
}
