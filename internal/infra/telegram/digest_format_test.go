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

var digestStart = time.Unix(1_700_000_000, 0).UTC()

func sampleDigest(rows int) domain.Digest {
	score := 0.87
	d := domain.Digest{From: digestStart, To: digestStart.Add(time.Hour)}
	for i := 0; i < rows; i++ {
		d.Rows = append(d.Rows, domain.DigestRow{
			Label: "person", SubLabel: "bob", Score: &score,
			ClipURL: fmt.Sprintf("https://frigate.example.com/api/events/%d.1700000000-abc123/clip.mp4", i),
			Start:   digestStart.Add(time.Duration(i) * time.Second),
			End:     digestStart.Add(time.Duration(i)*time.Second + 8*time.Second),
		})
	}
	return d
}

func TestFormatDigest_Table(t *testing.T) {
	d := sampleDigest(1)
	d.Rows = append(d.Rows, domain.DigestRow{Label: "car <x>", Start: digestStart})

	msgs := FormatDigest(d)
	if len(msgs) != 1 {
		t.Fatalf("got %d messages", len(msgs))
	}
	m := msgs[0]
	for _, want := range []string{
		"Frigate digest", "Events: 2", "<pre>", "</pre>",
		"Label", "Sub label", "Score", "Window", "Clip",
		"person", "bob", "0.87",
		"2023-11-14T22:13:20.000Z -&gt; 2023-11-14T22:13:28.000Z",
		"https://frigate.example.com/api/events/0.1700000000-abc123/clip.mp4",
		"car &lt;x&gt;", // HTML must be escaped
	} {
		if !strings.Contains(m, want) {
			t.Errorf("message missing %q:\n%s", want, m)
		}
	}
}

func TestFormatDigest_Empty(t *testing.T) {
	msgs := FormatDigest(domain.Digest{From: digestStart, To: digestStart.Add(time.Hour)})
	if len(msgs) != 1 || !strings.Contains(msgs[0], "No events in this period.") {
		t.Fatalf("msgs = %v", msgs)
	}
}

func TestFormatDigest_SplitsLongDigests(t *testing.T) {
	msgs := FormatDigest(sampleDigest(200))
	if len(msgs) < 2 {
		t.Fatalf("expected several messages, got %d", len(msgs))
	}
	rows := 0
	for i, m := range msgs {
		if len(m) > 4096 {
			t.Fatalf("message %d is %d bytes, over Telegram's limit", i+1, len(m))
		}
		if !strings.Contains(m, fmt.Sprintf("(part %d/%d)", i+1, len(msgs))) {
			t.Fatalf("message %d lacks its part marker:\n%.200s", i+1, m)
		}
		rows += strings.Count(m, "person")
	}
	if rows != 200 {
		t.Fatalf("rows across messages = %d, want 200", rows)
	}
}

func TestPublishDigest_UsesHTMLParseMode(t *testing.T) {
	var got []sendMessageRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req sendMessageRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		got = append(got, req)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	n := New(srv.URL, "SECRET", "42", srv.Client())
	if err := n.PublishDigest(context.Background(), sampleDigest(3)); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ParseMode != "HTML" || got[0].ChatID != "42" {
		t.Fatalf("requests = %+v", got)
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
	if got.ParseMode != "" {
		t.Fatalf("single events must be plain text, got parse_mode=%q", got.ParseMode)
	}
}
