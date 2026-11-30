package contract

import "time"

// ListTasksArgs are the arguments accepted by list_tasks.
type ListTasksArgs struct {
	Status string `json:"status,omitempty"`
}

// GetStatusArgs are the arguments accepted by get_status.
type GetStatusArgs struct {
	TaskID string `json:"task_id"`
}

// LogEvent is one persisted line of a task log, exposed as an MCP resource.
type LogEvent struct {
	TaskID  string    `json:"task_id"`
	Seq     int       `json:"seq"`
	At      time.Time `json:"at"`
	Kind    string    `json:"kind"`
	Message string    `json:"message"`
}
