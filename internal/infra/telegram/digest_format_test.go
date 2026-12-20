package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"frigate-telegram-poller/internal/domain"
)

var cet = time.FixedZone("CET", 3600)

func at(day, h, m int) time.Time { return time.Date(2026, 12, day, h, m, 0, 0, cet) }

func fl(v float64) *float64 { return &v }

func sampleDigest() domain.Digest {
	return domain.Digest{
		From: at(18, 6, 0), To: at(18, 7, 0), Count: 6,
		Buckets: []domain.DigestBucket{
			{From: at(18, 6, 0), To: at(18, 6, 15), Count: 4, Groups: []domain.DigestGroup{
				{Label: "person", SubLabel: "bob", Count: 3, TopScore: fl(0.92),
					ClipURL: "https://frigate.example.com/api/events/e1/clip.mp4"},
				{Label: "car", Count: 1, TopScore: fl(0.71)},
			}},
			{From: at(18, 6, 30), To: at(18, 6, 45), Count: 2, Groups: []domain.DigestGroup{
				{Label: "x<y", Count: 2},
			}},
		},
	}
}

func TestFormatDigest_MinimalistAggregatedLayout(t *testing.T) {
	msgs := FormatDigest(sampleDigest(), cet)
	if len(msgs) != 1 {
		t.Fatalf("got %d messages", len(msgs))
	}
	m := msgs[0]
	for _, want := range []string{
		"<b>Frigate digest</b> · 6 events",
		"2026-12-18 06:00 → 07:00 (CET)", // date once for a same-day period
		"<b>06:00–06:15</b> · 4",
		"<b>06:30–06:45</b> · 2", // no date repeated within the same day
		`person (bob) ×3 · top 0.92 · <a href="https://frigate.example.com/api/events/e1/clip.mp4">clip</a>`,
		"car · 0.71",
		"x&lt;y ×2", // HTML must be escaped
	} {
		if !strings.Contains(m, want) {
			t.Errorf("message missing %q:\n%s", want, m)
		}
	}
	for _, unwanted := range []string{"<pre>", "Event ID", "|"} {
		if strings.Contains(m, unwanted) {
			t.Errorf("message must not contain %q:\n%s", unwanted, m)
		}
	}
	if strings.Count(m, "2026-12-18") != 1 {
		t.Errorf("the date must appear exactly once:\n%s", m)
	}
}

func TestFormatDigest_DateReappearsWhenDayChanges(t *testing.T) {
	d := domain.Digest{
		From: at(18, 23, 30), To: at(19, 0, 30), Count: 2,
		Buckets: []domain.DigestBucket{
			{From: at(18, 23, 45), To: at(19, 0, 0), Count: 1, Groups: []domain.DigestGroup{{Label: "person", Count: 1}}},
			{From: at(19, 0, 0), To: at(19, 0, 15), Count: 1, Groups: []domain.DigestGroup{{Label: "car", Count: 1}}},
		},
	}
	m := FormatDigest(d, cet)[0]
	for _, want := range []string{
		"2026-12-18 23:30 → 2026-12-19 00:30 (CET)",
		"<b>23:45–00:00</b> · 1",
		"<b>2026-12-19 00:00–00:15</b> · 1",
	} {
		if !strings.Contains(m, want) {
			t.Errorf("message missing %q:\n%s", want, m)
		}
	}
}

func TestFormatDigest_ConvertsToLocation(t *testing.T) {
	d := domain.Digest{
		From: time.Date(2026, 12, 18, 5, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 18, 6, 0, 0, 0, time.UTC), Count: 1,
		Buckets: []domain.DigestBucket{{
			From: time.Date(2026, 12, 18, 5, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 18, 5, 15, 0, 0, time.UTC),
			Count: 1, Groups: []domain.DigestGroup{{Label: "person", Count: 1}},
		}},
	}
	m := FormatDigest(d, cet)[0]
	if !strings.Contains(m, "2026-12-18 06:00 → 07:00 (CET)") || !strings.Contains(m, "<b>06:00–06:15</b>") {
		t.Fatalf("times must be shown in the configured zone:\n%s", m)
	}
}

func TestFormatDigest_Empty(t *testing.T) {
	msgs := FormatDigest(domain.Digest{From: at(18, 6, 0), To: at(18, 7, 0)}, cet)
	if len(msgs) != 1 || !strings.Contains(msgs[0], "No events in this period.") ||
		!strings.Contains(msgs[0], "0 events") {
		t.Fatalf("msgs = %v", msgs)
	}
}

func TestFormatDigest_SplitsLongDigests(t *testing.T) {
	d := domain.Digest{From: at(18, 0, 0), To: at(19, 0, 0)}
	for i := 0; i < 96; i++ {
		start := at(18, 0, 0).Add(time.Duration(i) * 15 * time.Minute)
		g := domain.DigestGroup{Label: "person", SubLabel: "bob", Count: 2, TopScore: fl(0.9),
			ClipURL: fmt.Sprintf("https://frigate.example.com/api/events/%d.1700000000-abc123/clip.mp4", i)}
		d.Buckets = append(d.Buckets, domain.DigestBucket{From: start, To: start.Add(15 * time.Minute), Count: 2,
			Groups: []domain.DigestGroup{g, g, g}})
		d.Count += 2
	}

	msgs := FormatDigest(d, cet)
	if len(msgs) < 2 {
		t.Fatalf("expected several messages, got %d", len(msgs))
	}
	buckets := 0
	for i, m := range msgs {
		if len(m) > 4096 {
			t.Fatalf("message %d is %d bytes, over Telegram's limit", i+1, len(m))
		}
		if !strings.Contains(m, fmt.Sprintf("(part %d/%d)", i+1, len(msgs))) {
			t.Fatalf("message %d lacks its part marker:\n%.200s", i+1, m)
		}
		buckets += strings.Count(m, "<b>") - 1 // minus the title
	}
	if buckets != 96 {
		t.Fatalf("buckets across messages = %d, want 96", buckets)
	}
}

func TestPublishDigest_UsesHTMLAndDisablesLinkPreviews(t *testing.T) {
	var got []sendMessageRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req sendMessageRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		got = append(got, req)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	n := New(srv.URL, "SECRET", "42", srv.Client(), WithLocation(cet))
	if err := n.PublishDigest(context.Background(), sampleDigest()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ParseMode != "HTML" || got[0].ChatID != "42" {
		t.Fatalf("requests = %+v", got)
	}
	if got[0].LinkPreviewOptions == nil || !got[0].LinkPreviewOptions.IsDisabled {
		t.Fatalf("link previews should be disabled: %+v", got[0])
	}
	if !strings.Contains(got[0].Text, "(CET)") {
		t.Fatalf("notifier must use the configured location:\n%s", got[0].Text)
	}
}

func TestNotify_UsesPlainText(t *testing.T) {
	var got sendMessageRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	if err := New(srv.URL, "SECRET", "42", srv.Client()).Notify(context.Background(), sampleEvent()); err != nil {
		t.Fatal(err)
	}
	if got.ParseMode != "" || got.LinkPreviewOptions != nil {
		t.Fatalf("single events must be plain text, got %+v", got)
	}
}
