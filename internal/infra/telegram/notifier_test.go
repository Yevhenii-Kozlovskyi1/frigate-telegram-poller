package telegram

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"frigate-telegram-poller/internal/domain"
)

func sampleEvent() domain.Event {
	score := 0.8765
	return domain.Event{
		ID: "abc", Camera: "front", Label: "person", SubLabel: "bob", Score: &score,
		HasClip: true, HasSnapshot: false,
		StartTime: time.Unix(1_700_000_000, 220_000_000), EndTime: time.Unix(1_700_000_010, 0),
	}
}

func TestFormatMessage(t *testing.T) {
	cet := time.FixedZone("CET", 3600)
	msg := FormatMessage(sampleEvent(), cet)
	for _, want := range []string{
		"Frigate Event: person (bob)", "Camera: front", "Event ID: abc",
		"Score: 0.88", "Clip: true | Snapshot: false",
		// 22:13:20.220Z is 23:13:20.220 in CET; the date appears once for a same-day window.
		"Window: 2023-11-14 23:13:20.220 → 23:13:30.000 (CET)",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message missing %q:\n%s", want, msg)
		}
	}
}

func TestNotify_Success(t *testing.T) {
	var got sendMessageRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/botSECRET/sendMessage" || r.Method != http.MethodPost {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	n := New(srv.URL, "SECRET", "42", srv.Client())
	if err := n.Notify(context.Background(), sampleEvent()); err != nil {
		t.Fatal(err)
	}
	if got.ChatID != "42" || !strings.Contains(got.Text, "Event ID: abc") {
		t.Fatalf("unexpected payload: %+v", got)
	}
}

func TestNotify_APIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"chat not found"}`))
	}))
	defer srv.Close()

	err := New(srv.URL, "SECRET", "42", srv.Client()).Notify(context.Background(), sampleEvent())
	if err == nil || !strings.Contains(err.Error(), "chat not found") {
		t.Fatalf("err = %v", err)
	}
}

func TestNotify_ErrorsNeverLeakToken(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // connection refused

	err := New(url, "SECRET", "42", http.DefaultClient).Notify(context.Background(), sampleEvent())
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("token leaked in error: %v", err)
	}
}
