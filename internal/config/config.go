// Package config loads and validates configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // embed the IANA zone database: the distroless image ships none

	"frigate-telegram-poller/internal/domain"
)

// Names of the supported event subscriptions (values of SUBSCRIPTIONS).
const SubscriptionTelegram = "telegram"

type Config struct {
	// Location is the time zone used to display every date/time (logs and messages).
	Location *time.Location
	// Subscriptions lists the enabled event subscriptions. Empty = none.
	Subscriptions []string
	Digest        struct {
		Enabled     bool
		Interval    time.Duration // length of each reporting period
		ClipBaseURL string        // scheme + host used to build clip links
		BucketSize  time.Duration // events are aggregated into time ranges of this size
		SkipEmpty   bool
	}
	Frigate struct {
		URL       string
		VerifyTLS bool
	}
	Telegram struct {
		Token  string
		ChatID string
		APIURL string
	}
	Poller struct {
		Interval        time.Duration
		Overlap         time.Duration
		InitialLookback time.Duration
		MaxRetryAge     time.Duration
		MaxEventAge     time.Duration
	}
	Filter struct {
		Labels  []string // empty = allow all
		Cameras []string // empty = allow all
	}
	DB struct {
		Path      string
		Retention time.Duration // 0 = keep history forever
	}
	Throttle struct {
		MinGap   time.Duration // 0 = disabled
		By       []domain.Dimension
		PerLabel map[string]time.Duration
	}
	HTTPTimeout time.Duration
	Log         struct {
		Level  slog.Level
		Format string // "text" | "json"
	}
}

// HasSubscription reports whether the named subscription is enabled.
func (c Config) HasSubscription(name string) bool {
	for _, s := range c.Subscriptions {
		if s == name {
			return true
		}
	}
	return false
}

// UsesTelegram reports whether anything needs the Telegram client.
func (c Config) UsesTelegram() bool {
	return c.HasSubscription(SubscriptionTelegram) || c.Digest.Enabled
}

// LookupFunc matches os.LookupEnv so tests can inject values.
type LookupFunc func(key string) (string, bool)

// Load reads the process environment.
func Load() (Config, error) { return LoadFrom(os.LookupEnv) }

// LoadFrom reads configuration through lookup and reports all problems at once.
func LoadFrom(lookup LookupFunc) (Config, error) {
	r := &reader{lookup: lookup}
	var c Config

	c.Location = r.location()

	c.Frigate.URL = r.str("FRIGATE_URL", "http://frigate:5000")
	c.Frigate.VerifyTLS = r.boolean("FRIGATE_VERIFY_TLS", true)

	for _, name := range r.csv("SUBSCRIPTIONS", "") {
		name = strings.ToLower(name)
		switch name {
		case SubscriptionTelegram:
			if !c.HasSubscription(name) {
				c.Subscriptions = append(c.Subscriptions, name)
			}
		default:
			r.errs = append(r.errs, fmt.Errorf("SUBSCRIPTIONS: unknown subscription %q (supported: %s)", name, SubscriptionTelegram))
		}
	}

	c.Digest.Enabled = r.boolean("DIGEST_ENABLED", false)
	c.Digest.Interval = r.seconds("DIGEST_INTERVAL_SECONDS", time.Hour)
	c.Digest.ClipBaseURL = strings.TrimRight(r.str("DIGEST_CLIP_BASE_URL", c.Frigate.URL), "/")
	c.Digest.BucketSize = r.seconds("DIGEST_BUCKET_SECONDS", 15*time.Minute)
	c.Digest.SkipEmpty = r.boolean("DIGEST_SKIP_EMPTY", true)

	c.Telegram.Token = r.str("TELEGRAM_TOKEN", "")
	c.Telegram.ChatID = r.str("TELEGRAM_CHAT_ID", "")
	c.Telegram.APIURL = r.str("TELEGRAM_API_URL", "https://api.telegram.org")

	c.Poller.Interval = r.seconds("POLL_INTERVAL", 10*time.Second)
	c.Poller.Overlap = r.seconds("OVERLAP_SECONDS", 30*time.Second)
	c.Poller.InitialLookback = r.seconds("INITIAL_LOOKBACK_SECONDS", 300*time.Second)
	c.Poller.MaxRetryAge = r.seconds("MAX_RETRY_SECONDS", 600*time.Second)
	c.Poller.MaxEventAge = r.seconds("MAX_EVENT_SECONDS", 600*time.Second)

	c.Filter.Labels = r.csv("ALLOWED_LABELS", "person,car")
	c.Filter.Cameras = r.csv("ALLOWED_CAMERAS", "")

	c.DB.Path = r.str("DB_PATH", "/data/poller.db")
	c.DB.Retention = r.hours("DB_RETENTION_HOURS", 720*time.Hour)

	c.Throttle.MinGap = r.seconds("THROTTLE_SECONDS", 0)
	c.Throttle.By = r.dimensions("THROTTLE_BY", "label,sub_label")
	c.Throttle.PerLabel = r.labelSeconds("THROTTLE_PER_LABEL")
	c.HTTPTimeout = r.seconds("HTTP_TIMEOUT_SECONDS", 15*time.Second)

	levelStr := r.str("LOG_LEVEL", "INFO")
	lvl, err := parseLevel(levelStr)
	if err != nil {
		r.errs = append(r.errs, err)
	}
	c.Log.Level = lvl
	c.Log.Format = strings.ToLower(r.str("LOG_FORMAT", "text"))

	c.validate(r)
	if len(r.errs) > 0 {
		return Config{}, fmt.Errorf("invalid configuration: %w", errors.Join(r.errs...))
	}
	return c, nil
}

func (c Config) validate(r *reader) {
	add := func(format string, a ...any) { r.errs = append(r.errs, fmt.Errorf(format, a...)) }

	if u, err := url.Parse(c.Frigate.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		add("FRIGATE_URL %q must be an http(s) URL", c.Frigate.URL)
	}
	if c.UsesTelegram() {
		if c.Telegram.Token == "" {
			add("TELEGRAM_TOKEN is required when the telegram subscription or the digest is enabled")
		}
		if c.Telegram.ChatID == "" {
			add("TELEGRAM_CHAT_ID is required when the telegram subscription or the digest is enabled")
		}
	}
	if c.Digest.Enabled {
		if c.Digest.Interval <= 0 {
			add("DIGEST_INTERVAL_SECONDS must be > 0")
		}
		if u, err := url.Parse(c.Digest.ClipBaseURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			add("DIGEST_CLIP_BASE_URL %q must be an http(s) URL", c.Digest.ClipBaseURL)
		}
		if c.Digest.BucketSize <= 0 || c.Digest.BucketSize%time.Minute != 0 {
			add("DIGEST_BUCKET_SECONDS must be a positive multiple of 60")
		}
		if c.DB.Retention > 0 && c.Digest.Interval > c.DB.Retention {
			add("DB_RETENTION_HOURS must be longer than DIGEST_INTERVAL_SECONDS")
		}
	}
	if c.Poller.Interval <= 0 {
		add("POLL_INTERVAL must be > 0")
	}
	if c.Poller.Overlap < 0 || c.Poller.InitialLookback < 0 || c.Poller.MaxRetryAge < 0 || c.Poller.MaxEventAge < 0 {
		add("OVERLAP_SECONDS, INITIAL_LOOKBACK_SECONDS, MAX_RETRY_SECONDS and MAX_EVENT_SECONDS must be >= 0")
	}
	if c.HTTPTimeout <= 0 {
		add("HTTP_TIMEOUT_SECONDS must be > 0")
	}
	if c.DB.Path == "" {
		add("DB_PATH must not be empty")
	}
	if c.DB.Retention < 0 {
		add("DB_RETENTION_HOURS must be >= 0")
	}
	if c.Throttle.MinGap < 0 {
		add("THROTTLE_SECONDS must be >= 0")
	}
	if (c.Throttle.MinGap > 0 || len(c.Throttle.PerLabel) > 0) && len(c.Throttle.By) == 0 {
		add("THROTTLE_BY must list at least one of label, sub_label, camera when throttling is enabled")
	}
	maxGap := c.Throttle.MinGap
	for _, g := range c.Throttle.PerLabel {
		if g > maxGap {
			maxGap = g
		}
	}
	if c.DB.Retention > 0 && maxGap > c.DB.Retention {
		add("DB_RETENTION_HOURS must be longer than the largest throttle gap")
	}
	if c.Log.Format != "text" && c.Log.Format != "json" {
		add("LOG_FORMAT %q must be \"text\" or \"json\"", c.Log.Format)
	}
}

type reader struct {
	lookup LookupFunc
	errs   []error
}

func (r *reader) str(name, def string) string {
	if v, ok := r.lookup(name); ok {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return def
}

func (r *reader) boolean(name string, def bool) bool {
	raw := strings.ToLower(r.str(name, ""))
	switch raw {
	case "":
		return def
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	r.errs = append(r.errs, fmt.Errorf("%s=%q is not a valid boolean", name, raw))
	return def
}

func (r *reader) seconds(name string, def time.Duration) time.Duration {
	raw := r.str(name, "")
	if raw == "" {
		return def
	}
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		r.errs = append(r.errs, fmt.Errorf("%s=%q is not a number of seconds", name, raw))
		return def
	}
	return time.Duration(f * float64(time.Second))
}

// location resolves TIMEZONE (an IANA name such as "Europe/Berlin"), falling back
// to the TZ variable and finally to the process' local zone (UTC in containers).
func (r *reader) location() *time.Location {
	name := r.str("TIMEZONE", r.str("TZ", ""))
	if name == "" {
		return time.Local
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		r.errs = append(r.errs, fmt.Errorf("TIMEZONE %q is not a valid IANA time zone (e.g. Europe/Berlin)", name))
		return time.Local
	}
	return loc
}

func (r *reader) hours(name string, def time.Duration) time.Duration {
	raw := r.str(name, "")
	if raw == "" {
		return def
	}
	f, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		r.errs = append(r.errs, fmt.Errorf("%s=%q is not a number of hours", name, raw))
		return def
	}
	return time.Duration(f * float64(time.Hour))
}

// dimensions parses a comma-separated list such as "label,sub_label".
func (r *reader) dimensions(name, def string) []domain.Dimension {
	var out []domain.Dimension
	seen := map[domain.Dimension]bool{}
	for _, item := range r.csv(name, def) {
		d, err := domain.ParseDimension(item)
		if err != nil {
			r.errs = append(r.errs, fmt.Errorf("%s: %w", name, err))
			continue
		}
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

// labelSeconds parses "person:60,car:300" into per-label durations.
func (r *reader) labelSeconds(name string) map[string]time.Duration {
	out := map[string]time.Duration{}
	for _, item := range r.csv(name, "") {
		label, secs, ok := strings.Cut(item, ":")
		label, secs = strings.TrimSpace(label), strings.TrimSpace(secs)
		f, err := strconv.ParseFloat(secs, 64)
		if !ok || label == "" || err != nil || f < 0 {
			r.errs = append(r.errs, fmt.Errorf("%s: %q must look like label:seconds", name, item))
			continue
		}
		out[label] = time.Duration(f * float64(time.Second))
	}
	return out
}

// csv treats a variable that is set-but-empty as "empty list" (allow all),
// and an unset variable as the default.
func (r *reader) csv(name, def string) []string {
	raw := def
	if v, ok := r.lookup(name); ok {
		raw = v
	}
	var out []string
	for _, item := range strings.Split(raw, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out
}

func parseLevel(s string) (slog.Level, error) {
	switch strings.ToUpper(s) {
	case "DEBUG":
		return slog.LevelDebug, nil
	case "INFO":
		return slog.LevelInfo, nil
	case "WARN", "WARNING":
		return slog.LevelWarn, nil
	case "ERROR":
		return slog.LevelError, nil
	}
	return slog.LevelInfo, fmt.Errorf("LOG_LEVEL %q must be DEBUG, INFO, WARN or ERROR", s)
}
