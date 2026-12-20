package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"frigate-telegram-poller/internal/domain"
)

const (
	digestJobName = "digest"
	// digestSafetyLag keeps the window end slightly in the past so an event the
	// poller is storing right now cannot fall between two windows.
	digestSafetyLag = 5 * time.Second
)

type DigestOptions struct {
	Interval    time.Duration // length of each reporting period
	ClipBaseURL string        // scheme + host[:port], e.g. https://192.168.1.129:8971
	SkipEmpty   bool          // do not publish a digest for a period without events
	BucketSize  time.Duration // events are aggregated into time ranges of this size (default 15m)
	Location    *time.Location // buckets are aligned to this zone's clock (default UTC)
}

// DigestJob periodically publishes a summary of the events stored since the
// previous digest. It runs independently of the poller and only reads from the
// event store, so it can be started, stopped or moved to its own process
// without touching the polling code.
type DigestJob struct {
	events    domain.EventStore
	state     domain.JobStateStore
	publisher domain.DigestPublisher
	opts      DigestOptions
	log       *slog.Logger
	now       func() time.Time

	last time.Time // end of the previously reported window
}

func NewDigestJob(
	events domain.EventStore,
	state domain.JobStateStore,
	publisher domain.DigestPublisher,
	opts DigestOptions,
	log *slog.Logger,
) *DigestJob {
	if opts.BucketSize <= 0 {
		opts.BucketSize = 15 * time.Minute
	}
	if opts.Location == nil {
		opts.Location = time.UTC
	}
	return &DigestJob{events: events, state: state, publisher: publisher, opts: opts, log: log, now: time.Now}
}

// Run publishes a digest every opts.Interval until ctx is cancelled.
func (j *DigestJob) Run(ctx context.Context) error {
	j.loadLast(ctx)
	j.log.Info("digest job started", "interval", j.opts.Interval, "window_start", j.last)

	retryDelay := min(j.opts.Interval, time.Minute)
	for {
		wait := j.last.Add(j.opts.Interval + digestSafetyLag).Sub(j.now())
		if !sleep(ctx, max(wait, 0)) {
			j.log.Info("digest job stopped")
			return nil
		}
		if err := j.RunOnce(ctx); err != nil && ctx.Err() == nil {
			j.log.Error("digest failed; will retry", "error", err, "retry_in", retryDelay)
			if !sleep(ctx, retryDelay) {
				j.log.Info("digest job stopped")
				return nil
			}
		}
	}
}

// loadLast restores the start of the current window. On the very first start
// the window begins now, so no historical backlog is published.
func (j *DigestJob) loadLast(ctx context.Context) {
	last, err := j.state.LastRun(ctx, digestJobName)
	switch {
	case err == nil:
		j.last = last
	case errors.Is(err, domain.ErrNotFound):
		j.last = j.now()
		j.persist(ctx, j.last)
	default:
		j.log.Error("could not load digest state; starting window now", "error", err)
		j.last = j.now()
	}
}

// RunOnce reports on [last, now-lag) and, on success, moves the window forward.
func (j *DigestJob) RunOnce(ctx context.Context) error {
	from := j.last
	to := j.now().Add(-digestSafetyLag)
	if !to.After(from) {
		return nil
	}

	stored, err := j.events.ListCreatedBetween(ctx, from, to)
	if err != nil {
		return fmt.Errorf("list events: %w", err)
	}

	if len(stored) == 0 && j.opts.SkipEmpty {
		j.log.Debug("digest: no events in period; nothing to publish", "from", from, "to", to)
		j.advance(ctx, to)
		return nil
	}

	d := buildDigest(from, to, stored, j.clipURL, j.opts.BucketSize, j.opts.Location)
	if err := j.publisher.PublishDigest(ctx, d); err != nil {
		return fmt.Errorf("publish digest: %w", err)
	}
	j.log.Info("digest published", "events", len(stored), "from", from, "to", to)
	j.advance(ctx, to)
	return nil
}

func (j *DigestJob) advance(ctx context.Context, to time.Time) {
	j.last = to
	j.persist(ctx, to)
}

func (j *DigestJob) persist(ctx context.Context, t time.Time) {
	if err := j.state.SetLastRun(ctx, digestJobName, t); err != nil {
		j.log.Error("could not persist digest state", "error", err)
	}
}

func (j *DigestJob) clipURL(ev domain.Event) string {
	if !ev.HasClip || j.opts.ClipBaseURL == "" {
		return ""
	}
	// HLS playback (works in Safari and where MP4 playback is problematic).
	return strings.TrimRight(j.opts.ClipBaseURL, "/") + "/vod/event/" + url.PathEscape(ev.ID) + "/master.m3u8"
}

// sleep waits for d or until ctx is cancelled; it returns false if cancelled.
func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
