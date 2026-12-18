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

func TestProcessedLog(t *testing.T) {
	s, ctx := openTemp(t), context.Background()
	base := time.UnixMilli(1_700_000_000_000).UTC()

	ok, err := s.IsProcessed(ctx, "e1")
	if err != nil || ok {
		t.Fatalf("IsProcessed before record = %v, %v", ok, err)
	}

	person := domain.Event{ID: "e1", Camera: "front", Label: "person"}
	bob := domain.Event{ID: "e2", Camera: "front", Label: "person", SubLabel: "bob"}
	car := domain.Event{ID: "e3", Camera: "back", Label: "car"}
	skipped := domain.Event{ID: "e4", Camera: "front", Label: "person"}

	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.Record(ctx, domain.NewRecord(person, domain.StatusSent, "", base)))
	must(s.Record(ctx, domain.NewRecord(bob, domain.StatusSent, "", base.Add(10*time.Second))))
	must(s.Record(ctx, domain.NewRecord(car, domain.StatusSent, "", base.Add(20*time.Second))))
	must(s.Record(ctx, domain.NewRecord(skipped, domain.StatusSkipped, "throttled", base.Add(30*time.Second))))
	must(s.Record(ctx, domain.NewRecord(person, domain.StatusSent, "", base))) // upsert, no error

	for _, id := range []string{"e1", "e2", "e3", "e4"} {
		if ok, _ := s.IsProcessed(ctx, id); !ok {
			t.Errorf("%s should be processed", id)
		}
	}

	byLabelAndSub := []domain.Dimension{domain.DimLabel, domain.DimSubLabel}
	at, found, err := s.LastSentAt(ctx, domain.Event{Label: "person"}, byLabelAndSub)
	if err != nil || !found || !at.Equal(base) {
		t.Fatalf("person/'' => %v %v %v (skipped events must be ignored)", at, found, err)
	}
	at, found, _ = s.LastSentAt(ctx, domain.Event{Label: "person", SubLabel: "bob"}, byLabelAndSub)
	if !found || !at.Equal(base.Add(10*time.Second)) {
		t.Fatalf("person/bob => %v %v", at, found)
	}
	// By label only: bob's later send counts for any person.
	at, found, _ = s.LastSentAt(ctx, domain.Event{Label: "person"}, []domain.Dimension{domain.DimLabel})
	if !found || !at.Equal(base.Add(10*time.Second)) {
		t.Fatalf("label only => %v %v", at, found)
	}
	if _, found, _ = s.LastSentAt(ctx, domain.Event{Label: "dog"}, byLabelAndSub); found {
		t.Fatal("dog should not be found")
	}
	if _, found, _ = s.LastSentAt(ctx, domain.Event{Label: "car", Camera: "front"},
		[]domain.Dimension{domain.DimLabel, domain.DimCamera}); found {
		t.Fatal("car on front camera should not be found")
	}

	n, err := s.Prune(ctx, base.Add(15*time.Second))
	if err != nil || n != 2 {
		t.Fatalf("pruned %d, %v; want 2", n, err)
	}
	if ok, _ := s.IsProcessed(ctx, "e1"); ok {
		t.Error("e1 should have been pruned")
	}
}
