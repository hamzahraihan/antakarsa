package store

import (
	"context"
	"fmt"
	"time"
)

// Event is one line in a task's log.
type Event struct {
	// ID is the global, monotonically increasing identity of the event. It is
	// the cursor a stream reader resumes from; Seq is per task.
	ID      int64
	TaskID  string
	Seq     int
	At      time.Time
	Kind    string
	Message string
}

// AppendEvent adds an event to a task's log. The sequence number is assigned
// atomically in a single statement, so concurrent appenders cannot collide.
func (s *Store) AppendEvent(ctx context.Context, taskID, kind, message string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO task_events (task_id, seq, at, kind, message)
		SELECT ?, COALESCE(MAX(seq), 0) + 1, ?, ?, ?
		FROM task_events WHERE task_id = ?`,
		taskID, formatTime(time.Now()), kind, message, taskID)
	if err != nil {
		return fmt.Errorf("append event for %s: %w", taskID, err)
	}
	return nil
}

// Events returns a task's log in sequence order.
func (s *Store) Events(ctx context.Context, taskID string) ([]Event, error) {
	return s.queryEvents(ctx, `
		SELECT id, task_id, seq, at, kind, message
		FROM task_events WHERE task_id = ? ORDER BY seq ASC`, taskID)
}

// EventsAfter returns events with an ID greater than afterID, ordered by ID.
// An empty taskID reads every task's events, which lets one stream carry a
// whole repository. A limit of zero means the default; the cap keeps a caller
// from asking for an unbounded batch.
func (s *Store) EventsAfter(ctx context.Context, afterID int64, taskID string, limit int) ([]Event, error) {
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	query := `SELECT id, task_id, seq, at, kind, message FROM task_events WHERE id > ?`
	args := []any{afterID}
	if taskID != "" {
		query += ` AND task_id = ?`
		args = append(args, taskID)
	}
	query += ` ORDER BY id ASC LIMIT ?`
	args = append(args, limit)
	return s.queryEvents(ctx, query, args...)
}

// LastEventID returns the newest event ID, or zero when none exists. A live
// stream starts after it so a fresh reader does not replay history.
func (s *Store) LastEventID(ctx context.Context) (int64, error) {
	var id int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(id), 0) FROM task_events`).Scan(&id); err != nil {
		return 0, fmt.Errorf("read last event id: %w", err)
	}
	return id, nil
}

// queryEvents runs an event query and decodes every row.
func (s *Store) queryEvents(ctx context.Context, query string, args ...any) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read events: %w", err)
	}
	defer rows.Close()

	var out []Event
	for rows.Next() {
		var (
			e  Event
			at string
		)
		if err := rows.Scan(&e.ID, &e.TaskID, &e.Seq, &at, &e.Kind, &e.Message); err != nil {
			return nil, fmt.Errorf("scan event: %w", err)
		}
		parsed, err := parseTime(at)
		if err != nil {
			return nil, fmt.Errorf("parse event time: %w", err)
		}
		e.At = parsed
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read events: %w", err)
	}
	return out, nil
}
