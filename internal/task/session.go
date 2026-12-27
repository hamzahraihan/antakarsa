package task

import (
	"context"
	"errors"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

// DefaultMaxTasksPerSession is the per-session active-task limit when Config
// leaves MaxTasksPerSession unset. It is exported so the CLI's read-only
// no-database path reports the same limit the full service would.
const DefaultMaxTasksPerSession = 8

// SessionLabel names a session bucket for humans: the empty/default bucket
// is "(default)", named sessions keep their id.
func SessionLabel(sessionID string) string {
	if sessionID == "" {
		return "(default)"
	}
	return sessionID
}

// SessionStatus reports the active slots of the service's session bucket: the
// non-terminal tasks and live reservations the limit check counts, the
// configured limit and the remaining slots. It uses the same store query as
// the limit check, so the list and count cannot disagree.
func (s *Service) SessionStatus(ctx context.Context, _ contract.SessionStatusArgs) (contract.SessionStatusResult, error) {
	active, err := s.store.SessionActive(ctx, s.config.SessionID)
	if err != nil {
		return contract.SessionStatusResult{}, err
	}
	entries := s.sessionActiveEntries(active)
	limit := s.config.MaxTasksPerSession
	remaining := limit - len(entries)
	if remaining < 0 {
		remaining = 0
	}
	return contract.SessionStatusResult{
		Session:     SessionLabel(s.config.SessionID),
		Limit:       limit,
		ActiveCount: len(entries),
		Remaining:   remaining,
		ActiveTasks: entries,
	}, nil
}

// sessionActiveEntries maps store occupants to the contract shape. Tasks keep
// their recorded name and repository root; reservations have no task row yet,
// so their name is null and the repository root is this service's repo.
func (s *Service) sessionActiveEntries(active []store.SessionActive) []contract.SessionActiveTask {
	out := make([]contract.SessionActiveTask, 0, len(active))
	for _, a := range active {
		entry := contract.SessionActiveTask{
			TaskID:    a.ID,
			Kind:      a.Kind,
			RepoRoot:  a.RepoRoot,
			Mode:      contract.Mode(a.Mode),
			Status:    a.Status,
			CreatedAt: a.CreatedAt.UTC().Format(time.RFC3339Nano),
		}
		if a.Kind == store.ActiveKindTask {
			name := a.Name
			entry.Name = &name
		} else if entry.RepoRoot == "" {
			entry.RepoRoot = s.repoRoot
		}
		out = append(out, entry)
	}
	return out
}

// concurrencyLimitError is the ErrMaxTasks failure for the global concurrency
// cap. It keeps the session_task_limit code (ErrMaxTasks covers both limits)
// and names the kind in details so a caller can tell them apart.
func concurrencyLimitError(maxConcurrent int) error {
	return contract.WithDetails(
		contract.Wrap(contract.ErrMaxTasks,
			"concurrency cap of %d running agents reached", maxConcurrent),
		map[string]any{
			"limit_kind":     "concurrency",
			"max_concurrent": maxConcurrent,
		})
}

// sessionLimitDetails builds the structured details shared by both session
// limit refusal paths.
func sessionLimitDetails(label string, limit, active, remaining int, entries []contract.SessionActiveTask) map[string]any {
	return map[string]any{
		"limit_kind":   "session",
		"session":      label,
		"limit":        limit,
		"active_count": active,
		"remaining":    remaining,
		"active_tasks": entries,
	}
}

// sessionLimitError turns the store's session-limit refusal into the contract
// error: ErrMaxTasks (code session_task_limit) with details naming the session
// label, configured limit, active count, remaining slots and every occupying
// task or live reservation that caused the refusal.
func (s *Service) sessionLimitError(err error) error {
	var limitErr *store.SessionLimitError
	if !errors.As(err, &limitErr) {
		// Defensive fallback for an ErrSessionLimit that did not come from
		// the store's typed refusal: keep the sentinel and basic details.
		label := s.sessionLabel()
		return contract.WithDetails(
			contract.Wrap(contract.ErrMaxTasks,
				"session %s reached its limit of %d active tasks", label, s.config.MaxTasksPerSession),
			sessionLimitDetails(label, s.config.MaxTasksPerSession, 0, 0, []contract.SessionActiveTask{}))
	}
	entries := s.sessionActiveEntries(limitErr.Occupants)
	label := SessionLabel(limitErr.SessionID)
	active := len(entries)
	remaining := limitErr.Limit - active
	if remaining < 0 {
		remaining = 0
	}
	return contract.WithDetails(
		contract.Wrap(contract.ErrMaxTasks,
			"session %s reached its limit of %d active tasks", label, limitErr.Limit),
		sessionLimitDetails(label, limitErr.Limit, active, remaining, entries))
}
