package telegram

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"frigate-telegram-poller/internal/domain"
)

// maxMessageBytes stays below Telegram's 4096-character limit and leaves
// headroom for the HTML tags and escaping.
const maxMessageBytes = 3800

var htmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")

func escapeHTML(s string) string { return htmlEscaper.Replace(s) }

// FormatDigest renders the digest as one or more Telegram HTML messages, each
// holding a monospaced table:
//
//	Label  | Sub label | Score | Window                                          | Clip
//
// Long digests are split into several messages ("part i/n"). Note that links
// inside <pre> are not tappable in Telegram; long-press to copy the URL.
func FormatDigest(d domain.Digest) []string {
	title := func(part, total int) string {
		t := "Frigate digest"
		if total > 1 {
			t += fmt.Sprintf(" (part %d/%d)", part, total)
		}
		return fmt.Sprintf("%s\nPeriod: %s -> %s\nEvents: %d\n", t, fmtTime(d.From), fmtTime(d.To), len(d.Rows))
	}
	if len(d.Rows) == 0 {
		return []string{escapeHTML(title(1, 1)) + "No events in this period."}
	}

	headers := []string{"Label", "Sub label", "Score", "Window", "Clip"}
	widths := make([]int, len(headers))
	for i, h := range headers {
		widths[i] = utf8.RuneCountInString(h)
	}
	cells := make([][]string, len(d.Rows))
	for i, r := range d.Rows {
		score := "-"
		if r.Score != nil {
			score = fmt.Sprintf("%.2f", *r.Score)
		}
		row := []string{
			dash(r.Label), dash(r.SubLabel), score,
			fmtTime(r.Start) + " -> " + fmtTime(r.End),
			dash(r.ClipURL),
		}
		cells[i] = row
		for j, v := range row {
			if n := utf8.RuneCountInString(v); n > widths[j] {
				widths[j] = n
			}
		}
	}

	render := func(row []string) string {
		parts := make([]string, len(row))
		for i, c := range row {
			parts[i] = fmt.Sprintf("%-*s", widths[i], c)
		}
		return strings.TrimRight(strings.Join(parts, " | "), " ")
	}
	sepWidth := 3 * (len(widths) - 1)
	for _, w := range widths {
		sepWidth += w
	}
	head := render(headers) + "\n" + strings.Repeat("-", sepWidth) + "\n"

	budget := maxMessageBytes - len(escapeHTML(title(99, 99))) - len("<pre></pre>") - len(escapeHTML(head))
	if budget < 1 {
		budget = 1
	}

	var chunks [][]string
	var cur []string
	size := 0
	for _, row := range cells {
		line := render(row)
		n := len(escapeHTML(line)) + 1
		if len(cur) > 0 && size+n > budget {
			chunks = append(chunks, cur)
			cur, size = nil, 0
		}
		cur = append(cur, line)
		size += n
	}
	chunks = append(chunks, cur)

	msgs := make([]string, 0, len(chunks))
	for i, c := range chunks {
		table := head + strings.Join(c, "\n")
		msgs = append(msgs, escapeHTML(title(i+1, len(chunks)))+"<pre>"+escapeHTML(table)+"</pre>")
	}
	return msgs
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
