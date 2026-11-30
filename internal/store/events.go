package store

import (
	"context"
	"fmt"
	"time"
)

// Event is one line in a task's log.
type Event struct {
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
	rows, err := s.db.QueryContext(ctx, `
		SELECT task_id, seq, at, kind, message
		FROM task_events WHERE task_id = ? ORDER BY seq ASC`, taskID)
	if err != nil {
		return nil, fmt.Errorf("read events for %s: %w", taskID, err)
	}
	defer rows.Close()

	var out []Event
	for rows.Next() {
		var (
			e  Event
			at string
		)
		if err := rows.Scan(&e.TaskID, &e.Seq, &at, &e.Kind, &e.Message); err != nil {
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
		return nil, fmt.Errorf("read events for %s: %w", taskID, err)
	}
	return out, nil
}
