package domain

import "time"

// MaxSentIDs bounds the de-duplication memory.
const MaxSentIDs = 500

// State is what the poller persists between cycles and restarts.
type State struct {
	// Checkpoint is the newest event timestamp already processed.
	Checkpoint time.Time
	// SentIDs holds the most recent event IDs that were delivered (oldest first).
	SentIDs []string
}

// MarkSent records a delivered event ID, keeping only the newest MaxSentIDs.
func (s *State) MarkSent(id string) {
	s.SentIDs = append(s.SentIDs, id)
	if n := len(s.SentIDs); n > MaxSentIDs {
		s.SentIDs = append([]string(nil), s.SentIDs[n-MaxSentIDs:]...)
	}
}

// SentSet returns the sent IDs as a set for O(1) lookups.
func (s State) SentSet() map[string]struct{} {
	set := make(map[string]struct{}, len(s.SentIDs))
	for _, id := range s.SentIDs {
		set[id] = struct{}{}
	}
	return set
}
