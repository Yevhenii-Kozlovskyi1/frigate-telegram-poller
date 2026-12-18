package service

import (
	"context"
	"fmt"
	"time"

	"frigate-telegram-poller/internal/domain"
)

type ThrottleOptions struct {
	// MinGap is the default minimum time between two notifications that share
	// the same key. Zero disables throttling.
	MinGap time.Duration
	// By lists the attributes that make up the key (label, sub_label, camera).
	By []domain.Dimension
	// PerLabel overrides MinGap for specific labels (0 disables it for that label).
	PerLabel map[string]time.Duration
}

// Throttle is a domain.Gate: an event is allowed only if the time since the
// last notification with the same key is at least the configured gap.
type Throttle struct {
	history domain.ProcessedLog
	opts    ThrottleOptions
}

var _ domain.Gate = (*Throttle)(nil)

func NewThrottle(history domain.ProcessedLog, opts ThrottleOptions) *Throttle {
	return &Throttle{history: history, opts: opts}
}

func (t *Throttle) Allow(ctx context.Context, ev domain.Event, now time.Time) (bool, string, error) {
	gap := t.opts.MinGap
	if g, ok := t.opts.PerLabel[ev.Label]; ok {
		gap = g
	}
	if gap <= 0 || len(t.opts.By) == 0 {
		return true, "throttling disabled", nil
	}

	last, found, err := t.history.LastSentAt(ctx, ev, t.opts.By)
	if err != nil {
		return false, "", fmt.Errorf("throttle lookup: %w", err)
	}
	if !found {
		return true, "no previous notification for this key", nil
	}
	if since := now.Sub(last); since < gap {
		return false, fmt.Sprintf("last notification %s ago, minimum gap is %s",
			since.Round(time.Second), gap), nil
	}
	return true, "minimum gap elapsed", nil
}

// NoGate allows everything.
type NoGate struct{}

func (NoGate) Allow(context.Context, domain.Event, time.Time) (bool, string, error) {
	return true, "", nil
}
