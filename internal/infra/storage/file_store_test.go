package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"frigate-telegram-poller/internal/domain"
)

func TestFileStore_RoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "state.json")
	s := NewFileStore(path)
	ctx := context.Background()

	if _, err := s.Load(ctx); !errors.Is(err, domain.ErrStateNotFound) {
		t.Fatalf("Load on missing file = %v, want ErrStateNotFound", err)
	}

	in := domain.State{Checkpoint: time.Unix(1_700_000_000, 500_000_000).UTC(), SentIDs: []string{"a", "b"}}
	if err := s.Save(ctx, in); err != nil {
		t.Fatal(err)
	}
	out, err := s.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if d := out.Checkpoint.Sub(in.Checkpoint); d > time.Millisecond || d < -time.Millisecond {
		t.Fatalf("checkpoint drift %v", d)
	}
	if len(out.SentIDs) != 2 || out.SentIDs[1] != "b" {
		t.Fatalf("sent ids = %v", out.SentIDs)
	}
}

func TestFileStore_ReadsLegacyPythonState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte(`{"checkpoint": 1700000000.25, "sent_ids": ["x"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := NewFileStore(path).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Checkpoint.Unix() != 1_700_000_000 || len(st.SentIDs) != 1 {
		t.Fatalf("unexpected state: %+v", st)
	}
}

func TestFileStore_CorruptFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	_ = os.WriteFile(path, []byte("{not json"), 0o600)
	_, err := NewFileStore(path).Load(context.Background())
	if err == nil || errors.Is(err, domain.ErrStateNotFound) {
		t.Fatalf("err = %v, want decode error", err)
	}
}

func TestFileStore_TrimsSentIDs(t *testing.T) {
	s := NewFileStore(filepath.Join(t.TempDir(), "state.json"))
	ids := make([]string, domain.MaxSentIDs+10)
	for i := range ids {
		ids[i] = string(rune('a'+i%26)) + time.Duration(i).String()
	}
	if err := s.Save(context.Background(), domain.State{Checkpoint: time.Now(), SentIDs: ids}); err != nil {
		t.Fatal(err)
	}
	st, _ := s.Load(context.Background())
	if len(st.SentIDs) != domain.MaxSentIDs || st.SentIDs[len(st.SentIDs)-1] != ids[len(ids)-1] {
		t.Fatalf("len=%d", len(st.SentIDs))
	}
}
