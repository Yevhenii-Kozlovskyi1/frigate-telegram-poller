package service

import (
	"context"
	"testing"
	"time"

	"frigate-telegram-poller/internal/domain"
)

func TestThrottle_Allow(t *testing.T) {
	log := newMemLog()
	sentAt := testNow
	_ = log.Record(context.Background(), domain.NewRecord(
		domain.Event{ID: "x", Label: "person", Camera: "front"}, domain.StatusSent, "", sentAt))

	th := NewThrottle(log, ThrottleOptions{MinGap: time.Minute, By: []domain.Dimension{domain.DimLabel}})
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
			ok, reason, err := th.Allow(context.Background(), probe, sentAt.Add(tc.after))
			if err != nil || ok != tc.want {
				t.Fatalf("Allow = %v (%s), %v; want %v", ok, reason, err, tc.want)
			}
		})
	}

	if ok, _, _ := th.Allow(context.Background(), domain.Event{Label: "car"}, sentAt); !ok {
		t.Fatal("different label must not be throttled")
	}
	off := NewThrottle(log, ThrottleOptions{})
	if ok, _, _ := off.Allow(context.Background(), probe, sentAt); !ok {
		t.Fatal("zero gap disables throttling")
	}
}
