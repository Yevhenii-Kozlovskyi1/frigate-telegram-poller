package domain

import (
	"context"
	"errors"
	"time"
)

// ErrStateNotFound is returned by a StateStore when nothing was persisted yet.
var ErrStateNotFound = errors.New("state not found")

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

// StateStore persists State.
type StateStore interface {
	Load(ctx context.Context) (State, error)
	Save(ctx context.Context, st State) error
}

// Filter decides whether an event is eligible for automation.
type Filter interface {
	Allow(ev Event) (ok bool, reason string)
}
