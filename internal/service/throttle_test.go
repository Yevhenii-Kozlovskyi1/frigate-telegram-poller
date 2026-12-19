package service

import (
	"context"
	"testing"
	"time"

	"frigate-telegram-poller/internal/domain"
)

func TestThrottle_Allow(t *testing.T) {
	ctx := context.Background()
	events := newMemEvents()
	deliveries := newMemDeliveries(events)

	sentAt := testNow
	_ = events.Save(ctx, domain.Event{ID: "x", Label: "person", Camera: "front"}, sentAt)
	_ = deliveries.RecordDelivery(ctx, domain.Delivery{
		EventID: "x", Subscription: "telegram", Status: domain.DeliverySent, At: sentAt})

	th := NewThrottle(deliveries, "telegram", ThrottleOptions{MinGap: time.Minute, By: []domain.Dimension{domain.DimLabel}})
	probe := domain.Event{ID: "y", Label: "person"}

	tests := []struct {
		name  string
		after time.Duration
		want  bool
	}{
		{"inside gap", 30 * time.Second, false},
		{"exactly at gap", time.Minute, true},
		{"after gap", 2 * time.Minute, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ok, reason, err := th.Allow(ctx, probe, sentAt.Add(tc.after))
			if err != nil || ok != tc.want {
				t.Fatalf("Allow = %v (%s), %v; want %v", ok, reason, err, tc.want)
			}
		})
	}

	if ok, _, _ := th.Allow(ctx, domain.Event{Label: "car"}, sentAt); !ok {
		t.Fatal("different label must not be throttled")
	}
	other := NewThrottle(deliveries, "webhook", ThrottleOptions{MinGap: time.Minute, By: []domain.Dimension{domain.DimLabel}})
	if ok, _, _ := other.Allow(ctx, probe, sentAt); !ok {
		t.Fatal("another subscription's deliveries must not count")
	}
	off := NewThrottle(deliveries, "telegram", ThrottleOptions{})
	if ok, _, _ := off.Allow(ctx, probe, sentAt); !ok {
		t.Fatal("zero gap disables throttling")
	}
}
