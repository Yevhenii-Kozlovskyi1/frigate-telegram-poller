// Command poller wires the layers together and runs the polling loop and,
// optionally, the digest job. This is the only place that knows about
// concrete implementations.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"frigate-telegram-poller/internal/config"
	"frigate-telegram-poller/internal/domain"
	"frigate-telegram-poller/internal/infra/frigate"
	"frigate-telegram-poller/internal/infra/httpx"
	"frigate-telegram-poller/internal/infra/storage"
	"frigate-telegram-poller/internal/infra/telegram"
	"frigate-telegram-poller/internal/service"
)

// version is overridden at build time: -ldflags "-X main.version=1.2.3"
var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "fatal:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log := newLogger(cfg)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Infrastructure
	frigateHTTP := httpx.NewClient(httpx.Options{
		Timeout:            cfg.HTTPTimeout,
		InsecureSkipVerify: !cfg.Frigate.VerifyTLS,
		MaxRetries:         3,
		Backoff:            500 * time.Millisecond,
	})
	source := frigate.NewClient(cfg.Frigate.URL, frigateHTTP, log)

	store, err := storage.OpenSQLite(ctx, cfg.DB.Path)
	if err != nil {
		return err
	}
	defer store.Close()

	// The Telegram client is only built when something uses it.
	var tg *telegram.Notifier
	if cfg.UsesTelegram() {
		tg = telegram.New(cfg.Telegram.APIURL, cfg.Telegram.Token, cfg.Telegram.ChatID,
			httpx.NewClient(httpx.Options{
				Timeout:    cfg.HTTPTimeout,
				MaxRetries: 3,
				Backoff:    500 * time.Millisecond,
			}),
			telegram.WithLocation(cfg.Location))
	}

	// Event subscriptions: only the ones enabled in configuration are created.
	var subs []domain.Subscription
	for _, name := range cfg.Subscriptions {
		switch name {
		case config.SubscriptionTelegram:
			throttle := service.NewThrottle(store, name, service.ThrottleOptions{
				MinGap:   cfg.Throttle.MinGap,
				By:       cfg.Throttle.By,
				PerLabel: cfg.Throttle.PerLabel,
			})
			subs = append(subs, service.NewNotifySubscription(name, tg, throttle))
		}
	}

	// Application
	poller := service.NewPoller(
		source,
		store, // EventStore
		store, // DeliveryLog
		store, // CheckpointStore
		subs,
		service.NewAttributeFilter(cfg.Filter.Labels, cfg.Filter.Cameras),
		service.Options{
			PollInterval:    cfg.Poller.Interval,
			Overlap:         cfg.Poller.Overlap,
			InitialLookback: cfg.Poller.InitialLookback,
			MaxRetryAge:     cfg.Poller.MaxRetryAge,
			MaxEventAge:     cfg.Poller.MaxEventAge,
			Retention:       cfg.DB.Retention,
		},
		log,
	)

	// The digest job runs next to the poller, independently of it.
	var wg sync.WaitGroup
	if cfg.Digest.Enabled {
		job := service.NewDigestJob(store, store, tg, service.DigestOptions{
			Interval:    cfg.Digest.Interval,
			ClipBaseURL: cfg.Digest.ClipBaseURL,
			SkipEmpty:   cfg.Digest.SkipEmpty,
			BucketSize:  cfg.Digest.BucketSize,
			Location:    cfg.Location,
		}, log)
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = job.Run(ctx)
		}()
	}

	log.Info("starting frigate-telegram-poller",
		"version", version,
		"frigate_url", cfg.Frigate.URL,
		"poll_interval", cfg.Poller.Interval,
		"overlap", cfg.Poller.Overlap,
		"allowed_labels", cfg.Filter.Labels,
		"allowed_cameras", cfg.Filter.Cameras,
		"db_path", cfg.DB.Path,
		"subscriptions", cfg.Subscriptions,
		"throttle_gap", cfg.Throttle.MinGap,
		"throttle_by", cfg.Throttle.By,
		"throttle_per_label", cfg.Throttle.PerLabel,
		"digest_enabled", cfg.Digest.Enabled,
		"digest_interval", cfg.Digest.Interval,
		"digest_bucket", cfg.Digest.BucketSize,
		"timezone", cfg.Location.String(),
		"verify_tls", cfg.Frigate.VerifyTLS,
	)
	if len(subs) == 0 && !cfg.Digest.Enabled {
		log.Warn("no subscriptions and no digest enabled: events are only stored; set SUBSCRIPTIONS and/or DIGEST_ENABLED")
	}

	err = poller.Run(ctx)
	stop() // make sure the digest job stops too
	wg.Wait()
	return err
}

func newLogger(cfg config.Config) *slog.Logger {
	loc := cfg.Location
	opts := &slog.HandlerOptions{
		Level: cfg.Log.Level,
		// Show every timestamp (the log time and time-valued fields) in the configured zone.
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Value.Kind() == slog.KindTime {
				a.Value = slog.TimeValue(a.Value.Time().In(loc))
			}
			return a
		},
	}
	var h slog.Handler = slog.NewTextHandler(os.Stdout, opts)
	if cfg.Log.Format == "json" {
		h = slog.NewJSONHandler(os.Stdout, opts)
	}
	return slog.New(h)
}
