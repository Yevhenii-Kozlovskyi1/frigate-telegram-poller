package domain

import (
	"context"
	"errors"
	"time"
)

// ErrNotFound is returned by stores when a requested value does not exist yet.
var ErrNotFound = errors.New("not found")

// EventSource provides events from an upstream system (e.g. Frigate).
// Implementations must return events ordered by start time, ascending.
type EventSource interface {
	ListEvents(ctx context.Context, after, before time.Time) ([]Event, error)
}

// Notifier delivers an event to a downstream system (e.g. Telegram).
// A nil error means the event was delivered.
type Notifier interface {
	Notify(ctx context.Context, ev Event) error
}

// Filter is a stateless eligibility rule (e.g. allowed labels / cameras).
type Filter interface {
	Allow(ev Event) (ok bool, reason string)
}

// Gate is a stateful eligibility rule that may consult history
// (e.g. "do not notify about the same label more than once per minute").
// An error means the decision could not be made; the event is retried later.
type Gate interface {
	Allow(ctx context.Context, ev Event, now time.Time) (ok bool, reason string, err error)
}

// CheckpointStore persists the polling position.
type CheckpointStore interface {
	// Checkpoint returns ErrNotFound if none was saved yet.
	Checkpoint(ctx context.Context) (time.Time, error)
	SetCheckpoint(ctx context.Context, t time.Time) error
}

// Status is the outcome recorded for a processed event.
type Status string

const (
	StatusSent    Status = "sent"
	StatusSkipped Status = "skipped"
)

// ProcessedRecord is the history entry of an event the app has dealt with.
type ProcessedRecord struct {
	EventID  string
	Camera   string
	Label    string
	SubLabel string
	Status   Status
	Reason   string
	At       time.Time
}

func NewRecord(ev Event, status Status, reason string, at time.Time) ProcessedRecord {
	return ProcessedRecord{
		EventID: ev.ID, Camera: ev.Camera, Label: ev.Label, SubLabel: ev.SubLabel,
		Status: status, Reason: reason, At: at,
	}
}

// ProcessedLog is the history of processed events. It serves both
// de-duplication (IsProcessed) and throttling (LastSentAt).
type ProcessedLog interface {
	IsProcessed(ctx context.Context, eventID string) (bool, error)
	Record(ctx context.Context, rec ProcessedRecord) error
	// LastSentAt returns when a notification was last sent for an event that
	// matches ev on all the given dimensions. found=false if there is none.
	LastSentAt(ctx context.Context, ev Event, dims []Dimension) (at time.Time, found bool, err error)
	// Prune deletes history older than the given time.
	Prune(ctx context.Context, before time.Time) (deleted int64, err error)
}
