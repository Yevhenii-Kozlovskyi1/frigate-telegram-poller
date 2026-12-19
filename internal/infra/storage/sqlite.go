// Package storage contains the SQLite implementation of the persistence ports.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite" // pure-Go driver, registers as "sqlite"

	"frigate-telegram-poller/internal/domain"
)

// SQLiteStore implements CheckpointStore, EventStore, DeliveryLog and JobStateStore.
type SQLiteStore struct {
	db *sql.DB
}

var (
	_ domain.CheckpointStore = (*SQLiteStore)(nil)
	_ domain.EventStore      = (*SQLiteStore)(nil)
	_ domain.DeliveryLog     = (*SQLiteStore)(nil)
	_ domain.JobStateStore   = (*SQLiteStore)(nil)
)

// Ordered, append-only schema migrations. The applied count is kept in
// PRAGMA user_version. Never edit an existing entry; add a new one.
var migrations = [][]string{
	{
		`CREATE TABLE checkpoint (
			id    INTEGER PRIMARY KEY CHECK (id = 1),
			ts_ms INTEGER NOT NULL
		)`,
		`CREATE TABLE processed_events (
			event_id     TEXT PRIMARY KEY,
			camera       TEXT NOT NULL,
			label        TEXT NOT NULL,
			sub_label    TEXT NOT NULL DEFAULT '',
			status       TEXT NOT NULL CHECK (status IN ('sent','skipped')),
			reason       TEXT NOT NULL DEFAULT '',
			processed_at INTEGER NOT NULL
		)`,
		`CREATE INDEX idx_processed_last_sent
			ON processed_events (status, label, sub_label, camera, processed_at)`,
		`CREATE INDEX idx_processed_at ON processed_events (processed_at)`,
	},
	{
		// Event subscriptions + digest: every accepted event is stored, and each
		// subscription records its own outcome per event. Replaces processed_events.
		`CREATE TABLE events (
			id              TEXT PRIMARY KEY,
			camera          TEXT NOT NULL,
			label           TEXT NOT NULL,
			sub_label       TEXT NOT NULL DEFAULT '',
			score           REAL,
			sub_label_score REAL,
			has_clip        INTEGER NOT NULL DEFAULT 0,
			has_snapshot    INTEGER NOT NULL DEFAULT 0,
			start_ms        INTEGER,
			end_ms          INTEGER,
			created_ms      INTEGER NOT NULL
		)`,
		`CREATE INDEX idx_events_created ON events (created_ms)`,
		`CREATE TABLE deliveries (
			event_id     TEXT NOT NULL,
			subscription TEXT NOT NULL,
			status       TEXT NOT NULL CHECK (status IN ('sent','skipped')),
			reason       TEXT NOT NULL DEFAULT '',
			at_ms        INTEGER NOT NULL,
			PRIMARY KEY (event_id, subscription)
		)`,
		`CREATE INDEX idx_deliveries_sub ON deliveries (subscription, status, at_ms)`,
		`CREATE TABLE job_runs (
			job     TEXT PRIMARY KEY,
			last_ms INTEGER NOT NULL
		)`,
		`DROP TABLE processed_events`,
	},
}

// OpenSQLite opens (creating if needed) the database at path and migrates it.
func OpenSQLite(ctx context.Context, path string) (*SQLiteStore, error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create db dir %s: %w", dir, err)
	}
	if err := checkWritable(dir); err != nil {
		return nil, err
	}
	dsn := "file:" + path +
		"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %s: %w", path, err)
	}
	// SQLite allows a single writer; one connection avoids lock contention.
	db.SetMaxOpenConns(1)

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		hint := ""
		if strings.Contains(err.Error(), "(14)") {
			hint = " (SQLite error 14 means the file cannot be opened/created; the \"out of memory\" wording is a driver quirk. Check the path and directory permissions)"
		}
		return nil, fmt.Errorf("ping sqlite %s: %w%s", path, err, hint)
	}
	if err := migrate(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &SQLiteStore{db: db}, nil
}

// checkWritable fails early with an actionable message when the database
// directory cannot be written by the current user (typical with Docker
// volumes owned by root). SQLite itself only reports a vague "cannot open".
func checkWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".write-test-*")
	if err != nil {
		return fmt.Errorf("database directory %s is not writable by uid=%d gid=%d: %w "+
			"(fix the volume ownership with chown, or run the container as a user that owns it)",
			dir, os.Getuid(), os.Getgid(), err)
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return nil
}

func (s *SQLiteStore) Close() error { return s.db.Close() }

func migrate(ctx context.Context, db *sql.DB) error {
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	for i := version; i < len(migrations); i++ {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin migration %d: %w", i+1, err)
		}
		for _, stmt := range migrations[i] {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("migration %d: %w", i+1, err)
			}
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, i+1)); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("set schema version %d: %w", i+1, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit migration %d: %w", i+1, err)
		}
	}
	return nil
}

// ---- CheckpointStore ----

func (s *SQLiteStore) Checkpoint(ctx context.Context) (time.Time, error) {
	var ms int64
	err := s.db.QueryRowContext(ctx, `SELECT ts_ms FROM checkpoint WHERE id = 1`).Scan(&ms)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, domain.ErrNotFound
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("read checkpoint: %w", err)
	}
	return time.UnixMilli(ms).UTC(), nil
}

func (s *SQLiteStore) SetCheckpoint(ctx context.Context, t time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO checkpoint (id, ts_ms) VALUES (1, ?)
		 ON CONFLICT(id) DO UPDATE SET ts_ms = excluded.ts_ms`, t.UnixMilli())
	if err != nil {
		return fmt.Errorf("write checkpoint: %w", err)
	}
	return nil
}

// ---- EventStore ----

func (s *SQLiteStore) Exists(ctx context.Context, id string) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM events WHERE id = ?`, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check event %s: %w", id, err)
	}
	return true, nil
}

func (s *SQLiteStore) Save(ctx context.Context, ev domain.Event, at time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO events
		 (id, camera, label, sub_label, score, sub_label_score, has_clip, has_snapshot, start_ms, end_ms, created_ms)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.ID, ev.Camera, ev.Label, ev.SubLabel,
		nullFloat(ev.Score), nullFloat(ev.SubLabelScore),
		boolInt(ev.HasClip), boolInt(ev.HasSnapshot),
		nullMs(ev.StartTime), nullMs(ev.EndTime), at.UnixMilli())
	if err != nil {
		return fmt.Errorf("save event %s: %w", ev.ID, err)
	}
	return nil
}

func (s *SQLiteStore) ListCreatedBetween(ctx context.Context, from, to time.Time) ([]domain.Event, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, camera, label, sub_label, score, sub_label_score, has_clip, has_snapshot, start_ms, end_ms
		 FROM events
		 WHERE created_ms >= ? AND created_ms < ?
		 ORDER BY COALESCE(start_ms, created_ms), id`, from.UnixMilli(), to.UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("list events: %w", err)
	}
	defer rows.Close()

	var out []domain.Event
	for rows.Next() {
		var ev domain.Event
		var score, subScore sql.NullFloat64
		var hasClip, hasSnapshot int
		var start, end sql.NullInt64
		if err := rows.Scan(&ev.ID, &ev.Camera, &ev.Label, &ev.SubLabel, &score, &subScore,
			&hasClip, &hasSnapshot, &start, &end); err != nil {
			return nil, fmt.Errorf("scan event: %w", err)
		}
		if score.Valid {
			v := score.Float64
			ev.Score = &v
		}
		if subScore.Valid {
			v := subScore.Float64
			ev.SubLabelScore = &v
		}
		ev.HasClip = hasClip != 0
		ev.HasSnapshot = hasSnapshot != 0
		if start.Valid {
			ev.StartTime = time.UnixMilli(start.Int64).UTC()
		}
		if end.Valid {
			ev.EndTime = time.UnixMilli(end.Int64).UTC()
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) Prune(ctx context.Context, before time.Time) (int64, error) {
	cut := before.UnixMilli()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin prune: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM deliveries WHERE event_id IN (SELECT id FROM events WHERE created_ms < ?)`, cut); err != nil {
		_ = tx.Rollback()
		return 0, fmt.Errorf("prune deliveries: %w", err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM events WHERE created_ms < ?`, cut)
	if err != nil {
		_ = tx.Rollback()
		return 0, fmt.Errorf("prune events: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit prune: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ---- DeliveryLog ----

func (s *SQLiteStore) IsHandled(ctx context.Context, eventID, subscription string) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx,
		`SELECT 1 FROM deliveries WHERE event_id = ? AND subscription = ?`, eventID, subscription).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check delivery %s/%s: %w", subscription, eventID, err)
	}
	return true, nil
}

func (s *SQLiteStore) RecordDelivery(ctx context.Context, d domain.Delivery) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO deliveries (event_id, subscription, status, reason, at_ms)
		 VALUES (?, ?, ?, ?, ?)
		 ON CONFLICT(event_id, subscription) DO UPDATE SET
		   status = excluded.status,
		   reason = excluded.reason,
		   at_ms  = excluded.at_ms`,
		d.EventID, d.Subscription, string(d.Status), d.Reason, d.At.UnixMilli())
	if err != nil {
		return fmt.Errorf("record delivery %s/%s: %w", d.Subscription, d.EventID, err)
	}
	return nil
}

func (s *SQLiteStore) LastSentAt(ctx context.Context, subscription string, ev domain.Event, dims []domain.Dimension) (time.Time, bool, error) {
	query := `SELECT MAX(d.at_ms) FROM deliveries d JOIN events e ON e.id = d.event_id
	          WHERE d.subscription = ? AND d.status = 'sent'`
	args := []any{subscription}
	for _, dim := range dims {
		col, err := column(dim)
		if err != nil {
			return time.Time{}, false, err
		}
		query += " AND e." + col + " = ?"
		args = append(args, ev.Value(dim))
	}

	var ms sql.NullInt64
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&ms); err != nil {
		return time.Time{}, false, fmt.Errorf("query last sent: %w", err)
	}
	if !ms.Valid {
		return time.Time{}, false, nil
	}
	return time.UnixMilli(ms.Int64).UTC(), true, nil
}

// column maps a dimension to a column name. Whitelisting keeps the query
// string free of user-controlled input.
func column(d domain.Dimension) (string, error) {
	switch d {
	case domain.DimLabel:
		return "label", nil
	case domain.DimSubLabel:
		return "sub_label", nil
	case domain.DimCamera:
		return "camera", nil
	}
	return "", fmt.Errorf("unsupported dimension %q", strings.TrimSpace(string(d)))
}

// ---- JobStateStore ----

func (s *SQLiteStore) LastRun(ctx context.Context, job string) (time.Time, error) {
	var ms int64
	err := s.db.QueryRowContext(ctx, `SELECT last_ms FROM job_runs WHERE job = ?`, job).Scan(&ms)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, domain.ErrNotFound
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("read last run of %s: %w", job, err)
	}
	return time.UnixMilli(ms).UTC(), nil
}

func (s *SQLiteStore) SetLastRun(ctx context.Context, job string, t time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO job_runs (job, last_ms) VALUES (?, ?)
		 ON CONFLICT(job) DO UPDATE SET last_ms = excluded.last_ms`, job, t.UnixMilli())
	if err != nil {
		return fmt.Errorf("write last run of %s: %w", job, err)
	}
	return nil
}

// ---- helpers ----

func nullMs(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixMilli()
}

func nullFloat(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
