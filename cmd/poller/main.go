// Command poller wires the layers together and runs the polling loop.
// This is the only place that knows about concrete implementations.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"frigate-telegram-poller/internal/config"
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
	telegramHTTP := httpx.NewClient(httpx.Options{
		Timeout:    cfg.HTTPTimeout,
		MaxRetries: 3,
		Backoff:    500 * time.Millisecond,
	})

	source := frigate.NewClient(cfg.Frigate.URL, frigateHTTP, log)
	notifier := telegram.New(cfg.Telegram.APIURL, cfg.Telegram.Token, cfg.Telegram.ChatID, telegramHTTP)
	store, err := storage.OpenSQLite(ctx, cfg.DB.Path)
	if err != nil {
		return err
	}
	defer store.Close()

	// Application
	poller := service.NewPoller(
		source,
		notifier,
		store, // CheckpointStore
		store, // ProcessedLog
		service.NewAttributeFilter(cfg.Filter.Labels, cfg.Filter.Cameras),
		service.NewThrottle(store, service.ThrottleOptions{
			MinGap:   cfg.Throttle.MinGap,
			By:       cfg.Throttle.By,
			PerLabel: cfg.Throttle.PerLabel,
		}),
		service.Options{
			PollInterval:    cfg.Poller.Interval,
			Overlap:         cfg.Poller.Overlap,
			InitialLookback: cfg.Poller.InitialLookback,
			MaxRetryAge:     cfg.Poller.MaxRetryAge,
			Retention:       cfg.DB.Retention,
		},
		log,
	)

	log.Info("starting frigate-telegram-poller",
		"version", version,
		"frigate_url", cfg.Frigate.URL,
		"poll_interval", cfg.Poller.Interval,
		"overlap", cfg.Poller.Overlap,
		"allowed_labels", cfg.Filter.Labels,
		"allowed_cameras", cfg.Filter.Cameras,
		"db_path", cfg.DB.Path,
		"throttle_gap", cfg.Throttle.MinGap,
		"throttle_by", cfg.Throttle.By,
		"throttle_per_label", cfg.Throttle.PerLabel,
		"verify_tls", cfg.Frigate.VerifyTLS,
	)
	return poller.Run(ctx)
}

func newLogger(cfg config.Config) *slog.Logger {
	opts := &slog.HandlerOptions{Level: cfg.Log.Level}
	var h slog.Handler = slog.NewTextHandler(os.Stdout, opts)
	if cfg.Log.Format == "json" {
		h = slog.NewJSONHandler(os.Stdout, opts)
	}
	return slog.New(h)
}
