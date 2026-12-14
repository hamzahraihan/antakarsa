package task

import (
	"context"
	"fmt"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

// orphanReservationMaxAge is how long a task_reservations row with no task
// may live before reconcile reclaims it. A reservation is deleted by
// FinalizeReservation or ReleaseReservation in the normal create flow, so
// an orphan that old means the creating process died between Reserve and
// Finalize; its concurrency/per-session slot would otherwise leak forever.
const orphanReservationMaxAge = time.Hour

// legacyPIDGrace is how young a running task with no supervisor PID may be
// before reconcile may fail it on its agent PID alone. Rows without a
// supervisor PID are legacy: written before schema v7, or by a supervisor
// that died (or failed to write) before recording itself. For such a row the
// only liveness signal is the agent child's PID, and that child normally
// exits a little before its supervisor records the terminal status —
// finalizing means reading the result and, on success, committing the
// task's changes, which takes seconds on a small repo and can take far
// longer on a huge one. Failing a legacy row the moment its agent PID
// vanishes therefore races its own supervisor. The grace covers that
// finalization window for rows whose last write (updated_at, bumped when
// the agent PID/session were recorded) is recent; past it, a gone or
// reused agent PID is treated as before v7: positive evidence that nobody
// will ever settle the row.
const legacyPIDGrace = 5 * time.Minute

// ReconcileResult reports what one Reconcile pass did.
type ReconcileResult struct {
	// Checked is the number of running tasks (with a PID) inspected.
	Checked int
	// Failed is the number of running tasks marked failed because their
	// process is gone or their PID was reused.
	Failed int
	// ReservationsReclaimed is the number of orphan reservation rows
	// older than orphanReservationMaxAge that were deleted.
	ReservationsReclaimed int
}

// Reconcile repairs state a crashed or replaced Antakarsa process can leave
// behind. It is safe to run at startup or periodically, and idempotent:
//
//   - It scans only status='running' tasks that carry a PID (served by the
//     status index, never a full-table scan). Liveness is judged by the
//     SUPERVISOR's PID when one is recorded (schema v7+): the agent child
//     normally exits before its supervisor finishes finalizing the task, so
//     a gone agent PID alone is not evidence of a dead task — only a gone
//     or reused supervisor PID is. The supervisor is never signalled here,
//     and neither is the agent PID.
//   - Legacy rows with no supervisor PID fall back to the agent PID, but
//     only past legacyPIDGrace of age (see its comment): a young legacy row
//     may be a live supervisor finalizing right now. A PID whose identity
//     no longer matches its holder counts as gone-with-reuse in both paths.
//   - A task whose judged process is alive — identity verified, or identity
//     empty and the PID held by someone — is left running. An unverifiable
//     identity is also left running: reconcile only acts on positive
//     evidence that the original process is gone.
//   - Orphan reservations (no task row with that ID) older than one hour
//     are deleted; younger or unparseable ones are left alone.
func (s *Service) Reconcile(ctx context.Context) (ReconcileResult, error) {
	var result ReconcileResult

	running, err := s.store.ListRunningPIDs(ctx)
	if err != nil {
		return result, err
	}
	for _, rp := range running {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		result.Checked++
		var msg string
		if rp.SupervisorPID != nil {
			// The supervisor owns the task's liveness. The agent PID is
			// irrelevant here: it is expected to be gone while the
			// supervisor finalizes, and KillTask remains the only place
			// that PID is ever signalled (guarded by its own identity).
			switch store.ClassifyPID(*rp.SupervisorPID, rp.SupervisorIdentity) {
			case store.PIDStatusGone:
				msg = fmt.Sprintf("reconciled: supervisor pid %d is gone", *rp.SupervisorPID)
			case store.PIDStatusMismatch:
				msg = fmt.Sprintf("reconciled: supervisor pid %d was reused by a different process", *rp.SupervisorPID)
			default:
				continue // supervisor alive (verified or held) or unknown: leave it running
			}
		} else if rp.PID != nil {
			// Legacy row: no supervisor PID was ever recorded. Fall back
			// to the agent PID, but never fail a merely young row — its
			// (unrecorded) supervisor may be finalizing at this moment.
			if time.Since(rp.UpdatedAt) < legacyPIDGrace {
				continue
			}
			switch store.ClassifyPID(*rp.PID, rp.PIDIdentity) {
			case store.PIDStatusGone:
				msg = fmt.Sprintf("reconciled: agent pid %d is gone", *rp.PID)
			case store.PIDStatusMismatch:
				msg = fmt.Sprintf("reconciled: agent pid %d was reused by a different process", *rp.PID)
			default:
				continue // alive (verified or legacy) or unknown: leave it running
			}
		} else {
			continue // unreachable given ListRunningPIDs' filter, but stay safe
		}
		errMsg := msg
		changed, err := s.store.FinishIfRunningWithEvent(ctx, rp.ID,
			string(contract.StatusFailed), string(contract.OutcomeCrashed), nil, &errMsg,
			"lifecycle", msg)
		if err != nil {
			return result, fmt.Errorf("reconcile task %s: %w", rp.ID, err)
		}
		if changed {
			result.Failed++
		}
	}

	cutoff := time.Now().UTC().Add(-orphanReservationMaxAge)
	n, err := s.store.DeleteOrphanReservationsOlderThan(ctx, cutoff)
	if err != nil {
		return result, err
	}
	result.ReservationsReclaimed = n
	return result, nil
}
