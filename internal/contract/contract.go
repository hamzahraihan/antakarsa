// Package contract holds the shared vocabulary of Antakarsa: version
// constants, JSON result envelopes, sentinel errors and exit codes. It is the
// single Go-side source for these values so that cmd/, internal/ and the host
// shims agree on the wire format. Field names mirror the JSON schemas in
// schemas/, which are the authoritative definition of the --json contract.
package contract

// BinaryVersion is the release version shared by the binary and every package.
// A release build overrides it at link time:
//
//	go build -ldflags "-X github.com/hamzahraihan/antakarsa/internal/contract.BinaryVersion=1.11.0"
//
// so an artifact's reported version always matches the release it shipped in.
// The value below is the version reported by a plain `go build`.
var BinaryVersion = "0.1.0"

// ContractVersion is the version of the tool arguments and --json output.
// Shims check it at startup and refuse a mismatch.
const ContractVersion = "1.11.0"

// Mode is the workspace mode of a task: launch or attach.
type Mode string

// Workspace modes.
const (
	// ModeLaunch means Antakarsa starts and supervises the agent process.
	ModeLaunch Mode = "launch"
	// ModeAttach means the host session moves into the worktree itself.
	ModeAttach Mode = "attach"
)

// Valid reports whether m is a supported workspace mode.
func (m Mode) Valid() bool {
	return m == ModeLaunch || m == ModeAttach
}

// TaskStatus is the persisted lifecycle state of a task.
type TaskStatus string

// Task lifecycle statuses. These values are pinned by schemas/common.json.
const (
	// StatusAttached means a host session owns the task; no process is supervised.
	StatusAttached TaskStatus = "attached"
	// StatusRunning means the launched agent process is running.
	StatusRunning TaskStatus = "running"
	// StatusCompleted means the agent finished successfully.
	StatusCompleted TaskStatus = "completed"
	// StatusFailed means the agent finished with an error.
	StatusFailed TaskStatus = "failed"
	// StatusTimedOut means the agent exceeded its timeout.
	StatusTimedOut TaskStatus = "timed_out"
	// StatusKilled means the task was killed before completion.
	StatusKilled TaskStatus = "killed"
	// StatusConflicted means the merge gate found conflicts with the base branch.
	StatusConflicted TaskStatus = "conflicted"
	// StatusMerged means the task branch was merged into the base branch.
	StatusMerged TaskStatus = "merged"
)

// Terminal reports whether s means no further agent work will happen.
func (s TaskStatus) Terminal() bool {
	switch s {
	case StatusCompleted, StatusFailed, StatusTimedOut, StatusKilled, StatusMerged:
		return true
	}
	return false
}

// Outcome is the result of a supervised process. Attach tasks report
// OutcomeUnknown because no process is supervised.
type Outcome string

// Process outcomes. These values are pinned by schemas/common.json.
const (
	// OutcomeUnknown means no process outcome is known (attach tasks).
	OutcomeUnknown Outcome = "unknown"
	// OutcomeCleanExit means the process exited with status 0.
	OutcomeCleanExit Outcome = "clean_exit"
	// OutcomeNonzeroExit means the process exited non-zero.
	OutcomeNonzeroExit Outcome = "nonzero_exit"
	// OutcomeCrashed means the process died without a clean exit status.
	OutcomeCrashed Outcome = "crashed"
	// OutcomeTimedOut means the process was killed at its deadline.
	OutcomeTimedOut Outcome = "timed_out"
	// OutcomeKilled means the process was killed on request.
	OutcomeKilled Outcome = "killed"
)

// Exit codes returned by the CLI.
const (
	// ExitOK is the exit code for success.
	ExitOK = 0
	// ExitError is the exit code for a general error.
	ExitError = 1
	// ExitUsage is the exit code for invalid arguments.
	ExitUsage = 2
	// ExitConflict is the exit code for a detected merge conflict.
	ExitConflict = 3
	// ExitChecksFailed is the exit code for failed merge checks.
	ExitChecksFailed = 4
)
