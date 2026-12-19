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
	MaxRetryAge     time.Duration // stop retrying failed handling after this age
	// MaxEventAge is the longest event duration you expect. The checkpoint is
	// allowed to trail "now" by this much (and no more), so quiet periods do not
	// make the query window grow forever. Frigate filters by event start time, so
	// the checkpoint must not get closer to "now" than the longest event, or an
	// event that is still in progress could be missed. 0 disables the floor.
	MaxEventAge time.Duration
	Retention   time.Duration // how long events/history are kept; 0 = forever
}

// Poller syncs events from an EventSource, stores them, and hands each one to
// every enabled Subscription. Subscriptions decide on their own what to do.
//
// Pipeline per event:  Filter -> store -> for each Subscription: Handle -> record outcome
type Poller struct {
	source      domain.EventSource
	events      domain.EventStore
	deliveries  domain.DeliveryLog
	checkpoints domain.CheckpointStore
	subs        []domain.Subscription
	filter      domain.Filter
	opts        Options
	log         *slog.Logger
	now         func() time.Time

	checkpoint time.Time
	loaded     bool
	lastPrune  time.Time
}

func NewPoller(
	source domain.EventSource,
	events domain.EventStore,
	deliveries domain.DeliveryLog,
	checkpoints domain.CheckpointStore,
	subs []domain.Subscription,
	filter domain.Filter,
	opts Options,
	log *slog.Logger,
) *Poller {
	return &Poller{
		source:      source,
		events:      events,
		deliveries:  deliveries,
		checkpoints: checkpoints,
		subs:        subs,
		filter:      filter,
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

// PollOnce runs a single fetch -> store -> dispatch -> persist cycle.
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

	fetched, err := p.source.ListEvents(ctx, after, now)
	if err != nil {
		// Checkpoint untouched: the same window is retried next cycle.
		return fmt.Errorf("fetch events: %w", err)
	}
	p.log.Debug("fetched events", "count", len(fetched))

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

	for _, ev := range fetched {
		maxSeen = latest(maxSeen, ev.EndTime, ev.StartTime)
		log := p.log.With("event_id", ev.ID, "camera", ev.Camera, "label", ev.Label, "sub_label", ev.SubLabel)

		if ev.ID == "" {
			log.Debug("skip: missing event id")
			continue
		}
		if ok, reason := p.filter.Allow(ev); !ok {
			log.Debug("skip: filtered out", "reason", reason)
			continue
		}

		stored, err := p.events.Exists(ctx, ev.ID)
		if err != nil {
			retryLater(log, ev, "event lookup failed", err)
			continue
		}
		if !stored {
			if err := p.events.Save(ctx, ev, p.now()); err != nil {
				retryLater(log, ev, "could not store event", err)
				continue
			}
			log.Debug("event stored")
		}

		for _, sub := range p.subs {
			p.dispatch(ctx, sub, ev, log, retryLater)
		}
	}

	next := maxSeen
	if !holdAt.IsZero() && holdAt.Before(next) {
		next = holdAt // do not advance past an event we still have to handle
	}
	if holdAt.IsZero() && p.opts.MaxEventAge > 0 {
		// Jump forward only in steps of >= 1 minute to avoid a database write every cycle.
		if floor := now.Add(-p.opts.MaxEventAge); floor.Sub(next) >= time.Minute {
			next = floor
		}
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

// dispatch hands one event to one subscription, unless that subscription has
// already handled it, and records the outcome.
func (p *Poller) dispatch(
	ctx context.Context,
	sub domain.Subscription,
	ev domain.Event,
	evLog *slog.Logger,
	retryLater func(*slog.Logger, domain.Event, string, error),
) {
	subLog := evLog.With("subscription", sub.Name())

	handled, err := p.deliveries.IsHandled(ctx, ev.ID, sub.Name())
	if err != nil {
		retryLater(subLog, ev, "delivery lookup failed", err)
		return
	}
	if handled {
		subLog.Debug("skip: already handled")
		return
	}

	out, err := sub.Handle(ctx, ev)
	if err != nil {
		retryLater(subLog, ev, "subscription failed", err)
		return
	}

	status := domain.DeliverySkipped
	if out.Delivered {
		status = domain.DeliverySent
		subLog.Info("event delivered")
	} else {
		subLog.Info("event skipped by subscription", "reason", out.Reason)
	}

	rec := domain.Delivery{EventID: ev.ID, Subscription: sub.Name(), Status: status, Reason: out.Reason, At: p.now()}
	if err := p.deliveries.RecordDelivery(ctx, rec); err != nil {
		if out.Delivered {
			// Delivered but not recorded: do not hold the checkpoint (that would
			// guarantee a duplicate); just make the problem visible.
			subLog.Error("event delivered but could not be recorded; a duplicate is possible", "error", err)
			return
		}
		retryLater(subLog, ev, "could not record skipped delivery", err)
	}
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

// maybePrune deletes old events at most once an hour.
func (p *Poller) maybePrune(ctx context.Context) {
	if p.opts.Retention <= 0 {
		return
	}
	now := p.now()
	if !p.lastPrune.IsZero() && now.Sub(p.lastPrune) < time.Hour {
		return
	}
	p.lastPrune = now
	n, err := p.events.Prune(ctx, now.Add(-p.opts.Retention))
	if err != nil {
		p.log.Error("prune failed", "error", err)
		return
	}
	p.log.Debug("pruned", "deleted_events", n, "retention", p.opts.Retention)
}

func latest(base time.Time, candidates ...time.Time) time.Time {
	for _, c := range candidates {
		if c.After(base) {
			base = c
		}
	}
	return base
}
