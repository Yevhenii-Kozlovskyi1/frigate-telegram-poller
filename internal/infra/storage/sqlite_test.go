package storage

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"frigate-telegram-poller/internal/domain"
)

func openTemp(t *testing.T) *SQLiteStore {
	t.Helper()
	s, err := OpenSQLite(context.Background(), filepath.Join(t.TempDir(), "sub", "poller.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestCheckpoint(t *testing.T) {
	s, ctx := openTemp(t), context.Background()

	if _, err := s.Checkpoint(ctx); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	want := time.UnixMilli(1_700_000_000_123).UTC()
	if err := s.SetCheckpoint(ctx, want); err != nil {
		t.Fatal(err)
	}
	if err := s.SetCheckpoint(ctx, want.Add(time.Second)); err != nil { // upsert
		t.Fatal(err)
	}
	got, err := s.Checkpoint(ctx)
	if err != nil || !got.Equal(want.Add(time.Second)) {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestMigrationsAreIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "poller.db")
	for i := 0; i < 2; i++ {
		s, err := OpenSQLite(context.Background(), path)
		if err != nil {
			t.Fatalf("open #%d: %v", i, err)
		}
		_ = s.Close()
	}
}

func TestEventsAndDeliveries(t *testing.T) {
	s, ctx := openTemp(t), context.Background()
	base := time.UnixMilli(1_700_000_000_000).UTC()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	score := 0.87
	person := domain.Event{ID: "e1", Camera: "front", Label: "person", Score: &score, HasClip: true,
		StartTime: base, EndTime: base.Add(5 * time.Second)}
	bob := domain.Event{ID: "e2", Camera: "front", Label: "person", SubLabel: "bob", StartTime: base.Add(10 * time.Second)}
	car := domain.Event{ID: "e3", Camera: "back", Label: "car", StartTime: base.Add(20 * time.Second)}

	if ok, err := s.Exists(ctx, "e1"); err != nil || ok {
		t.Fatalf("Exists before save = %v, %v", ok, err)
	}
	must(s.Save(ctx, person, base))
	must(s.Save(ctx, bob, base.Add(10*time.Second)))
	must(s.Save(ctx, car, base.Add(20*time.Second)))
	must(s.Save(ctx, person, base.Add(99*time.Second))) // duplicate: ignored, no error

	got, err := s.ListCreatedBetween(ctx, base, base.Add(15*time.Second))
	if err != nil || len(got) != 2 {
		t.Fatalf("list = %d events, %v; want 2", len(got), err)
	}
	e1 := got[0]
	if e1.ID != "e1" || e1.Score == nil || *e1.Score != 0.87 || !e1.HasClip ||
		!e1.StartTime.Equal(base) || !e1.EndTime.Equal(base.Add(5*time.Second)) {
		t.Fatalf("e1 did not round-trip: %+v", e1)
	}
	if got[1].ID != "e2" || got[1].SubLabel != "bob" || got[1].Score != nil || !got[1].EndTime.IsZero() {
		t.Fatalf("e2 did not round-trip: %+v", got[1])
	}

	if ok, _ := s.IsHandled(ctx, "e1", "telegram"); ok {
		t.Fatal("e1 should not be handled yet")
	}
	sent := func(id, sub string, at time.Time) domain.Delivery {
		return domain.Delivery{EventID: id, Subscription: sub, Status: domain.DeliverySent, At: at}
	}
	must(s.RecordDelivery(ctx, sent("e1", "telegram", base)))
	must(s.RecordDelivery(ctx, sent("e2", "telegram", base.Add(10*time.Second))))
	must(s.RecordDelivery(ctx, sent("e3", "other", base.Add(20*time.Second))))
	must(s.RecordDelivery(ctx, sent("e1", "telegram", base))) // upsert
	must(s.RecordDelivery(ctx, domain.Delivery{EventID: "e3", Subscription: "telegram",
		Status: domain.DeliverySkipped, Reason: "throttled", At: base.Add(30 * time.Second)}))

	if ok, _ := s.IsHandled(ctx, "e3", "telegram"); !ok {
		t.Fatal("skipped deliveries count as handled")
	}

	byLabelAndSub := []domain.Dimension{domain.DimLabel, domain.DimSubLabel}
	at, found, err := s.LastSentAt(ctx, "telegram", domain.Event{Label: "person"}, byLabelAndSub)
	if err != nil || !found || !at.Equal(base) {
		t.Fatalf("telegram person/'' => %v %v %v", at, found, err)
	}
	at, found, _ = s.LastSentAt(ctx, "telegram", domain.Event{Label: "person", SubLabel: "bob"}, byLabelAndSub)
	if !found || !at.Equal(base.Add(10*time.Second)) {
		t.Fatalf("telegram person/bob => %v %v", at, found)
	}
	at, found, _ = s.LastSentAt(ctx, "telegram", domain.Event{Label: "person"}, []domain.Dimension{domain.DimLabel})
	if !found || !at.Equal(base.Add(10*time.Second)) {
		t.Fatalf("telegram label only => %v %v", at, found)
	}
	if _, found, _ = s.LastSentAt(ctx, "telegram", domain.Event{Label: "car"}, byLabelAndSub); found {
		t.Fatal("skipped delivery must not count as sent")
	}
	if _, found, _ = s.LastSentAt(ctx, "other", domain.Event{Label: "car"}, byLabelAndSub); !found {
		t.Fatal("other subscription's delivery should be found")
	}

	n, err := s.Prune(ctx, base.Add(15*time.Second))
	if err != nil || n != 2 {
		t.Fatalf("pruned %d, %v; want 2", n, err)
	}
	if ok, _ := s.Exists(ctx, "e1"); ok {
		t.Error("e1 should have been pruned")
	}
	if ok, _ := s.IsHandled(ctx, "e1", "telegram"); ok {
		t.Error("e1's deliveries should have been pruned")
	}
	if ok, _ := s.Exists(ctx, "e3"); !ok {
		t.Error("e3 should have been kept")
	}
}

func TestJobRuns(t *testing.T) {
	s, ctx := openTemp(t), context.Background()
	if _, err := s.LastRun(ctx, "digest"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	want := time.UnixMilli(1_700_000_000_000).UTC()
	if err := s.SetLastRun(ctx, "digest", want); err != nil {
		t.Fatal(err)
	}
	if err := s.SetLastRun(ctx, "digest", want.Add(time.Hour)); err != nil { // upsert
		t.Fatal(err)
	}
	got, err := s.LastRun(ctx, "digest")
	if err != nil || !got.Equal(want.Add(time.Hour)) {
		t.Fatalf("got %v, %v", got, err)
	}
}
