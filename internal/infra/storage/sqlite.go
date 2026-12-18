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

// SQLiteStore implements domain.CheckpointStore and domain.ProcessedLog.
type SQLiteStore struct {
	db *sql.DB
}

var (
	_ domain.CheckpointStore = (*SQLiteStore)(nil)
	_ domain.ProcessedLog    = (*SQLiteStore)(nil)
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
}

// OpenSQLite opens (creating if needed) the database at path and migrates it.
func OpenSQLite(ctx context.Context, path string) (*SQLiteStore, error) {
	if dir := filepath.Dir(path); dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create db dir %s: %w", dir, err)
		}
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
		return nil, fmt.Errorf("ping sqlite %s: %w", path, err)
	}
	if err := migrate(ctx, db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &SQLiteStore{db: db}, nil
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

// ---- ProcessedLog ----

func (s *SQLiteStore) IsProcessed(ctx context.Context, eventID string) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx,
		`SELECT 1 FROM processed_events WHERE event_id = ?`, eventID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("check processed %s: %w", eventID, err)
	}
	return true, nil
}

func (s *SQLiteStore) Record(ctx context.Context, rec domain.ProcessedRecord) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO processed_events (event_id, camera, label, sub_label, status, reason, processed_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(event_id) DO UPDATE SET
		   status = excluded.status,
		   reason = excluded.reason,
		   processed_at = excluded.processed_at`,
		rec.EventID, rec.Camera, rec.Label, rec.SubLabel, string(rec.Status), rec.Reason, rec.At.UnixMilli())
	if err != nil {
		return fmt.Errorf("record event %s: %w", rec.EventID, err)
	}
	return nil
}

func (s *SQLiteStore) LastSentAt(ctx context.Context, ev domain.Event, dims []domain.Dimension) (time.Time, bool, error) {
	query := `SELECT MAX(processed_at) FROM processed_events WHERE status = 'sent'`
	var args []any
	for _, d := range dims {
		col, err := column(d)
		if err != nil {
			return time.Time{}, false, err
		}
		query += " AND " + col + " = ?"
		args = append(args, ev.Value(d))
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

func (s *SQLiteStore) Prune(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM processed_events WHERE processed_at < ?`, before.UnixMilli())
	if err != nil {
		return 0, fmt.Errorf("prune history: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}
