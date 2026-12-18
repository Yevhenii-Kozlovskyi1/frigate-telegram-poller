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
)

type Config struct {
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
	}
	Filter struct {
		Labels  []string // empty = allow all
		Cameras []string // empty = allow all
	}
	StateFile   string
	HTTPTimeout time.Duration
	Log         struct {
		Level  slog.Level
		Format string // "text" | "json"
	}
}

// LookupFunc matches os.LookupEnv so tests can inject values.
type LookupFunc func(key string) (string, bool)

// Load reads the process environment.
func Load() (Config, error) { return LoadFrom(os.LookupEnv) }

// LoadFrom reads configuration through lookup and reports all problems at once.
func LoadFrom(lookup LookupFunc) (Config, error) {
	r := &reader{lookup: lookup}
	var c Config

	c.Frigate.URL = r.str("FRIGATE_URL", "http://frigate:5000")
	c.Frigate.VerifyTLS = r.boolean("FRIGATE_VERIFY_TLS", true)

	c.Telegram.Token = r.str("TELEGRAM_TOKEN", "")
	c.Telegram.ChatID = r.str("TELEGRAM_CHAT_ID", "")
	c.Telegram.APIURL = r.str("TELEGRAM_API_URL", "https://api.telegram.org")

	c.Poller.Interval = r.seconds("POLL_INTERVAL", 10*time.Second)
	c.Poller.Overlap = r.seconds("OVERLAP_SECONDS", 30*time.Second)
	c.Poller.InitialLookback = r.seconds("INITIAL_LOOKBACK_SECONDS", 300*time.Second)
	c.Poller.MaxRetryAge = r.seconds("MAX_RETRY_SECONDS", 600*time.Second)

	c.Filter.Labels = r.csv("ALLOWED_LABELS", "")
	c.Filter.Cameras = r.csv("ALLOWED_CAMERAS", "")

	c.StateFile = r.str("STATE_FILE", "/data/poller_state.json")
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
	if c.Telegram.Token == "" {
		add("TELEGRAM_TOKEN is required")
	}
	if c.Telegram.ChatID == "" {
		add("TELEGRAM_CHAT_ID is required")
	}
	if c.Poller.Interval <= 0 {
		add("POLL_INTERVAL must be > 0")
	}
	if c.Poller.Overlap < 0 || c.Poller.InitialLookback < 0 || c.Poller.MaxRetryAge < 0 {
		add("OVERLAP_SECONDS, INITIAL_LOOKBACK_SECONDS and MAX_RETRY_SECONDS must be >= 0")
	}
	if c.HTTPTimeout <= 0 {
		add("HTTP_TIMEOUT_SECONDS must be > 0")
	}
	if c.StateFile == "" {
		add("STATE_FILE must not be empty")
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
