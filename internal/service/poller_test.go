package service

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"frigate-telegram-poller/internal/domain"
)

// ---- fakes ----

type fakeSource struct {
	events []domain.Event
	err    error
	after  time.Time
}

func (f *fakeSource) ListEvents(_ context.Context, after, _ time.Time) ([]domain.Event, error) {
	f.after = after
	return f.events, f.err
}

type fakeNotifier struct {
	sent []string
	fail map[string]bool
}

func (f *fakeNotifier) Notify(_ context.Context, ev domain.Event) error {
	if f.fail[ev.ID] {
		return errors.New("boom")
	}
	f.sent = append(f.sent, ev.ID)
	return nil
}

type memCheckpoint struct {
	t     time.Time
	set   bool
	saves int
}

func (m *memCheckpoint) Checkpoint(context.Context) (time.Time, error) {
	if !m.set {
		return time.Time{}, domain.ErrNotFound
	}
	return m.t, nil
}

func (m *memCheckpoint) SetCheckpoint(_ context.Context, t time.Time) error {
	m.t, m.set = t, true
	m.saves++
	return nil
}

type memEvents struct {
	byID    map[string]domain.Event
	created map[string]time.Time
	order   []string
}

func newMemEvents() *memEvents {
	return &memEvents{byID: map[string]domain.Event{}, created: map[string]time.Time{}}
}

func (m *memEvents) Exists(_ context.Context, id string) (bool, error) {
	_, ok := m.byID[id]
	return ok, nil
}

func (m *memEvents) Save(_ context.Context, ev domain.Event, at time.Time) error {
	if _, ok := m.byID[ev.ID]; ok {
		return nil
	}
	m.byID[ev.ID], m.created[ev.ID] = ev, at
	m.order = append(m.order, ev.ID)
	return nil
}

func (m *memEvents) ListCreatedBetween(_ context.Context, from, to time.Time) ([]domain.Event, error) {
	var out []domain.Event
	for _, id := range m.order {
		if c := m.created[id]; !c.Before(from) && c.Before(to) {
			out = append(out, m.byID[id])
		}
	}
	return out, nil
}

func (m *memEvents) Prune(context.Context, time.Time) (int64, error) { return 0, nil }

type memDeliveries struct {
	events *memEvents
	recs   map[string]domain.Delivery
}

func newMemDeliveries(e *memEvents) *memDeliveries {
	return &memDeliveries{events: e, recs: map[string]domain.Delivery{}}
}

func dkey(id, sub string) string { return id + "|" + sub }

func (m *memDeliveries) IsHandled(_ context.Context, id, sub string) (bool, error) {
	_, ok := m.recs[dkey(id, sub)]
	return ok, nil
}

func (m *memDeliveries) RecordDelivery(_ context.Context, d domain.Delivery) error {
	m.recs[dkey(d.EventID, d.Subscription)] = d
	return nil
}

func (m *memDeliveries) LastSentAt(_ context.Context, sub string, ev domain.Event, dims []domain.Dimension) (time.Time, bool, error) {
	var best time.Time
	found := false
	for _, d := range m.recs {
		if d.Subscription != sub || d.Status != domain.DeliverySent {
			continue
		}
		other := m.events.byID[d.EventID]
		match := true
		for _, dim := range dims {
			if other.Value(dim) != ev.Value(dim) {
				match = false
			}
		}
		if match && (!found || d.At.After(best)) {
			best, found = d.At, true
		}
	}
	return best, found, nil
}

// recordingSub is a minimal domain.Subscription.
type recordingSub struct {
	name    string
	handled []string
	fail    map[string]bool
	skip    bool
}

func (s *recordingSub) Name() string { return s.name }

func (s *recordingSub) Handle(_ context.Context, ev domain.Event) (domain.Outcome, error) {
	if s.fail[ev.ID] {
		return domain.Outcome{}, errors.New("boom")
	}
	s.handled = append(s.handled, ev.ID)
	if s.skip {
		return domain.Outcome{Delivered: false, Reason: "not interested"}, nil
	}
	return domain.Outcome{Delivered: true}, nil
}

// ---- helpers ----

var testNow = time.Unix(1_700_000_000, 0).UTC()

type harness struct {
	src        *fakeSource
	cp         *memCheckpoint
	events     *memEvents
	deliveries *memDeliveries
	p          *Poller
	now        time.Time
}

func newHarness() *harness {
	e := newMemEvents()
	return &harness{src: &fakeSource{}, cp: &memCheckpoint{}, events: e, deliveries: newMemDeliveries(e), now: testNow}
}

func (h *harness) build(subs ...domain.Subscription) *harness {
	h.p = NewPoller(h.src, h.events, h.deliveries, h.cp, subs,
		NewAttributeFilter([]string{"person"}, nil),
		Options{PollInterval: time.Second, Overlap: 30 * time.Second, InitialLookback: 5 * time.Minute, MaxRetryAge: 10 * time.Minute},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	h.p.now = func() time.Time { return h.now }
	return h
}

func ev(id, label string, startAgo time.Duration) domain.Event {
	start := testNow.Add(-startAgo)
	return domain.Event{ID: id, Label: label, Camera: "front", StartTime: start, EndTime: start.Add(5 * time.Second)}
}

func evSub(id, label, sub string, startAgo time.Duration) domain.Event {
	e := ev(id, label, startAgo)
	e.SubLabel = sub
	return e
}

func (h *harness) poll(t *testing.T) {
	t.Helper()
	if err := h.p.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// ---- tests ----

func TestPollOnce_StoresDispatchesAndDeduplicates(t *testing.T) {
	sub := &recordingSub{name: "rec"}
	h := newHarness().build(sub)
	h.src.events = []domain.Event{ev("a", "person", 60*time.Second), ev("b", "dog", 50*time.Second)}

	h.poll(t)
	h.poll(t) // same events returned again (overlap window)

	if len(sub.handled) != 1 || sub.handled[0] != "a" {
		t.Fatalf("handled = %v, want [a]", sub.handled)
	}
	if ok, _ := h.events.Exists(context.Background(), "a"); !ok {
		t.Fatal("event a should be stored")
	}
	if ok, _ := h.events.Exists(context.Background(), "b"); ok {
		t.Fatal("filtered events must not be stored")
	}
	if d := h.deliveries.recs[dkey("a", "rec")]; d.Status != domain.DeliverySent {
		t.Fatalf("delivery = %+v", d)
	}
	if !h.cp.t.After(testNow.Add(-5 * time.Minute)) {
		t.Fatalf("checkpoint did not advance: %v", h.cp.t)
	}
}

func TestPollOnce_NoSubscriptionsStillStoresEvents(t *testing.T) {
	h := newHarness().build() // every subscription disabled
	h.src.events = []domain.Event{ev("a", "person", 60*time.Second)}

	h.poll(t)

	if ok, _ := h.events.Exists(context.Background(), "a"); !ok {
		t.Fatal("events must be stored even without subscriptions (the digest needs them)")
	}
	if len(h.deliveries.recs) != 0 {
		t.Fatalf("unexpected deliveries: %v", h.deliveries.recs)
	}
	if !h.cp.t.After(testNow.Add(-5 * time.Minute)) {
		t.Fatalf("checkpoint did not advance: %v", h.cp.t)
	}
}

func TestPollOnce_SkippedOutcomeIsRecordedAndNotRetried(t *testing.T) {
	sub := &recordingSub{name: "rec", skip: true}
	h := newHarness().build(sub)
	h.src.events = []domain.Event{ev("a", "person", 60*time.Second)}

	h.poll(t)
	h.poll(t)

	if d := h.deliveries.recs[dkey("a", "rec")]; d.Status != domain.DeliverySkipped || d.Reason == "" {
		t.Fatalf("delivery = %+v", d)
	}
	if len(sub.handled) != 1 {
		t.Fatalf("skipped event handled again: %v", sub.handled)
	}
}

func TestPollOnce_FailedSubscriptionIsRetriedAndHoldsCheckpoint(t *testing.T) {
	good := &recordingSub{name: "good"}
	bad := &recordingSub{name: "bad", fail: map[string]bool{"a": true}}
	h := newHarness().build(good, bad)
	failing := ev("a", "person", 60*time.Second)
	h.src.events = []domain.Event{failing, ev("b", "person", 20*time.Second)}

	h.poll(t)
	if len(good.handled) != 2 || len(bad.handled) != 1 || bad.handled[0] != "b" {
		t.Fatalf("good=%v bad=%v", good.handled, bad.handled)
	}
	if h.cp.t.After(failing.StartTime) {
		t.Fatalf("checkpoint %v advanced past failed event %v", h.cp.t, failing.StartTime)
	}

	bad.fail = nil // the downstream recovers
	h.poll(t)
	if len(bad.handled) != 2 || bad.handled[1] != "a" {
		t.Fatalf("bad = %v, want a to be retried", bad.handled)
	}
	if len(good.handled) != 2 {
		t.Fatalf("good subscription must not see a again: %v", good.handled)
	}
}

func TestPollOnce_GivesUpOnOldFailedEvents(t *testing.T) {
	bad := &recordingSub{name: "bad", fail: map[string]bool{"a": true}}
	h := newHarness().build(bad)
	old := ev("a", "person", 20*time.Minute) // older than MaxRetryAge
	h.src.events = []domain.Event{old}
	h.cp.t, h.cp.set = testNow.Add(-25*time.Minute), true

	h.poll(t)
	if !h.cp.t.After(old.StartTime) {
		t.Fatalf("checkpoint should move past abandoned event, got %v", h.cp.t)
	}
}

func TestPollOnce_FetchErrorLeavesStateUntouched(t *testing.T) {
	h := newHarness().build(&recordingSub{name: "rec"})
	h.src.err = errors.New("frigate down")

	if err := h.p.PollOnce(context.Background()); err == nil {
		t.Fatal("expected error")
	}
	if h.cp.saves != 0 || len(h.events.byID) != 0 || len(h.deliveries.recs) != 0 {
		t.Fatal("state must not change when the fetch fails")
	}
}

func TestPollOnce_UsesInitialLookbackAndOverlap(t *testing.T) {
	h := newHarness().build()
	h.poll(t)
	want := testNow.Add(-5*time.Minute - 30*time.Second)
	if !h.src.after.Equal(want) {
		t.Fatalf("after = %v, want %v", h.src.after, want)
	}
}

func TestPollOnce_CheckpointTrailsNowWhenNoEvents(t *testing.T) {
	h := newHarness().build()
	h.p.opts.MaxEventAge = 2 * time.Minute

	h.poll(t) // no events; initial checkpoint is now-5m
	if want := testNow.Add(-2 * time.Minute); !h.cp.t.Equal(want) {
		t.Fatalf("checkpoint = %v, want %v", h.cp.t, want)
	}
	saves := h.cp.saves

	h.now = testNow.Add(10 * time.Second) // less than a minute of drift: no new write
	h.poll(t)
	if h.cp.saves != saves {
		t.Fatalf("checkpoint written again after only 10s (%d -> %d)", saves, h.cp.saves)
	}
}

func TestPollOnce_FloorDoesNotOverrideRetryHold(t *testing.T) {
	bad := &recordingSub{name: "bad", fail: map[string]bool{"a": true}}
	h := newHarness().build(bad)
	h.p.opts.MaxEventAge = time.Minute
	failing := ev("a", "person", 5*time.Minute)
	h.src.events = []domain.Event{failing}

	h.poll(t)
	if h.cp.t.After(failing.StartTime) {
		t.Fatalf("checkpoint %v moved past an event still being retried", h.cp.t)
	}
}
