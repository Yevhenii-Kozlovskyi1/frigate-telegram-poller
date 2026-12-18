// Package service contains the application use-cases. It depends only on
// the domain ports, never on concrete infrastructure.
package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"frigate-telegram-poller/internal/domain"
)

type Options struct {
	PollInterval    time.Duration
	Overlap         time.Duration // re-read window before the checkpoint
	InitialLookback time.Duration // used when there is no saved checkpoint
	MaxRetryAge     time.Duration // stop retrying failed deliveries after this age
	Retention       time.Duration // how long history is kept; 0 = forever
}

// Poller syncs events from an EventSource and, for events that pass the
// filter and the gate, hands them to a Notifier.
//
// Pipeline per event:  dedup -> Filter (stateless) -> Gate (stateful) -> Notifier -> record
type Poller struct {
	source      domain.EventSource
	notifier    domain.Notifier
	checkpoints domain.CheckpointStore
	history     domain.ProcessedLog
	filter      domain.Filter
	gate        domain.Gate
	opts        Options
	log         *slog.Logger
	now         func() time.Time

	checkpoint time.Time
	loaded     bool
	lastPrune  time.Time
}

func NewPoller(
	source domain.EventSource,
	notifier domain.Notifier,
	checkpoints domain.CheckpointStore,
	history domain.ProcessedLog,
	filter domain.Filter,
	gate domain.Gate,
	opts Options,
	log *slog.Logger,
) *Poller {
	return &Poller{
		source:      source,
		notifier:    notifier,
		checkpoints: checkpoints,
		history:     history,
		filter:      filter,
		gate:        gate,
		opts:        opts,
		log:         log,
		now:         time.Now,
	}
}

// Run polls until ctx is cancelled. It returns nil on a clean shutdown.
func (p *Poller) Run(ctx context.Context) error {
	p.loadCheckpoint(ctx)

	for {
		p.maybePrune(ctx)
		if err := p.PollOnce(ctx); err != nil && ctx.Err() == nil {
			p.log.Error("poll cycle failed", "error", err)
		}

		timer := time.NewTimer(p.opts.PollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			p.log.Info("poller stopped")
			return nil
		case <-timer.C:
		}
	}
}

// PollOnce runs a single fetch -> process -> persist cycle.
func (p *Poller) PollOnce(ctx context.Context) error {
	if !p.loaded {
		p.loadCheckpoint(ctx)
	}

	now := p.now()
	checkpoint := p.checkpoint
	after := checkpoint.Add(-p.opts.Overlap)
	if after.Before(time.Unix(0, 0)) {
		after = time.Unix(0, 0)
	}
	p.log.Debug("poll cycle", "checkpoint", checkpoint, "after", after, "before", now)

	events, err := p.source.ListEvents(ctx, after, now)
	if err != nil {
		// Checkpoint untouched: the same window is retried next cycle.
		return fmt.Errorf("fetch events: %w", err)
	}
	p.log.Debug("fetched events", "count", len(events))

	maxSeen := checkpoint
	var holdAt time.Time // earliest start of an event we still need to (re)try

	retryLater := func(log *slog.Logger, ev domain.Event, msg string, err error) {
		if !ev.StartTime.IsZero() && now.Sub(ev.StartTime) > p.opts.MaxRetryAge {
			log.Error(msg+"; giving up, event is too old", "error", err, "max_retry_age", p.opts.MaxRetryAge)
			return
		}
		log.Warn(msg+"; will retry next cycle", "error", err)
		if !ev.StartTime.IsZero() && (holdAt.IsZero() || ev.StartTime.Before(holdAt)) {
			holdAt = ev.StartTime
		}
	}

	for _, ev := range events {
		maxSeen = latest(maxSeen, ev.EndTime, ev.StartTime)
		log := p.log.With("event_id", ev.ID, "camera", ev.Camera, "label", ev.Label, "sub_label", ev.SubLabel)

		if ev.ID == "" {
			log.Debug("skip: missing event id")
			continue
		}
		done, err := p.history.IsProcessed(ctx, ev.ID)
		if err != nil {
			retryLater(log, ev, "history lookup failed", err)
			continue
		}
		if done {
			log.Debug("skip: already processed")
			continue
		}
		if ok, reason := p.filter.Allow(ev); !ok {
			log.Debug("skip: filtered out", "reason", reason)
			continue
		}

		allowed, reason, err := p.gate.Allow(ctx, ev, now)
		if err != nil {
			retryLater(log, ev, "gate check failed", err)
			continue
		}
		if !allowed {
			log.Info("notification skipped by gate", "reason", reason)
			// Record it, otherwise the overlap window would re-evaluate the event
			// later, when the gap has elapsed, and send a stale notification.
			if err := p.history.Record(ctx, domain.NewRecord(ev, domain.StatusSkipped, reason, p.now())); err != nil {
				retryLater(log, ev, "could not record skipped event", err)
			}
			continue
		}

		if err := p.notifier.Notify(ctx, ev); err != nil {
			retryLater(log, ev, "notification failed", err)
			continue
		}
		log.Info("notification sent")
		if err := p.history.Record(ctx, domain.NewRecord(ev, domain.StatusSent, "", p.now())); err != nil {
			// Delivered but not recorded: do not hold the checkpoint (that would
			// guarantee a duplicate); just make the problem visible.
			log.Error("notification sent but could not be recorded; a duplicate is possible", "error", err)
		}
	}

	next := maxSeen
	if !holdAt.IsZero() && holdAt.Before(next) {
		next = holdAt // do not advance past an event we still have to handle
	}
	if next.After(checkpoint) {
		p.log.Debug("advancing checkpoint", "from", checkpoint, "to", next)
		if err := p.checkpoints.SetCheckpoint(ctx, next); err != nil {
			return fmt.Errorf("persist checkpoint: %w", err)
		}
		p.checkpoint = next
	}
	return nil
}

func (p *Poller) loadCheckpoint(ctx context.Context) {
	cp, err := p.checkpoints.Checkpoint(ctx)
	switch {
	case err == nil:
		p.checkpoint = cp
		p.log.Debug("checkpoint loaded", "checkpoint", cp)
	case errors.Is(err, domain.ErrNotFound):
		p.log.Info("no saved checkpoint; starting with initial lookback", "lookback", p.opts.InitialLookback)
	default:
		p.log.Error("could not load checkpoint; starting with initial lookback", "error", err)
	}

	if p.checkpoint.IsZero() {
		cp := p.now().Add(-p.opts.InitialLookback)
		if cp.Before(time.Unix(0, 0)) {
			cp = time.Unix(0, 0)
		}
		p.checkpoint = cp
	}
	p.loaded = true
}

// maybePrune deletes old history at most once an hour.
func (p *Poller) maybePrune(ctx context.Context) {
	if p.opts.Retention <= 0 {
		return
	}
	now := p.now()
	if !p.lastPrune.IsZero() && now.Sub(p.lastPrune) < time.Hour {
		return
	}
	p.lastPrune = now
	n, err := p.history.Prune(ctx, now.Add(-p.opts.Retention))
	if err != nil {
		p.log.Error("history prune failed", "error", err)
		return
	}
	p.log.Debug("history pruned", "deleted", n, "retention", p.opts.Retention)
}

func latest(base time.Time, candidates ...time.Time) time.Time {
	for _, c := range candidates {
		if c.After(base) {
			base = c
		}
	}
	return base
}
