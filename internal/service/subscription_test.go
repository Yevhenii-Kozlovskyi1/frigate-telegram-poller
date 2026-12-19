package service

import (
	"context"
	"testing"
	"time"

	"frigate-telegram-poller/internal/domain"
)

// newThrottledHarness wires a NotifySubscription with a throttle into a poller.
func newThrottledHarness(opts ThrottleOptions) (*harness, *fakeNotifier) {
	h := newHarness()
	n := &fakeNotifier{}
	sub := NewNotifySubscription("telegram", n, NewThrottle(h.deliveries, "telegram", opts))
	sub.now = func() time.Time { return h.now }
	h.build(sub)
	return h, n
}

func TestNotifySubscription_ThrottleSkipsWithinGapAndProceedsAfter(t *testing.T) {
	h, n := newThrottledHarness(ThrottleOptions{
		MinGap: time.Minute,
		By:     []domain.Dimension{domain.DimLabel, domain.DimSubLabel},
	})
	h.src.events = []domain.Event{
		ev("a", "person", 40*time.Second),
		ev("b", "person", 30*time.Second),           // same key as a, within gap -> skipped
		evSub("c", "person", "bob", 20*time.Second), // different sub_label -> sent
	}

	h.poll(t)
	if got := n.sent; len(got) != 2 || got[0] != "a" || got[1] != "c" {
		t.Fatalf("sent = %v, want [a c]", got)
	}
	if d := h.deliveries.recs[dkey("b", "telegram")]; d.Status != domain.DeliverySkipped || d.Reason == "" {
		t.Fatalf("b should be recorded as skipped with a reason: %+v", d)
	}

	// The gap elapses while b is still inside the overlap window: b must NOT be sent late.
	h.now = testNow.Add(2 * time.Minute)
	h.poll(t)
	if len(n.sent) != 2 {
		t.Fatalf("stale skipped event was sent later: %v", n.sent)
	}

	// A genuinely new event after the gap goes through.
	h.src.events = append(h.src.events, ev("d", "person", -90*time.Second))
	h.poll(t)
	if got := n.sent; len(got) != 3 || got[2] != "d" {
		t.Fatalf("sent = %v, want d to be sent after the gap", got)
	}
}

func TestNotifySubscription_ThrottlePerLabelOverride(t *testing.T) {
	h, n := newThrottledHarness(ThrottleOptions{
		MinGap:   time.Hour,
		By:       []domain.Dimension{domain.DimLabel},
		PerLabel: map[string]time.Duration{"person": 0}, // person is never throttled
	})
	h.src.events = []domain.Event{ev("a", "person", 40*time.Second), ev("b", "person", 30*time.Second)}

	h.poll(t)
	if len(n.sent) != 2 {
		t.Fatalf("sent = %v, want both", n.sent)
	}
}

func TestNotifySubscription_NotifierFailureIsNotRecorded(t *testing.T) {
	h, n := newThrottledHarness(ThrottleOptions{})
	n.fail = map[string]bool{"a": true}
	h.src.events = []domain.Event{ev("a", "person", 40*time.Second)}

	h.poll(t)
	if _, ok := h.deliveries.recs[dkey("a", "telegram")]; ok {
		t.Fatal("a failed delivery must not be recorded")
	}

	n.fail = nil
	h.poll(t)
	if len(n.sent) != 1 || n.sent[0] != "a" {
		t.Fatalf("sent = %v, want [a] after recovery", n.sent)
	}
}

func TestNotifySubscription_WithoutThrottle(t *testing.T) {
	n := &fakeNotifier{}
	sub := NewNotifySubscription("telegram", n, nil)
	out, err := sub.Handle(context.Background(), ev("a", "person", time.Second))
	if err != nil || !out.Delivered || len(n.sent) != 1 {
		t.Fatalf("out=%+v err=%v sent=%v", out, err, n.sent)
	}
}
