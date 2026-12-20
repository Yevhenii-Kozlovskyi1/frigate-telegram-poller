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

func TestLoadFrom_DefaultsEnableNothing(t *testing.T) {
	cfg, err := LoadFrom(lookupFrom(map[string]string{})) // no Telegram credentials needed
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Subscriptions) != 0 || cfg.Digest.Enabled || cfg.UsesTelegram() {
		t.Fatalf("everything must be disabled by default: %+v", cfg)
	}
}

func TestLoadFrom_Subscriptions(t *testing.T) {
	cfg, err := LoadFrom(lookupFrom(map[string]string{
		"SUBSCRIPTIONS": "Telegram, telegram", "TELEGRAM_TOKEN": "t", "TELEGRAM_CHAT_ID": "1",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Subscriptions) != 1 || !cfg.HasSubscription("telegram") {
		t.Fatalf("subscriptions = %v", cfg.Subscriptions)
	}

	if _, err := LoadFrom(lookupFrom(map[string]string{"SUBSCRIPTIONS": "carrier-pigeon"})); err == nil {
		t.Fatal("unknown subscription must be rejected")
	}
	if _, err := LoadFrom(lookupFrom(map[string]string{"SUBSCRIPTIONS": "telegram"})); err == nil {
		t.Fatal("telegram subscription requires credentials")
	}
}

func TestLoadFrom_Digest(t *testing.T) {
	base := map[string]string{"DIGEST_ENABLED": "true", "TELEGRAM_TOKEN": "t", "TELEGRAM_CHAT_ID": "1",
		"FRIGATE_URL": "http://frigate:5000"}

	cfg, err := LoadFrom(lookupFrom(base))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Digest.Interval != time.Hour || !cfg.Digest.SkipEmpty || cfg.Digest.ClipBaseURL != "http://frigate:5000" {
		t.Fatalf("digest defaults = %+v", cfg.Digest)
	}

	base["DIGEST_CLIP_BASE_URL"] = "https://frigate.example.com/"
	cfg, err = LoadFrom(lookupFrom(base))
	if err != nil || cfg.Digest.ClipBaseURL != "https://frigate.example.com" {
		t.Fatalf("clip base = %q, %v", cfg.Digest.ClipBaseURL, err)
	}

	base["DIGEST_CLIP_BASE_URL"] = "frigate.example.com"
	if _, err := LoadFrom(lookupFrom(base)); err == nil {
		t.Fatal("clip base URL without scheme must be rejected")
	}
	delete(base, "TELEGRAM_TOKEN")
	base["DIGEST_CLIP_BASE_URL"] = "https://frigate.example.com"
	if _, err := LoadFrom(lookupFrom(base)); err == nil {
		t.Fatal("digest requires Telegram credentials")
	}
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
		"SUBSCRIPTIONS":      "telegram",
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

func TestLoadFrom_Timezone(t *testing.T) {
	cfg, err := LoadFrom(lookupFrom(map[string]string{}))
	if err != nil || cfg.Location == nil {
		t.Fatalf("default location: %v %v", cfg.Location, err)
	}

	cfg, err = LoadFrom(lookupFrom(map[string]string{"TIMEZONE": "Europe/Berlin"}))
	if err != nil || cfg.Location.String() != "Europe/Berlin" {
		t.Fatalf("TIMEZONE: %v %v", cfg.Location, err)
	}

	cfg, err = LoadFrom(lookupFrom(map[string]string{"TZ": "Asia/Kolkata"}))
	if err != nil || cfg.Location.String() != "Asia/Kolkata" {
		t.Fatalf("TZ fallback: %v %v", cfg.Location, err)
	}

	cfg, _ = LoadFrom(lookupFrom(map[string]string{"TIMEZONE": "Europe/Berlin", "TZ": "Asia/Kolkata"}))
	if cfg.Location.String() != "Europe/Berlin" {
		t.Fatalf("TIMEZONE must win over TZ: %v", cfg.Location)
	}

	if _, err := LoadFrom(lookupFrom(map[string]string{"TIMEZONE": "Mars/Olympus"})); err == nil {
		t.Fatal("invalid zone must be rejected")
	}
}

func TestLoadFrom_DigestBucket(t *testing.T) {
	base := map[string]string{"DIGEST_ENABLED": "true", "TELEGRAM_TOKEN": "t", "TELEGRAM_CHAT_ID": "1"}

	cfg, err := LoadFrom(lookupFrom(base))
	if err != nil || cfg.Digest.BucketSize != 15*time.Minute {
		t.Fatalf("default bucket = %v, %v", cfg.Digest.BucketSize, err)
	}

	base["DIGEST_BUCKET_SECONDS"] = "1800"
	if cfg, err = LoadFrom(lookupFrom(base)); err != nil || cfg.Digest.BucketSize != 30*time.Minute {
		t.Fatalf("bucket = %v, %v", cfg.Digest.BucketSize, err)
	}

	for _, bad := range []string{"0", "-60", "90"} {
		base["DIGEST_BUCKET_SECONDS"] = bad
		if _, err := LoadFrom(lookupFrom(base)); err == nil {
			t.Fatalf("DIGEST_BUCKET_SECONDS=%s must be rejected", bad)
		}
	}
}
