package service

import (
	"context"
	"time"

	"frigate-telegram-poller/internal/domain"
)

// NotifySubscription is a domain.Subscription that sends each event through a
// Notifier, optionally guarded by a Throttle. Add new kinds of subscriptions
// (webhook, MQTT...) by implementing domain.Subscription the same way.
type NotifySubscription struct {
	name     string
	notifier domain.Notifier
	throttle *Throttle // optional
	now      func() time.Time
}

var _ domain.Subscription = (*NotifySubscription)(nil)

func NewNotifySubscription(name string, n domain.Notifier, th *Throttle) *NotifySubscription {
	return &NotifySubscription{name: name, notifier: n, throttle: th, now: time.Now}
}

func (s *NotifySubscription) Name() string { return s.name }

func (s *NotifySubscription) Handle(ctx context.Context, ev domain.Event) (domain.Outcome, error) {
	if s.throttle != nil {
		ok, reason, err := s.throttle.Allow(ctx, ev, s.now())
		if err != nil {
			return domain.Outcome{}, err
		}
		if !ok {
			return domain.Outcome{Delivered: false, Reason: reason}, nil
		}
	}
	if err := s.notifier.Notify(ctx, ev); err != nil {
		return domain.Outcome{}, err
	}
	return domain.Outcome{Delivered: true}, nil
}
