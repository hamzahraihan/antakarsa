package task

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/contract"
	"github.com/hamzahraihan/antakarsa/internal/runner"
	"github.com/hamzahraihan/antakarsa/internal/store"
	"github.com/hamzahraihan/antakarsa/internal/worktree"
)

// Supervise runs one launched task to completion and records its outcome. It is
// safe to call for a task that already finished, in which case it does nothing.
func (s *Service) Supervise(ctx context.Context, taskID string) error {
	t, err := s.getTask(ctx, taskID)
	if err != nil {
		return err
	}
	if t.Status != string(contract.StatusRunning) {
		return nil
	}
	// Record this process as the task's supervisor before anything else, so
	// reconcile judges the task by the supervisor's liveness: the agent
	// child (whose PID SetPID stores later, in OnStart) exits before this
	// supervisor finishes finalizing, and a reconcile in that window must
	// not mistake the dead child for a dead task. Background context, like
	// the SetPID in OnStart: a caller-cancelled ctx must not skip the
	// recording. A failure leaves the row legacy-shaped, which reconcile's
	// grace rule covers while the row is young. For an in-process
	// supervisor this is the host process's own PID — shared by every task
	// it supervises, which is correct: the host dying orphans them all.
	_ = s.store.SetSupervisorPID(context.Background(), taskID, os.Getpid())
	// Supervise resolves the adapter recorded with the task, not the service
	// default, so an out-of-process supervisor picks the right one without
	// trusting its own --agent flag.
	a, err := s.agentFor(t.Agent)
	if err != nil {
		s.finish(taskID, contract.StatusFailed, contract.OutcomeCrashed, nil, err.Error())
		return err
	}
	// The task's wall-clock ceiling is the timeout the supervisor enforces, so
	// the sandbox and the supervisor agree on when the run ends.
	timeout := s.config.DefaultTimeout
	if t.TimeoutSeconds != nil {
		timeout = time.Duration(*t.TimeoutSeconds) * time.Second
	}
	limits := runner.Limits{
		CPUSeconds:       s.config.SandboxCPUSeconds,
		MemoryBytes:      s.config.SandboxMemoryBytes,
		WallClockSeconds: int((timeout + time.Second - 1) / time.Second),
	}
	// The runner is picked per task so a sandboxed launch can confine an
	// adapter that ships a profile while an unconfined task keeps the
	// default runner. A nil RunnerFor falls back to the default. The
	// callback receives the task's worktree and limits so a sandbox runner
	// can fill its SandboxSpec without reading the row again.
	run := s.runner
	if s.config.RunnerFor != nil {
		run = s.config.RunnerFor(a, t.WorktreePath, limits)
	}
	if err := s.store.SetStarted(ctx, taskID); err != nil {
		return err
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	plugins := t.AgentPlugins
	if plugins == "" {
		plugins = "inherit"
	}

	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go s.watchKill(runCtx, taskID, cancel, stopWatch)

	// A resumed run carries the agent session recorded by its first run:
	// TryResume deliberately leaves AgentSessionID in place, and a first
	// run's row always has it empty, so a non-empty value here means this
	// supervisor invocation continues that session. Threading it through
	// the loaded row keeps Supervise's signature and the __supervise CLI
	// unchanged for both in-process and out-of-process supervisors.
	cmd, err := a.BuildCommand(runCtx, agent.Request{Prompt: t.Prompt, WorkDir: t.WorktreePath, AgentPlugins: plugins, ResumeSessionID: t.AgentSessionID})
	if err != nil {
		s.finish(taskID, contract.StatusFailed, contract.OutcomeCrashed, nil, err.Error())
		return err
	}
	cmd.Env = append(cmd.Env, "ANTAKARSA_DEPTH=1")

	logFile := s.openLog(taskID)
	if logFile != nil {
		defer logFile.Close()
	}
	// The log sink owns both the log file writer and the batched event appends.
	// It is closed before any terminal status is recorded (see below), so a
	// completed task can never lose the tail of its output.
	sink := newLogSink(taskID, s.store, logFile)
	defer sink.Close()

	// An adapter whose completion rule reads the event stream settles the run
	// as soon as its terminal event arrives; the process is then stopped.
	var tracker agent.Tracker
	if factory, ok := a.(agent.TrackerFactory); ok {
		tracker = factory.NewTracker()
	}
	var trackMu sync.Mutex
	trackSettled, trackSuccess, trackMessage := false, false, ""
	// The adapter reports its session on (almost) every line, but the value
	// only matters when it changes: persist it once per distinct ID instead of
	// one UPDATE per line. Seeded with the row's stored session so a resumed
	// run that reports the same ID writes nothing. Guarded by sessionMu
	// because OnLine runs on the runner's stdout/stderr goroutines.
	var sessionMu sync.Mutex
	lastSessionID := t.AgentSessionID
	// Usage aggregation for this run, guarded by usageMu because OnLine
	// runs on the runner's stdout/stderr goroutines. Adapters report usage
	// in one of two shapes, marked by Event.UsageCumulative: cumulative
	// adapters (claude's result event) report whole-run totals, so only
	// the latest snapshot counts; delta adapters (opencode's per-step
	// step_finish) report per-event amounts, so they must be summed
	// within the invocation. Track both, then record one total once,
	// after the run ends.
	var usageMu sync.Mutex
	cumSeen := false
	var cumIn, cumOut int64
	var cumCost float64
	deltaSeen := false
	var deltaIn, deltaOut int64
	var deltaCost float64
	result, err := run.Run(runCtx, cmd, runner.Hooks{
		OnStart: func(pid int) {
			bg := context.Background()
			_ = s.store.SetPID(bg, taskID, pid)
			_ = s.store.AppendEvent(bg, taskID, "lifecycle", fmt.Sprintf("agent started pid=%d", pid))
		},
		OnLine: func(stream runner.Stream, line []byte) {
			bg := context.Background()
			sink.append(stream, line)
			event, ok := a.ParseEvent(line)
			if !ok {
				return
			}
			if event.SessionID != "" {
				// The adapter-reported session is the agent's own, not the
				// host session stamped at create: recording it in
				// agent_session_id keeps session scoping on session_id.
				sessionMu.Lock()
				if event.SessionID != lastSessionID {
					if err := s.store.SetAgentSessionID(bg, taskID, event.SessionID); err == nil {
						lastSessionID = event.SessionID
					}
				}
				sessionMu.Unlock()
			}
			if event.TokensIn != 0 || event.TokensOut != 0 || event.CostUSD != 0 {
				usageMu.Lock()
				if event.UsageCumulative {
					cumSeen, cumIn, cumOut, cumCost = true, event.TokensIn, event.TokensOut, event.CostUSD
				} else {
					deltaSeen = true
					deltaIn += event.TokensIn
					deltaOut += event.TokensOut
					deltaCost += event.CostUSD
				}
				usageMu.Unlock()
			}
			if tracker == nil {
				return
			}
			settled, success := tracker.Observe(event)
			if !settled {
				return
			}
			trackMu.Lock()
			if !trackSettled {
				trackSettled, trackSuccess, trackMessage = true, success, event.Message
			}
			trackMu.Unlock()
			cancel()
		},
	})
	// Flush the log tail before the terminal status is read or written: the
	// sink is the only writer of the task's stream events.
	sink.Close()
	// Record the run's usage before any terminal status is written, on
	// every terminal path below (runner error, killed, commit failure,
	// normal finish): a run that reported usage keeps it whatever its
	// outcome. Cumulative wins if both shapes were seen in one run — a
	// mixed run cannot happen from a single adapter, which reports usage
	// in only one shape (claude cumulative, opencode per-step deltas),
	// so this is a defensive precedence, not an expected path; if it ever
	// happened, double-counting cumulative totals as deltas would be
	// worse than dropping the deltas. AddUsage adds this invocation's
	// total to the task's lifetime totals, so a resumed run accumulates
	// onto the previous run's usage. A failure here never fails the task:
	// like the SetAgentSessionID call in OnLine above, the error is
	// deliberately dropped — usage is reporting, not part of the task's
	// result.
	usageMu.Lock()
	seenCum, snapIn, snapOut, snapCost := cumSeen, cumIn, cumOut, cumCost
	seenDelta, sumIn, sumOut, sumCost := deltaSeen, deltaIn, deltaOut, deltaCost
	usageMu.Unlock()
	if seenCum {
		_ = s.store.AddUsage(context.Background(), taskID, snapIn, snapOut, snapCost)
	} else if seenDelta {
		_ = s.store.AddUsage(context.Background(), taskID, sumIn, sumOut, sumCost)
	}
	if err != nil {
		s.finish(taskID, contract.StatusFailed, contract.OutcomeCrashed, nil, err.Error())
		return err
	}
	s.recordViolations(taskID, result.Violations)

	trackMu.Lock()
	settled, success, settleMessage := trackSettled, trackSuccess, trackMessage
	trackMu.Unlock()

	// Bounded post-exit grace drain. When the main process exits without
	// settling, an orchestrator's background subagents may still be writing
	// to the worktree; committing immediately would snapshot a partial tree.
	// If the tracker implements agent.PendingTracker and reports pending,
	// delay the result mapping and commit below until it clears or the grace
	// bound expires. Settled runs skip the drain: the terminal event already
	// decided the outcome, and the cancel that stopped the process is the
	// settle mechanism, not a timeout. waitPendingGrace reports whether the
	// run deadline expired during the drain; then the timeout outcome wins
	// exactly as it would have during the run (timed_out, no commit).
	if !settled && waitPendingGrace(runCtx, tracker) {
		result.TimedOut = true
	}

	final, err := s.store.Get(context.Background(), taskID)
	if err == nil && final.Status == string(contract.StatusKilled) {
		exit := result.ExitCode
		_ = s.store.SetStatus(context.Background(), taskID,
			string(contract.StatusKilled), string(contract.OutcomeKilled), &exit, nil)
		return nil
	}

	status, outcome := mapResult(result)
	// An adapter that reports its own failure maps to nonzero_exit even when
	// the process exited 0; the exit field keeps the real code.
	if settled {
		status, outcome = contract.StatusCompleted, contract.OutcomeCleanExit
		if !success {
			status, outcome = contract.StatusFailed, contract.OutcomeNonzeroExit
		}
	}
	exit := result.ExitCode
	if settled && success {
		exit = 0
	}

	if status == contract.StatusCompleted {
		if err := s.commitTaskChanges(taskID, t.WorktreePath); err != nil {
			s.finish(taskID, contract.StatusFailed, contract.OutcomeCrashed, &exit, "commit task changes: "+err.Error())
			return err
		}
	}

	errMsg := ""
	if status == contract.StatusFailed && settled && !success {
		errMsg = settleMessage
	}
	s.finish(taskID, status, outcome, &exit, errMsg)
	return nil
}

// recordViolations persists the blocked actions a sandbox reported, so
// get_status can surface them after the task has finished.
func (s *Service) recordViolations(taskID string, violations []runner.Violation) {
	if len(violations) == 0 {
		return
	}
	data, err := json.Marshal(violations)
	if err != nil {
		return
	}
	_ = s.store.SetViolations(context.Background(), taskID, string(data))
}

func (s *Service) commitTaskChanges(taskID, worktreePath string) error {
	ctx := context.Background()
	wc := s.git.InWorktree(worktreePath)
	clean, err := wc.IsClean(ctx)
	if err != nil {
		return err
	}
	if clean {
		return nil
	}
	if err := wc.AddAll(ctx); err != nil {
		return err
	}
	staged, err := wc.HasStagedChanges(ctx)
	if err != nil {
		return err
	}
	if !staged {
		return nil
	}
	_, err = wc.Commit(ctx, "task "+taskID)
	return err
}

// defaultPendingGrace bounds the post-exit grace drain: how long the
// supervisor may delay its commit decision while a tracker's Pending reports
// background work still running after the main process exited. pendingGrace
// is a package variable so tests can shorten it; production always uses the
// default.
const defaultPendingGrace = 30 * time.Second

var pendingGrace = defaultPendingGrace

// pendingPollInterval is how often the grace drain re-reads tracker state.
const pendingPollInterval = 100 * time.Millisecond

// waitPendingGrace polls a PendingTracker's Pending until it clears, the
// grace bound expires, or runCtx ends, whichever comes first. It returns
// true only when the run deadline expired during the drain, so the caller
// maps the timeout outcome instead of the exit code.
//
// The drain never extends past runCtx's deadline: ctx.Done is one of the
// select arms, so an expiring deadline ends the wait immediately however
// much grace remains.
//
// Concurrency: Pending is polled here from the supervisor goroutine.
// Observe is called from the runner's stdout and stderr line-writer
// goroutines while the process runs (trackMu guards only the supervisor's
// settled fields, not the tracker), and after Run returns those writers
// have normally stopped. Tracker implementations own their synchronisation
// and must make Pending safe against concurrent Observe; the generic
// events tracker is stateless and always reports not pending.
//
// Grandchild policy: this drain only delays our commit decision; it does
// not keep anything alive. Run has already returned, and the runner's
// WaitDelay may already have killed leftover process-group members that
// were holding the child's pipes open. Detached grandchildren outside the
// process group are not killed by the runner and may still write during
// the grace window, but the drain waits on tracker state, not on them.
func waitPendingGrace(runCtx context.Context, tracker agent.Tracker) bool {
	pt, ok := tracker.(agent.PendingTracker)
	if !ok || !pt.Pending() {
		return false
	}
	timer := time.NewTimer(pendingGrace)
	defer timer.Stop()
	ticker := time.NewTicker(pendingPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-runCtx.Done():
			return runCtx.Err() == context.DeadlineExceeded
		case <-timer.C:
			// Grace expired; proceed with the exit-code mapping unless the
			// run deadline also expired in the meantime.
			return runCtx.Err() == context.DeadlineExceeded
		case <-ticker.C:
			if runCtx.Err() == context.DeadlineExceeded {
				return true
			}
			if !pt.Pending() {
				return false
			}
		}
	}
}

func mapResult(result runner.Result) (contract.TaskStatus, contract.Outcome) {
	switch {
	case result.TimedOut:
		return contract.StatusTimedOut, contract.OutcomeTimedOut
	case result.Canceled:
		return contract.StatusKilled, contract.OutcomeKilled
	case result.ExitCode == 0:
		return contract.StatusCompleted, contract.OutcomeCleanExit
	case result.ExitCode > 0:
		return contract.StatusFailed, contract.OutcomeNonzeroExit
	default:
		return contract.StatusFailed, contract.OutcomeCrashed
	}
}

func (s *Service) watchKill(ctx context.Context, taskID string, cancel func(), done <-chan struct{}) {
	poll := s.pollStatus
	if poll == nil {
		poll = s.store.GetStatusOnly
	}
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-done:
			return
		case <-ticker.C:
			if ctx.Err() != nil {
				return
			}
			// Only the status matters here, and this runs every 200 ms for
			// the whole task lifetime: read the two-column projection, not
			// the full row with its prompt, violations and error.
			//
			// The poll is not interruptible by the run context. When the run
			// deadline expires during a poll, SQLite is interrupted
			// mid-statement and leaves the database connection as a zombie
			// after the store closes: the file handle stays open until the
			// process exits (on Windows, t.TempDir cleanup then fails). The
			// select above still stops this loop on ctx.Done between polls,
			// and busy_timeout bounds the poll itself.
			st, err := poll(context.WithoutCancel(ctx), taskID)
			if err != nil {
				continue
			}
			if st.Status == string(contract.StatusKilled) {
				cancel()
				return
			}
		}
	}
}

func (s *Service) openLog(taskID string) *os.File {
	dir := filepath.Join(s.repoRoot, worktree.DefaultRoot, "logs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil
	}
	file, err := os.OpenFile(filepath.Join(dir, taskID+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil
	}
	return file
}

// Log ingestion is batched. Each output line is queued and one writer goroutine
// appends them to the database in a single transaction every logBatchLines
// lines or logFlushEvery, whichever comes first, while also writing the file
// through a buffer. The queue blocks when full: the writer is its only
// consumer, so a child that outruns the disk is throttled through its own
// output pipe (backpressure) instead of growing memory. With logQueueSize
// records and each line already capped by the runner, the backlog is bounded.
const (
	logQueueSize   = 16
	logBatchLines  = 100
	logFlushEvery  = 50 * time.Millisecond
	logFileBufSize = 64 << 10
)

type logRecord struct {
	stream runner.Stream
	line   string
}

type logSink struct {
	taskID string
	store  *store.Store
	queue  chan logRecord
	file   *bufio.Writer // nil when no log file could be opened
	stop   chan struct{}
	done   chan struct{}
	once   sync.Once
}

func newLogSink(taskID string, st *store.Store, file *os.File) *logSink {
	sink := &logSink{
		taskID: taskID,
		store:  st,
		queue:  make(chan logRecord, logQueueSize),
		stop:   make(chan struct{}),
		done:   make(chan struct{}),
	}
	if file != nil {
		sink.file = bufio.NewWriterSize(file, logFileBufSize)
	}
	go sink.run()
	return sink
}

// append queues one line. It blocks while the queue is full, and may return
// without queueing once the sink is closed (a stream reader can outlive Run
// when a grandchild held the pipe past the drain bound).
func (s *logSink) append(stream runner.Stream, line []byte) {
	record := logRecord{stream: stream, line: string(line)}
	select {
	case s.queue <- record:
	case <-s.stop:
	}
}

// Close drains the queue and flushes the last batch and the file buffer. It is
// idempotent and must be called before the task's terminal status is recorded.
func (s *logSink) Close() {
	s.once.Do(func() {
		close(s.stop)
		<-s.done
	})
}

func (s *logSink) run() {
	defer close(s.done)

	batch := make([]store.EventRecord, 0, logBatchLines)
	ticker := time.NewTicker(logFlushEvery)
	defer ticker.Stop()

	flush := func() {
		if len(batch) > 0 {
			_ = s.store.AppendEvents(context.Background(), s.taskID, batch)
			batch = batch[:0]
		}
		if s.file != nil {
			_ = s.file.Flush()
		}
	}
	consume := func(record logRecord) {
		if s.file != nil {
			_, _ = fmt.Fprintf(s.file, "%s: %s\n", record.stream, record.line)
		}
		batch = append(batch, store.EventRecord{Kind: string(record.stream), Message: record.line})
		if len(batch) >= logBatchLines {
			flush()
		}
	}

	for {
		select {
		case record := <-s.queue:
			consume(record)
		case <-ticker.C:
			flush()
		case <-s.stop:
			// Everything queued before Close must reach the store and the
			// file before the terminal event is written.
			for {
				select {
				case record := <-s.queue:
					consume(record)
				default:
					flush()
					return
				}
			}
		}
	}
}
