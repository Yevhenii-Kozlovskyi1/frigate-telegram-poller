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
	InitialLookback time.Duration // used when there is no saved state
	MaxRetryAge     time.Duration // stop retrying failed deliveries after this age
}

// Poller syncs events from an EventSource and hands eligible, not-yet-sent
// ones to a Notifier.
type Poller struct {
	source   domain.EventSource
	notifier domain.Notifier
	store    domain.StateStore
	filter   domain.Filter
	opts     Options
	log      *slog.Logger
	now      func() time.Time

	state  domain.State
	loaded bool
}

func NewPoller(
	source domain.EventSource,
	notifier domain.Notifier,
	store domain.StateStore,
	filter domain.Filter,
	opts Options,
	log *slog.Logger,
) *Poller {
	return &Poller{
		source:   source,
		notifier: notifier,
		store:    store,
		filter:   filter,
		opts:     opts,
		log:      log,
		now:      time.Now,
	}
}

// Run polls until ctx is cancelled. It returns nil on a clean shutdown.
func (p *Poller) Run(ctx context.Context) error {
	p.loadState(ctx)

	for {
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

// PollOnce runs a single fetch -> filter -> notify -> persist cycle.
func (p *Poller) PollOnce(ctx context.Context) error {
	if !p.loaded {
		p.loadState(ctx)
	}

	now := p.now()
	checkpoint := p.state.Checkpoint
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

	sent := p.state.SentSet()
	maxSeen := checkpoint
	var holdAt time.Time // earliest start of a delivery that failed but is still worth retrying

	for _, ev := range events {
		maxSeen = latest(maxSeen, ev.EndTime, ev.StartTime)
		log := p.log.With("event_id", ev.ID, "camera", ev.Camera, "label", ev.Label)

		if _, dup := sent[ev.ID]; dup {
			log.Debug("skip: already sent")
			continue
		}
		if ok, reason := p.filter.Allow(ev); !ok {
			log.Debug("skip: filtered out", "reason", reason)
			continue
		}

		if err := p.notifier.Notify(ctx, ev); err != nil {
			if !ev.StartTime.IsZero() && now.Sub(ev.StartTime) > p.opts.MaxRetryAge {
				log.Error("notification failed; giving up, event is too old", "error", err, "max_retry_age", p.opts.MaxRetryAge)
			} else {
				log.Warn("notification failed; will retry next cycle", "error", err)
				if !ev.StartTime.IsZero() && (holdAt.IsZero() || ev.StartTime.Before(holdAt)) {
					holdAt = ev.StartTime
				}
			}
			continue
		}

		log.Info("notification sent")
		p.state.MarkSent(ev.ID)
		sent[ev.ID] = struct{}{}
		// Persist immediately so a crash/shutdown cannot cause duplicate sends.
		if err := p.store.Save(ctx, p.state); err != nil {
			log.Error("failed to persist state after send", "error", err)
		}
	}

	next := maxSeen
	if !holdAt.IsZero() && holdAt.Before(next) {
		next = holdAt // do not advance past an event we still have to deliver
	}
	if next.After(checkpoint) {
		p.log.Debug("advancing checkpoint", "from", checkpoint, "to", next)
		p.state.Checkpoint = next
		if err := p.store.Save(ctx, p.state); err != nil {
			return fmt.Errorf("persist checkpoint: %w", err)
		}
	}
	return nil
}

func (p *Poller) loadState(ctx context.Context) {
	st, err := p.store.Load(ctx)
	switch {
	case err == nil:
		p.state = st
		p.log.Debug("state loaded", "checkpoint", st.Checkpoint, "sent_ids", len(st.SentIDs))
	case errors.Is(err, domain.ErrStateNotFound):
		p.log.Info("no saved state; starting with initial lookback", "lookback", p.opts.InitialLookback)
	default:
		p.log.Error("could not load state; starting with initial lookback", "error", err)
	}

	if p.state.Checkpoint.IsZero() {
		cp := p.now().Add(-p.opts.InitialLookback)
		if cp.Before(time.Unix(0, 0)) {
			cp = time.Unix(0, 0)
		}
		p.state.Checkpoint = cp
	}
	p.loaded = true
}

func latest(base time.Time, candidates ...time.Time) time.Time {
	for _, c := range candidates {
		if c.After(base) {
			base = c
		}
	}
	return base
}
