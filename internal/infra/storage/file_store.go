// Package storage contains domain.StateStore implementations.
package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"frigate-telegram-poller/internal/domain"
)

// FileStore persists state as JSON. The on-disk format is identical to the
// original Python poller ({"checkpoint": <epoch float>, "sent_ids": [...]}),
// so an existing state file keeps working.
type FileStore struct {
	path string
	mu   sync.Mutex
}

func NewFileStore(path string) *FileStore { return &FileStore{path: path} }

var _ domain.StateStore = (*FileStore)(nil)

type fileDTO struct {
	Checkpoint float64  `json:"checkpoint"`
	SentIDs    []string `json:"sent_ids"`
}

func (s *FileStore) Load(_ context.Context) (domain.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return domain.State{}, domain.ErrStateNotFound
	}
	if err != nil {
		return domain.State{}, fmt.Errorf("read state %s: %w", s.path, err)
	}

	var dto fileDTO
	if err := json.Unmarshal(data, &dto); err != nil {
		return domain.State{}, fmt.Errorf("decode state %s: %w", s.path, err)
	}
	st := domain.State{
		Checkpoint: domain.TimeFromEpoch(dto.Checkpoint),
		SentIDs:    dto.SentIDs,
	}
	if n := len(st.SentIDs); n > domain.MaxSentIDs {
		st.SentIDs = st.SentIDs[n-domain.MaxSentIDs:]
	}
	return st, nil
}

// Save writes atomically: temp file in the same directory, fsync, rename.
func (s *FileStore) Save(_ context.Context, st domain.State) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	ids := st.SentIDs
	if n := len(ids); n > domain.MaxSentIDs {
		ids = ids[n-domain.MaxSentIDs:]
	}
	if ids == nil {
		ids = []string{}
	}
	data, err := json.MarshalIndent(fileDTO{
		Checkpoint: domain.EpochSeconds(st.Checkpoint),
		SentIDs:    ids,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}

	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create state dir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".poller_state-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp state file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write temp state file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("sync temp state file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close temp state file: %w", err)
	}
	if err := os.Rename(tmpName, s.path); err != nil {
		cleanup()
		return fmt.Errorf("replace state file: %w", err)
	}
	return nil
}
