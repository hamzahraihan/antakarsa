package contract

import "time"

// ListTasksArgs are the arguments accepted by list_tasks. Limit and Cursor
// page the newest-first listing: omitting both returns every row, as before;
// a cursor without a limit pages with the service default (50). See
// schemas/list_tasks.json.
type ListTasksArgs struct {
	Status string `json:"status,omitempty"`
	Limit  int    `json:"limit,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

// GetStatusArgs are the arguments accepted by get_status.
type GetStatusArgs struct {
	TaskID string `json:"task_id"`
}

// SessionStatusArgs are the arguments accepted by session_status. The tool
// takes no arguments: it reports the service's configured session bucket.
type SessionStatusArgs struct{}

// LogEvent is one persisted line of a task log, exposed as an MCP resource.
type LogEvent struct {
	TaskID  string    `json:"task_id"`
	Seq     int       `json:"seq"`
	At      time.Time `json:"at"`
	Kind    string    `json:"kind"`
	Message string    `json:"message"`
}
