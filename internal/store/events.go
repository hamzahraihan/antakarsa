package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
	"unicode/utf8"
)

const (
	// MaxEventMessageBytes bounds one stored event message. A longer message is
	// truncated with a marker when it is appended, so one runaway output line
	// can never grow the database without bound.
	MaxEventMessageBytes = 256 << 10

	// truncationMarker is appended to a capped message, with the dropped count.
	truncationMarker = " ...[truncated %d bytes]"

	// maxEventsPerRead bounds the unpaged Events read. Callers that may need a
	// whole long log page through EventsAfter instead.
	maxEventsPerRead = 2000
)

// capMessage truncates msg to MaxEventMessageBytes on a UTF-8 boundary and
// marks how many bytes were dropped.
func capMessage(msg string) string {
	if len(msg) <= MaxEventMessageBytes {
		return msg
	}
	cut := MaxEventMessageBytes
	for cut > 0 && !utf8.RuneStart(msg[cut]) {
		cut--
	}
	return msg[:cut] + fmt.Sprintf(truncationMarker, len(msg)-cut)
}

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
// The message is capped at MaxEventMessageBytes.
func (s *Store) AppendEvent(ctx context.Context, taskID, kind, message string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO task_events (task_id, seq, at, kind, message)
		SELECT ?, COALESCE(MAX(seq), 0) + 1, ?, ?, ?
		FROM task_events WHERE task_id = ?`,
		taskID, formatTime(time.Now()), kind, capMessage(message), taskID)
	if err != nil {
		return fmt.Errorf("append event for %s: %w", taskID, err)
	}
	return nil
}

// EventRecord is one event in a batched append.
type EventRecord struct {
	Kind    string
	Message string
}

// AppendEvents adds a batch of events to a task's log in a single transaction.
// The batch runs as BEGIN IMMEDIATE and reads the task's highest sequence once,
// then increments it locally for each record, so a batch costs one sequence
// lookup instead of one per row. IMMEDIATE takes the write lock up front, so no
// other writer (in this process or another) can allocate a sequence between the
// read and the inserts. A batch that fails part-way leaves no events behind.
// Messages are capped like AppendEvent.
func (s *Store) AppendEvents(ctx context.Context, taskID string, records []EventRecord) error {
	if len(records) == 0 {
		return nil
	}
	at := formatTime(time.Now())
	return s.withImmediate(ctx, func(conn *sql.Conn) error {
		var seq int
		if err := conn.QueryRowContext(ctx,
			`SELECT COALESCE(MAX(seq), 0) FROM task_events WHERE task_id = ?`, taskID).Scan(&seq); err != nil {
			return fmt.Errorf("read event sequence for %s: %w", taskID, err)
		}

		stmt, err := conn.PrepareContext(ctx, `
			INSERT INTO task_events (task_id, seq, at, kind, message)
			VALUES (?, ?, ?, ?, ?)`)
		if err != nil {
			return fmt.Errorf("prepare event batch for %s: %w", taskID, err)
		}
		defer stmt.Close()

		for _, record := range records {
			seq++
			if _, err := stmt.ExecContext(ctx, taskID, seq, at, record.Kind, capMessage(record.Message)); err != nil {
				return fmt.Errorf("append event batch for %s: %w", taskID, err)
			}
		}
		return nil
	})
}

// Events returns a task's log in sequence order, bounded to maxEventsPerRead.
func (s *Store) Events(ctx context.Context, taskID string) ([]Event, error) {
	return s.queryEvents(ctx, `
		SELECT id, task_id, seq, at, kind, message
		FROM task_events WHERE task_id = ? ORDER BY seq ASC LIMIT ?`, taskID, maxEventsPerRead)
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

// EventsAfterForSession is EventsAfter restricted to tasks stamped with
// the given host session (tasks.session_id, in the JOIN). An empty session
// is the legacy see-all behaviour, exactly like EventsAfter. The limit
// rules match EventsAfter.
func (s *Store) EventsAfterForSession(ctx context.Context, afterID int64, taskID, sessionID string, limit int) ([]Event, error) {
	if sessionID == "" {
		return s.EventsAfter(ctx, afterID, taskID, limit)
	}
	if limit <= 0 {
		limit = 200
	}
	if limit > 1000 {
		limit = 1000
	}
	query := `SELECT e.id, e.task_id, e.seq, e.at, e.kind, e.message
		FROM task_events e JOIN tasks t ON t.id = e.task_id
		WHERE e.id > ? AND COALESCE(t.session_id, '') = ?`
	args := []any{afterID, sessionID}
	if taskID != "" {
		query += ` AND e.task_id = ?`
		args = append(args, taskID)
	}
	query += ` ORDER BY e.id ASC LIMIT ?`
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
