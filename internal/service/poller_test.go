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

type memStore struct {
	st    *domain.State
	saves int
}

func (m *memStore) Load(context.Context) (domain.State, error) {
	if m.st == nil {
		return domain.State{}, domain.ErrStateNotFound
	}
	return *m.st, nil
}

func (m *memStore) Save(_ context.Context, st domain.State) error {
	cp := st
	m.st = &cp
	m.saves++
	return nil
}

var testNow = time.Unix(1_700_000_000, 0).UTC()

func newTestPoller(src *fakeSource, n *fakeNotifier, st *memStore) *Poller {
	p := NewPoller(src, n, st, NewAttributeFilter([]string{"person"}, nil),
		Options{PollInterval: time.Second, Overlap: 30 * time.Second, InitialLookback: 5 * time.Minute, MaxRetryAge: 10 * time.Minute},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	p.now = func() time.Time { return testNow }
	return p
}

func ev(id, label string, startAgo time.Duration) domain.Event {
	start := testNow.Add(-startAgo)
	return domain.Event{ID: id, Label: label, Camera: "front", StartTime: start, EndTime: start.Add(5 * time.Second)}
}

func TestPollOnce_SendsFilteredAndDeduplicates(t *testing.T) {
	src := &fakeSource{events: []domain.Event{ev("a", "person", 60*time.Second), ev("b", "dog", 50*time.Second)}}
	n := &fakeNotifier{}
	store := &memStore{}
	p := newTestPoller(src, n, store)
	ctx := context.Background()

	if err := p.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.PollOnce(ctx); err != nil { // same events returned again (overlap window)
		t.Fatal(err)
	}

	if len(n.sent) != 1 || n.sent[0] != "a" {
		t.Fatalf("sent = %v, want [a]", n.sent)
	}
	if got := store.st.SentIDs; len(got) != 1 || got[0] != "a" {
		t.Fatalf("persisted sent ids = %v", got)
	}
	if !store.st.Checkpoint.After(testNow.Add(-5 * time.Minute)) {
		t.Fatalf("checkpoint did not advance: %v", store.st.Checkpoint)
	}
}

func TestPollOnce_FailedDeliveryIsRetriedAndHoldsCheckpoint(t *testing.T) {
	failing := ev("a", "person", 60*time.Second)
	later := ev("b", "person", 20*time.Second)
	src := &fakeSource{events: []domain.Event{failing, later}}
	n := &fakeNotifier{fail: map[string]bool{"a": true}}
	store := &memStore{}
	p := newTestPoller(src, n, store)
	ctx := context.Background()

	if err := p.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(n.sent) != 1 || n.sent[0] != "b" {
		t.Fatalf("sent = %v, want [b]", n.sent)
	}
	if store.st.Checkpoint.After(failing.StartTime) {
		t.Fatalf("checkpoint %v advanced past failed event start %v", store.st.Checkpoint, failing.StartTime)
	}

	n.fail = nil // Telegram recovers
	if err := p.PollOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if len(n.sent) != 2 || n.sent[1] != "a" {
		t.Fatalf("sent = %v, want [b a]", n.sent)
	}
}

func TestPollOnce_GivesUpOnOldFailedEvents(t *testing.T) {
	old := ev("a", "person", 20*time.Minute) // older than MaxRetryAge
	src := &fakeSource{events: []domain.Event{old}}
	n := &fakeNotifier{fail: map[string]bool{"a": true}}
	store := &memStore{st: &domain.State{Checkpoint: testNow.Add(-25 * time.Minute)}}
	p := newTestPoller(src, n, store)

	if err := p.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !store.st.Checkpoint.After(old.StartTime) {
		t.Fatalf("checkpoint should move past abandoned event, got %v", store.st.Checkpoint)
	}
}

func TestPollOnce_FetchErrorLeavesStateUntouched(t *testing.T) {
	src := &fakeSource{err: errors.New("frigate down")}
	store := &memStore{}
	p := newTestPoller(src, &fakeNotifier{}, store)

	if err := p.PollOnce(context.Background()); err == nil {
		t.Fatal("expected error")
	}
	if store.saves != 0 {
		t.Fatalf("state saved %d times, want 0", store.saves)
	}
}

func TestPollOnce_UsesInitialLookbackAndOverlap(t *testing.T) {
	src := &fakeSource{}
	p := newTestPoller(src, &fakeNotifier{}, &memStore{})

	if err := p.PollOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := testNow.Add(-5*time.Minute - 30*time.Second)
	if !src.after.Equal(want) {
		t.Fatalf("after = %v, want %v", src.after, want)
	}
}
