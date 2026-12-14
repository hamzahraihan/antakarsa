package store

import (
	"errors"
	"fmt"
)

// Process-identity errors. A bare PID can be reused by an unrelated process
// after the original exits, so the store also records an identity token for
// the process a PID was captured from: the Linux /proc starttime, or the
// Windows creation time. An empty stored identity (rows written before
// schema v6, or a platform where no identity is available) means "legacy":
// callers keep the old PID-only behaviour for those rows.
var (
	// ErrProcessGone means no process exists with the given PID.
	ErrProcessGone = errors.New("process gone")
	// ErrIdentityUnavailable means this platform (or access rights) does not
	// let us read a process identity for the given PID.
	ErrIdentityUnavailable = errors.New("process identity unavailable")
)

// LookupPIDIdentity returns the identity token of the process currently
// holding pid. It returns an error wrapping ErrProcessGone when no such
// process exists, or ErrIdentityUnavailable when the identity cannot be
// read on this platform.
func LookupPIDIdentity(pid int) (string, error) {
	if pid <= 0 {
		return "", fmt.Errorf("pid %d: %w", pid, ErrProcessGone)
	}
	return lookupPIDIdentity(pid)
}

// PIDStatus is the classification of a stored (pid, identity) pair against
// the process table right now.
type PIDStatus int

const (
	// PIDStatusAlive means a process holds the PID and, when an identity is
	// stored, it is the same process the identity was captured from.
	PIDStatusAlive PIDStatus = iota
	// PIDStatusGone means no process holds the PID any more.
	PIDStatusGone
	// PIDStatusMismatch means a process holds the PID but its identity
	// differs from the stored one: the original process is gone and the PID
	// was reused. The current holder must never be signalled as if it were
	// the original agent.
	PIDStatusMismatch
	// PIDStatusUnknown means liveness/identity could not be determined
	// (identity unavailable on this platform, or access denied). Callers
	// must not treat the PID as verified.
	PIDStatusUnknown
)

// ClassifyPID compares a stored identity against the process currently
// holding pid. A gone PID classifies as PIDStatusGone whether or not an
// identity is stored; an empty stored identity classifies purely on
// liveness (legacy rows, PIDStatusAlive when the PID is held by anyone).
func ClassifyPID(pid int, storedIdentity string) PIDStatus {
	if pid <= 0 {
		return PIDStatusGone
	}
	identity, err := lookupPIDIdentity(pid)
	switch {
	case errors.Is(err, ErrProcessGone):
		return PIDStatusGone
	case err != nil:
		// Identity unreadable here (unsupported platform or access
		// denied). Liveness may still be provable; that is enough to
		// call a legacy (empty-identity) PID alive, but never enough
		// to verify a stored identity.
		if alive, known := pidAlive(pid); known && !alive {
			return PIDStatusGone
		}
		if storedIdentity == "" {
			if alive, known := pidAlive(pid); known && alive {
				return PIDStatusAlive
			}
		}
		return PIDStatusUnknown
	default:
		if storedIdentity != "" && storedIdentity != identity {
			return PIDStatusMismatch
		}
		return PIDStatusAlive
	}
}
