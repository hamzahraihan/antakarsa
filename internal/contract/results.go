package contract

// Envelope is the machine-readable error envelope. A CLI command run with
// --json writes exactly one Envelope to stdout when it fails, and an MCP
// tool-level failure carries the same object as structuredContent with
// isError true.
type Envelope struct {
	OK      bool           `json:"ok"`
	Error   string         `json:"error"`
	Code    string         `json:"code"`
	Details map[string]any `json:"details"`
}

// VersionResult is the payload of `antakarsa --version --json`.
type VersionResult struct {
	BinaryVersion   string `json:"binary_version"`
	ContractVersion string `json:"contract_version"`
	GoVersion       string `json:"go_version,omitempty"`
}

// Collision policies for create_task when the requested slug's worktree path
// or branch already exists. An empty OnCollision means CollisionSuffix.
const (
	// CollisionSuffix picks the first free slug-2, slug-3 ... name, as before.
	CollisionSuffix = "suffix"
	// CollisionFail refuses the create with ErrConflict naming the taken
	// path and/or branch instead of picking a suffix.
	CollisionFail = "fail"
)

// CreateTaskArgs are the arguments accepted by create_task.
type CreateTaskArgs struct {
	Name         string  `json:"name"`
	Prompt       string  `json:"prompt"`
	Mode         Mode    `json:"mode"`
	WorktreeRoot string  `json:"worktree_root,omitempty"`
	HostRoot     string  `json:"host_root,omitempty"`
	Timeout      float64 `json:"timeout,omitempty"`
	AgentPlugins string  `json:"agent_plugins,omitempty"`
	// Agent names the adapter for this task. Empty means the adapter the server
	// or command started with; a named value wins over that default and is
	// validated against the agent registry before any worktree is created.
	Agent string `json:"agent,omitempty"`
	// OnCollision selects the worktree/branch name collision policy: suffix
	// (default when empty) adds a numeric suffix, fail returns a conflict
	// error naming the colliding path and/or branch.
	OnCollision string `json:"on_collision,omitempty"`
}

// CreateTaskResult is the immediate result of create_task. It never blocks on
// agent work: in attach mode nothing is launched, so PID and Timeout are nil.
type CreateTaskResult struct {
	TaskID           string     `json:"task_id"`
	WorktreePath     string     `json:"worktree_path"`
	Branch           string     `json:"branch"`
	RepoRoot         string     `json:"repo_root"`
	Mode             Mode       `json:"mode"`
	Status           TaskStatus `json:"status"`
	PID              *int       `json:"pid"`
	Timeout          *float64   `json:"timeout"`
	GitignoreWarning *string    `json:"gitignore_warning"`
}

// TaskSummary is one entry of list_tasks.
type TaskSummary struct {
	TaskID       string     `json:"task_id"`
	Name         string     `json:"name"`
	Mode         Mode       `json:"mode"`
	Status       TaskStatus `json:"status"`
	Branch       string     `json:"branch"`
	WorktreePath string     `json:"worktree_path"`
	BaseBranch   string     `json:"base_branch"`
	CreatedAt    string     `json:"created_at"`
}

// ListTasksResult is the payload of list_tasks. NextCursor is present only
// when a page limit applied and more rows remain; clients loop until it is
// absent.
type ListTasksResult struct {
	Tasks      []TaskSummary `json:"tasks"`
	NextCursor string        `json:"next_cursor,omitempty"`
}

// Violation is one action a sandbox refused. The runner collects them from the
// sandbox's machine-readable output so a host can read them without parsing
// human prose. An empty list means no sandbox ran or nothing was blocked.
type Violation struct {
	// Operation is what the child tried to do, for example write or connect.
	Operation string `json:"op"`
	// Path is the target that was refused.
	Path string `json:"path"`
	// Reason is the sandbox's short explanation of the refusal.
	Reason string `json:"reason,omitempty"`
}

// EventRecord is one line of `antakarsa events --json`. ID is the stream-wide
// cursor a reader passes back as --since; Seq is the position within one task.
type EventRecord struct {
	ID      int64  `json:"id"`
	TaskID  string `json:"task_id"`
	Seq     int    `json:"seq"`
	At      string `json:"at"`
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

// GetStatusResult is the payload of get_status. Outcome tells a crash, a hang
// that hit the timeout and a clean exit apart.
type GetStatusResult struct {
	TaskID       string     `json:"task_id"`
	Name         string     `json:"name"`
	Mode         Mode       `json:"mode"`
	Status       TaskStatus `json:"status"`
	Outcome      Outcome    `json:"outcome"`
	PID          *int       `json:"pid"`
	SessionID    string     `json:"session_id"`
	Branch       string     `json:"branch"`
	BaseBranch   string     `json:"base_branch"`
	WorktreePath string     `json:"worktree_path"`
	RepoRoot     string     `json:"repo_root"`
	ExitCode     *int       `json:"exit_code"`
	// TokensIn, TokensOut and CostUSD are the lifetime usage totals the
	// agent adapter reported for this task, across every run including
	// resumed ones. They are null when the adapter never reported usage,
	// and a reported zero when it reported zero; there is deliberately no
	// omitempty, so the distinction survives serialization.
	TokensIn  *int64   `json:"tokens_in"`
	TokensOut *int64   `json:"tokens_out"`
	CostUSD   *float64 `json:"cost_usd"`
	// Reason is Antakarsa's explanation of how the task ended, when one was
	// recorded: a refused launch, an adapter failure, a failed commit. It is
	// null for a clean exit and whenever no explanation exists.
	Reason     *string     `json:"reason"`
	Violations []Violation `json:"violations"`
	CreatedAt  string      `json:"created_at"`
	UpdatedAt  string      `json:"updated_at"`
}

// WaitArgs are the arguments accepted by wait.
type WaitArgs struct {
	TaskIDs []string `json:"task_ids"`
	Timeout float64  `json:"timeout"`
}

// WaitResult is the payload of wait. It returns when any listed task finishes
// or the timeout is reached, so a host agent never polls indefinitely.
type WaitResult struct {
	Outcome  string      `json:"outcome"`
	Finished []string    `json:"finished"`
	Pending  []string    `json:"pending"`
	Tasks    []TaskState `json:"tasks"`
}

// TaskState is the per-task snapshot included in a wait result.
type TaskState struct {
	TaskID  string     `json:"task_id"`
	Status  TaskStatus `json:"status"`
	Outcome Outcome    `json:"outcome"`
}

// GetDiffArgs are the arguments accepted by get_diff.
type GetDiffArgs struct {
	TaskID string `json:"task_id"`
	Stat   bool   `json:"stat,omitempty"`
}

// GetDiffResult is the payload of get_diff. Diff is the reviewable change of
// the task branch against its base branch.
type GetDiffResult struct {
	TaskID     string `json:"task_id"`
	Branch     string `json:"branch"`
	BaseBranch string `json:"base_branch"`
	Diff       string `json:"diff"`
	Stat       string `json:"stat"`
}

// CheckConflictsArgs are the arguments accepted by check_conflicts.
type CheckConflictsArgs struct {
	TaskID string `json:"task_id"`
}

// CheckConflictsResult is the payload of check_conflicts. Conflicts is empty
// when the branch merges cleanly into the base branch.
type CheckConflictsResult struct {
	TaskID     string   `json:"task_id"`
	Branch     string   `json:"branch"`
	BaseBranch string   `json:"base_branch"`
	Conflicted bool     `json:"conflicted"`
	Conflicts  []string `json:"conflicts"`
}

// MergeTaskArgs are the arguments accepted by merge_task. Confirm must be true
// or the merge is refused. RefreshBase opts in to fast-forwarding a checked-out
// base branch after the merge; without it, only the base ref is advanced.
type MergeTaskArgs struct {
	TaskID      string `json:"task_id"`
	Confirm     bool   `json:"confirm"`
	RefreshBase bool   `json:"refresh_base,omitempty"`
}

// MergeTaskResult is the payload of merge_task.
type MergeTaskResult struct {
	TaskID     string     `json:"task_id"`
	Branch     string     `json:"branch"`
	BaseBranch string     `json:"base_branch"`
	Status     TaskStatus `json:"status"`
	Merged     bool       `json:"merged"`
	Commit     string     `json:"commit"`
	Reason     *string    `json:"reason"`
	// Warning is set only when refresh_base was requested and the checked-out
	// base could not be refreshed cleanly.
	Warning *string `json:"warning,omitempty"`
}

// KillTaskArgs are the arguments accepted by kill_task. Confirm must be true or
// the kill is refused; Force is needed for a worktree that still holds changes.
type KillTaskArgs struct {
	TaskID  string `json:"task_id"`
	Confirm bool   `json:"confirm"`
	Force   bool   `json:"force,omitempty"`
}

// ResumeTaskArgs are the arguments accepted by resume_task. Prompt overwrites
// the stored prompt verbatim. Timeout is optional: omitted or zero reuses the
// task's stored timeout.
type ResumeTaskArgs struct {
	TaskID  string  `json:"task_id"`
	Prompt  string  `json:"prompt"`
	Timeout float64 `json:"timeout,omitempty"`
}

// ResumeTaskResult is the immediate result of resume_task, mirroring
// CreateTaskResult for the resumed launch run.
type ResumeTaskResult struct {
	TaskID           string     `json:"task_id"`
	WorktreePath     string     `json:"worktree_path"`
	Branch           string     `json:"branch"`
	RepoRoot         string     `json:"repo_root"`
	Mode             Mode       `json:"mode"`
	Status           TaskStatus `json:"status"`
	PID              *int       `json:"pid"`
	Timeout          *float64   `json:"timeout"`
	GitignoreWarning *string    `json:"gitignore_warning"`
}

// SessionActiveTask is one slot a session holds: a non-terminal task or a
// live reservation that will become a task. Kind is "task" or "reservation";
// reservations carry their reservation id in TaskID, a null Name, the service
// repository root, status "reserved" and their creation time. CreatedAt is
// RFC3339Nano UTC.
type SessionActiveTask struct {
	TaskID    string  `json:"task_id"`
	Kind      string  `json:"kind"`
	Name      *string `json:"name"`
	RepoRoot  string  `json:"repo_root"`
	Mode      Mode    `json:"mode"`
	Status    string  `json:"status"`
	CreatedAt string  `json:"created_at"`
}

// SessionStatusResult is the payload of session_status: the active set of the
// configured session bucket, its count, the configured per-session limit and
// the remaining slots (limit - active count, floored at 0). ActiveCount always
// equals len(ActiveTasks); both use the same query as the limit check.
type SessionStatusResult struct {
	Session     string              `json:"session"`
	Limit       int                 `json:"limit"`
	ActiveCount int                 `json:"active_count"`
	Remaining   int                 `json:"remaining"`
	ActiveTasks []SessionActiveTask `json:"active_tasks"`
}

// PruneResult is the payload of `antakarsa prune --json`: what prune found,
// what it did (or would do in dry-run) per candidate, and any non-fatal
// warnings. DryRun and Applied are always opposites.
type PruneResult struct {
	DryRun             bool                     `json:"dry_run"`
	Applied            bool                     `json:"applied"`
	Force              bool                     `json:"force"`
	OlderThanSeconds   *int64                   `json:"older_than_seconds"`
	OrphanWorktrees    []PruneOrphanWorktree    `json:"orphan_worktrees"`
	StaleRegistrations []PruneStaleRegistration `json:"stale_registrations"`
	StaleAttachedTasks []PruneStaleAttachedTask `json:"stale_attached_tasks"`
	Warnings           []string                 `json:"warnings,omitempty"`
}

// PruneOrphanWorktree is one orphan worktree directory candidate and what
// prune did with it. Action is would_remove, would_refuse, removed, refused or
// failed; Reason explains a refusal, failure or refusal-in-dry-run.
type PruneOrphanWorktree struct {
	Path   string  `json:"path"`
	Name   string  `json:"name"`
	Root   string  `json:"root"`
	Action string  `json:"action"`
	Reason *string `json:"reason"`
}

// PruneStaleRegistration is one stale git worktree registration candidate and
// what prune did with it. Action is would_prune, pruned, skipped or failed;
// skipped covers a registration a task row references or whose directory
// reappeared, and Reason explains a skip or failure.
type PruneStaleRegistration struct {
	Path   string  `json:"path"`
	Branch string  `json:"branch"`
	Action string  `json:"action"`
	Reason *string `json:"reason"`
}

// PruneStaleAttachedTask is one stale attached task candidate and what prune
// did with it. Action is would_reclaim, reclaimed, skipped or failed; skipped
// covers a task whose worktree still exists or that is below the age
// threshold.
type PruneStaleAttachedTask struct {
	TaskID         string  `json:"task_id"`
	Name           string  `json:"name"`
	WorktreePath   string  `json:"worktree_path"`
	WorktreeExists bool    `json:"worktree_exists"`
	Branch         string  `json:"branch"`
	BranchExists   bool    `json:"branch_exists"`
	BranchMerged   bool    `json:"branch_merged"`
	AgeSeconds     int64   `json:"age_seconds"`
	CreatedAt      string  `json:"created_at"`
	Action         string  `json:"action"`
	Reason         *string `json:"reason"`
}

// KillTaskResult is the payload of kill_task. WorktreeRemoved and
// BranchDeleted report each removal independently and are true when the
// worktree directory or branch is gone after the kill (removed by the call or
// already absent). Removed is true only when both are true. Reason is always
// serialized: it explains any refusal or failure that left something behind,
// and is null only when both are removed. A refusal without force also carries
// these fields and reasons in the error details.
type KillTaskResult struct {
	TaskID          string     `json:"task_id"`
	Status          TaskStatus `json:"status"`
	WorktreePath    string     `json:"worktree_path"`
	Branch          string     `json:"branch"`
	Removed         bool       `json:"removed"`
	WorktreeRemoved bool       `json:"worktree_removed"`
	BranchDeleted   bool       `json:"branch_deleted"`
	Reason          *string    `json:"reason"`
}
