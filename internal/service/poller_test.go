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

type memLog struct {
	recs map[string]domain.ProcessedRecord
}

func newMemLog() *memLog { return &memLog{recs: map[string]domain.ProcessedRecord{}} }

func (m *memLog) IsProcessed(_ context.Context, id string) (bool, error) {
	_, ok := m.recs[id]
	return ok, nil
}

func (m *memLog) Record(_ context.Context, r domain.ProcessedRecord) error {
	m.recs[r.EventID] = r
	return nil
}

func (m *memLog) LastSentAt(_ context.Context, ev domain.Event, dims []domain.Dimension) (time.Time, bool, error) {
	var best time.Time
	found := false
	for _, r := range m.recs {
		if r.Status != domain.StatusSent {
			continue
		}
		rev := domain.Event{Label: r.Label, SubLabel: r.SubLabel, Camera: r.Camera}
		match := true
		for _, d := range dims {
			if rev.Value(d) != ev.Value(d) {
				match = false
			}
		}
		if match && (!found || r.At.After(best)) {
			best, found = r.At, true
		}
	}
	return best, found, nil
}

func (m *memLog) Prune(context.Context, time.Time) (int64, error) { return 0, nil }

// ---- helpers ----

var testNow = time.Unix(1_700_000_000, 0).UTC()

type harness struct {
	src *fakeSource
	n   *fakeNotifier
	cp  *memCheckpoint
	log *memLog
	p   *Poller
	now time.Time
}

func newHarness(throttle ThrottleOptions) *harness {
	h := &harness{src: &fakeSource{}, n: &fakeNotifier{}, cp: &memCheckpoint{}, log: newMemLog(), now: testNow}
	h.p = NewPoller(h.src, h.n, h.cp, h.log,
		NewAttributeFilter([]string{"person"}, nil),
		NewThrottle(h.log, throttle),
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

func TestPollOnce_SendsFilteredAndDeduplicates(t *testing.T) {
	h := newHarness(ThrottleOptions{})
	h.src.events = []domain.Event{ev("a", "person", 60*time.Second), ev("b", "dog", 50*time.Second)}

	h.poll(t)
	h.poll(t) // same events returned again (overlap window)

	if len(h.n.sent) != 1 || h.n.sent[0] != "a" {
		t.Fatalf("sent = %v, want [a]", h.n.sent)
	}
	if r := h.log.recs["a"]; r.Status != domain.StatusSent {
		t.Fatalf("record for a = %+v", r)
	}
	if _, ok := h.log.recs["b"]; ok {
		t.Fatal("filtered events must not be recorded")
	}
	if !h.cp.t.After(testNow.Add(-5 * time.Minute)) {
		t.Fatalf("checkpoint did not advance: %v", h.cp.t)
	}
}

func TestPollOnce_FailedDeliveryIsRetriedAndHoldsCheckpoint(t *testing.T) {
	h := newHarness(ThrottleOptions{})
	failing := ev("a", "person", 60*time.Second)
	h.src.events = []domain.Event{failing, ev("b", "person", 20*time.Second)}
	h.n.fail = map[string]bool{"a": true}

	h.poll(t)
	if len(h.n.sent) != 1 || h.n.sent[0] != "b" {
		t.Fatalf("sent = %v, want [b]", h.n.sent)
	}
	if h.cp.t.After(failing.StartTime) {
		t.Fatalf("checkpoint %v advanced past failed event %v", h.cp.t, failing.StartTime)
	}

	h.n.fail = nil // Telegram recovers
	h.poll(t)
	if len(h.n.sent) != 2 || h.n.sent[1] != "a" {
		t.Fatalf("sent = %v, want [b a]", h.n.sent)
	}
}

func TestPollOnce_GivesUpOnOldFailedEvents(t *testing.T) {
	h := newHarness(ThrottleOptions{})
	old := ev("a", "person", 20*time.Minute) // older than MaxRetryAge
	h.src.events = []domain.Event{old}
	h.n.fail = map[string]bool{"a": true}
	h.cp.t, h.cp.set = testNow.Add(-25*time.Minute), true

	h.poll(t)
	if !h.cp.t.After(old.StartTime) {
		t.Fatalf("checkpoint should move past abandoned event, got %v", h.cp.t)
	}
}

func TestPollOnce_FetchErrorLeavesStateUntouched(t *testing.T) {
	h := newHarness(ThrottleOptions{})
	h.src.err = errors.New("frigate down")

	if err := h.p.PollOnce(context.Background()); err == nil {
		t.Fatal("expected error")
	}
	if h.cp.saves != 0 || len(h.log.recs) != 0 {
		t.Fatal("state must not change when the fetch fails")
	}
}

func TestPollOnce_UsesInitialLookbackAndOverlap(t *testing.T) {
	h := newHarness(ThrottleOptions{})
	h.poll(t)
	want := testNow.Add(-5*time.Minute - 30*time.Second)
	if !h.src.after.Equal(want) {
		t.Fatalf("after = %v, want %v", h.src.after, want)
	}
}

func TestPollOnce_ThrottleSkipsWithinGapAndProceedsAfter(t *testing.T) {
	h := newHarness(ThrottleOptions{
		MinGap: time.Minute,
		By:     []domain.Dimension{domain.DimLabel, domain.DimSubLabel},
	})
	h.src.events = []domain.Event{
		ev("a", "person", 40*time.Second),
		ev("b", "person", 30*time.Second),           // same key as a, within gap -> skipped
		evSub("c", "person", "bob", 20*time.Second), // different sub_label -> sent
	}

	h.poll(t)
	if got := h.n.sent; len(got) != 2 || got[0] != "a" || got[1] != "c" {
		t.Fatalf("sent = %v, want [a c]", got)
	}
	if r := h.log.recs["b"]; r.Status != domain.StatusSkipped || r.Reason == "" {
		t.Fatalf("b should be recorded as skipped with a reason: %+v", r)
	}

	// The gap elapses while b is still inside the overlap window: b must NOT be sent late.
	h.now = testNow.Add(2 * time.Minute)
	h.poll(t)
	if len(h.n.sent) != 2 {
		t.Fatalf("stale skipped event was sent later: %v", h.n.sent)
	}

	// A genuinely new event after the gap goes through.
	h.src.events = append(h.src.events, ev("d", "person", -90*time.Second))
	h.poll(t)
	if got := h.n.sent; len(got) != 3 || got[2] != "d" {
		t.Fatalf("sent = %v, want d to be sent after the gap", got)
	}
}

func TestPollOnce_ThrottlePerLabelOverride(t *testing.T) {
	h := newHarness(ThrottleOptions{
		MinGap:   time.Hour,
		By:       []domain.Dimension{domain.DimLabel},
		PerLabel: map[string]time.Duration{"person": 0}, // person is never throttled
	})
	h.src.events = []domain.Event{ev("a", "person", 40*time.Second), ev("b", "person", 30*time.Second)}

	h.poll(t)
	if len(h.n.sent) != 2 {
		t.Fatalf("sent = %v, want both", h.n.sent)
	}
}
