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

// Notifier delivers a single event to a downstream system (e.g. Telegram).
// A nil error means the event was delivered.
type Notifier interface {
	Notify(ctx context.Context, ev Event) error
}

// Filter is a stateless eligibility rule (e.g. allowed labels / cameras).
type Filter interface {
	Allow(ev Event) (ok bool, reason string)
}

// ---- subscriptions ----

// Outcome is what a Subscription decided to do with an event.
type Outcome struct {
	Delivered bool   // false = deliberately skipped
	Reason    string // why it was skipped (informational)
}

// Subscription reacts to every stored event. It decides on its own what to
// do (notify, throttle, ignore...). A returned error means "try again later".
type Subscription interface {
	Name() string
	Handle(ctx context.Context, ev Event) (Outcome, error)
}

// ---- persistence ----

// CheckpointStore persists the polling position.
type CheckpointStore interface {
	// Checkpoint returns ErrNotFound if none was saved yet.
	Checkpoint(ctx context.Context) (time.Time, error)
	SetCheckpoint(ctx context.Context, t time.Time) error
}

// EventStore keeps every event the app has accepted.
type EventStore interface {
	Exists(ctx context.Context, id string) (bool, error)
	// Save stores the event (ignored if it already exists); at is the time it was stored.
	Save(ctx context.Context, ev Event, at time.Time) error
	// ListCreatedBetween returns events stored in [from, to), oldest first.
	ListCreatedBetween(ctx context.Context, from, to time.Time) ([]Event, error)
	// Prune deletes events (and their deliveries) stored before the given time.
	Prune(ctx context.Context, before time.Time) (deleted int64, err error)
}

type DeliveryStatus string

const (
	DeliverySent    DeliveryStatus = "sent"
	DeliverySkipped DeliveryStatus = "skipped"
)

// Delivery is the outcome of one subscription for one event.
type Delivery struct {
	EventID      string
	Subscription string
	Status       DeliveryStatus
	Reason       string
	At           time.Time
}

// DeliveryLog tracks what each subscription did with each event.
type DeliveryLog interface {
	IsHandled(ctx context.Context, eventID, subscription string) (bool, error)
	RecordDelivery(ctx context.Context, d Delivery) error
	// LastSentAt returns when the subscription last sent something for an event
	// that matches ev on all the given dimensions.
	LastSentAt(ctx context.Context, subscription string, ev Event, dims []Dimension) (at time.Time, found bool, err error)
}

// JobStateStore remembers when periodic jobs last completed a run.
type JobStateStore interface {
	// LastRun returns ErrNotFound if the job never ran.
	LastRun(ctx context.Context, job string) (time.Time, error)
	SetLastRun(ctx context.Context, job string, t time.Time) error
}

// ---- digest ----

// DigestRow is one line of the digest table.
type DigestRow struct {
	Label    string
	SubLabel string
	Score    *float64
	ClipURL  string // empty if the event has no clip
	Start    time.Time
	End      time.Time
}

// Digest summarises the events stored during [From, To).
type Digest struct {
	From time.Time
	To   time.Time
	Rows []DigestRow
}

// DigestPublisher publishes a digest somewhere (e.g. Telegram).
type DigestPublisher interface {
	PublishDigest(ctx context.Context, d Digest) error
}
