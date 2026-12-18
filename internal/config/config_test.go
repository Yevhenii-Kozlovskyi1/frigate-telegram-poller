package config

import (
	"strings"
	"testing"
	"time"
)

func lookupFrom(m map[string]string) LookupFunc {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

func TestLoadFrom_Defaults(t *testing.T) {
	cfg, err := LoadFrom(lookupFrom(map[string]string{"TELEGRAM_TOKEN": "t", "TELEGRAM_CHAT_ID": "1"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Poller.Interval != 10*time.Second || cfg.Poller.Overlap != 30*time.Second {
		t.Fatalf("unexpected durations: %+v", cfg.Poller)
	}
	if len(cfg.Filter.Labels) != 2 || len(cfg.Filter.Cameras) != 0 {
		t.Fatalf("unexpected filters: %+v", cfg.Filter)
	}
	if !cfg.Frigate.VerifyTLS {
		t.Fatal("TLS verification should default to true")
	}
}

func TestLoadFrom_EmptyLabelsMeansAll(t *testing.T) {
	cfg, err := LoadFrom(lookupFrom(map[string]string{"TELEGRAM_TOKEN": "t", "TELEGRAM_CHAT_ID": "1", "ALLOWED_LABELS": ""}))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Filter.Labels) != 0 {
		t.Fatalf("labels = %v, want empty", cfg.Filter.Labels)
	}
}

func TestLoadFrom_ReportsAllErrors(t *testing.T) {
	_, err := LoadFrom(lookupFrom(map[string]string{
		"POLL_INTERVAL":      "abc",
		"FRIGATE_URL":        "frigate:5000",
		"FRIGATE_VERIFY_TLS": "maybe",
	}))
	if err == nil {
		t.Fatal("expected error")
	}
	for _, want := range []string{"POLL_INTERVAL", "FRIGATE_URL", "FRIGATE_VERIFY_TLS", "TELEGRAM_TOKEN", "TELEGRAM_CHAT_ID"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %s: %v", want, err)
		}
	}
}
