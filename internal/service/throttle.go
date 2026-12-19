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

// Throttle limits how often one subscription sends for the same key: an event
// is allowed only if the time since that subscription's last "sent" delivery
// with the same key is at least the configured gap.
type Throttle struct {
	deliveries   domain.DeliveryLog
	subscription string
	opts         ThrottleOptions
}

func NewThrottle(deliveries domain.DeliveryLog, subscription string, opts ThrottleOptions) *Throttle {
	return &Throttle{deliveries: deliveries, subscription: subscription, opts: opts}
}

func (t *Throttle) Allow(ctx context.Context, ev domain.Event, now time.Time) (bool, string, error) {
	gap := t.opts.MinGap
	if g, ok := t.opts.PerLabel[ev.Label]; ok {
		gap = g
	}
	if gap <= 0 || len(t.opts.By) == 0 {
		return true, "throttling disabled", nil
	}

	last, found, err := t.deliveries.LastSentAt(ctx, t.subscription, ev, t.opts.By)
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
