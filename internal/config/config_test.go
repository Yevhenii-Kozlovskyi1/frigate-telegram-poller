package config

import (
	"strings"
	"testing"
	"time"

	"frigate-telegram-poller/internal/domain"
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

func TestLoadFrom_Throttle(t *testing.T) {
	cfg, err := LoadFrom(lookupFrom(map[string]string{
		"TELEGRAM_TOKEN":     "t",
		"TELEGRAM_CHAT_ID":   "1",
		"THROTTLE_SECONDS":   "60",
		"THROTTLE_BY":        "label, camera",
		"THROTTLE_PER_LABEL": "car:300,person:0",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Throttle.MinGap != time.Minute {
		t.Fatalf("MinGap = %v", cfg.Throttle.MinGap)
	}
	if len(cfg.Throttle.By) != 2 || cfg.Throttle.By[0] != domain.DimLabel || cfg.Throttle.By[1] != domain.DimCamera {
		t.Fatalf("By = %v", cfg.Throttle.By)
	}
	if cfg.Throttle.PerLabel["car"] != 5*time.Minute || cfg.Throttle.PerLabel["person"] != 0 {
		t.Fatalf("PerLabel = %v", cfg.Throttle.PerLabel)
	}
}

func TestLoadFrom_ThrottleDefaultsOffAndValidates(t *testing.T) {
	base := map[string]string{"TELEGRAM_TOKEN": "t", "TELEGRAM_CHAT_ID": "1"}
	cfg, err := LoadFrom(lookupFrom(base))
	if err != nil || cfg.Throttle.MinGap != 0 {
		t.Fatalf("cfg=%+v err=%v", cfg.Throttle, err)
	}

	for name, extra := range map[string]map[string]string{
		"bad dimension": {"THROTTLE_BY": "colour"},
		"bad per-label": {"THROTTLE_PER_LABEL": "person"},
		"no dimensions": {"THROTTLE_SECONDS": "10", "THROTTLE_BY": ""},
	} {
		t.Run(name, func(t *testing.T) {
			env := map[string]string{}
			for k, v := range base {
				env[k] = v
			}
			for k, v := range extra {
				env[k] = v
			}
			if _, err := LoadFrom(lookupFrom(env)); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}
