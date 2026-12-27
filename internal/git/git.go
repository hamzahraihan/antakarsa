// Package git is the only place in Antakarsa that shells out to the git
// binary. Every invocation uses an argv slice; no shell string is ever built.
// It never runs checkout, reset, clean or stash. When the caller opts in, a
// merge may fast-forward the checked-out base branch after the merge gate has
// produced a clean commit, so the ref, index and files move together; git
// refuses when local changes would be overwritten and the caller reports the
// stale checkout instead.
package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/hamzahraihan/antakarsa/internal/procutil"
)

// ErrGitNotFound means the git binary could not be found on PATH.
var ErrGitNotFound = errors.New("git binary not found")

// ErrOldGit means the installed git is older than the feature needs.
var ErrOldGit = errors.New("git version too old")

// ErrMergeConflict means the two branches do not merge cleanly.
var ErrMergeConflict = errors.New("branches conflict")

// minMergeTreeMinor is the first git 2.x release with `merge-tree --write-tree`
// (git 2.38). Anything older cannot run the merge gate.
const minMergeTreeMinor = 38

// Client runs git commands against one repository. RepoRoot is the working
// tree the client operates on; WorkDir, when set, is the directory the command
// runs in (a task worktree, for example).
type Client struct {
	// RepoRoot is the absolute path of the repository working tree.
	RepoRoot string
	// WorkDir is the directory to run commands in. It defaults to RepoRoot.
	WorkDir string

	// versionMu guards the cached git version below. The probe runs under
	// the lock so concurrent callers share one probe; a failed probe is not
	// cached, so a later call retries it.
	versionMu     sync.Mutex
	versionMajor  int
	versionMinor  int
	versionCached bool

	// execs counts the git processes this client started. InWorktree shares
	// it with the derived client, so a test can count every process a code
	// path spawned through one handle. Nil on a zero-value Client.
	execs *atomic.Int64
}

// ExecCount reports how many git processes this client (including clients
// derived from it by InWorktree) has started. Tests use it to pin the process
// count of a code path.
func (c *Client) ExecCount() int64 {
	if c.execs == nil {
		return 0
	}
	return c.execs.Load()
}

// New returns a Client for the repository at repoRoot.
func New(repoRoot string) *Client {
	return &Client{RepoRoot: repoRoot, execs: new(atomic.Int64)}
}

// InWorktree returns a Client whose commands run inside dir, which may be a
// linked worktree of the same repository. The derived client shares the
// process counter with its parent.
func (c *Client) InWorktree(dir string) *Client {
	return &Client{RepoRoot: c.RepoRoot, WorkDir: dir, execs: c.execs}
}

func (c *Client) dir() string {
	if c.WorkDir != "" {
		return c.WorkDir
	}
	return c.RepoRoot
}

// run executes git with argv and returns stdout. A non-zero exit is returned as
// an error carrying stderr, never as a panic.
func (c *Client) run(ctx context.Context, args ...string) (string, error) {
	stdout, _, err := c.runFull(ctx, args...)
	return stdout, err
}

// runFull executes git and returns stdout, stderr and any error, so callers
// that need to inspect stderr (merge-tree, for example) can do so.
func (c *Client) runFull(ctx context.Context, args ...string) (string, string, error) {
	var stdout bytes.Buffer
	stderr, err := c.runStream(ctx, &stdout, args...)
	return stdout.String(), stderr, err
}

// runStream executes git with argv, writing stdout to out, and returns stderr
// and any error. It is the streaming counterpart of runFull for callers that
// must not buffer unbounded stdout.
func (c *Client) runStream(ctx context.Context, out io.Writer, args ...string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if c.execs != nil {
		c.execs.Add(1)
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	procutil.HideWindow(cmd)
	cmd.Dir = c.dir()

	var stderr bytes.Buffer
	cmd.Stdout = out
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		var execErr *exec.Error
		if errors.As(err, &execErr) {
			return stderr.String(), fmt.Errorf("%w: %v", ErrGitNotFound, execErr)
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return stderr.String(), fmt.Errorf("git %s: %w", strings.Join(args, " "), ctxErr)
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return stderr.String(), fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return stderr.String(), nil
}

// Init creates a new repository whose initial branch is named branch. It is
// used by the test harness and by tooling that bootstraps a workspace.
func (c *Client) Init(ctx context.Context, branch string) error {
	_, err := c.run(ctx, "init", "-b", branch)
	return err
}

// CreateBranch creates a local branch, optionally starting at startPoint. An
// empty startPoint uses the current HEAD.
func (c *Client) CreateBranch(ctx context.Context, branch, startPoint string) error {
	args := []string{"branch", branch}
	if startPoint != "" {
		args = append(args, startPoint)
	}
	_, err := c.run(ctx, args...)
	return err
}

// Version reports the installed git version as major and minor numbers. The
// probe runs once per Client and the result is reused; a failed probe is not
// cached, so the next call retries it.
func (c *Client) Version(ctx context.Context) (major, minor int, err error) {
	c.versionMu.Lock()
	defer c.versionMu.Unlock()
	if c.versionCached {
		return c.versionMajor, c.versionMinor, nil
	}
	out, err := c.run(ctx, "version")
	if err != nil {
		return 0, 0, err
	}
	// "git version 2.49.0.windows.1"
	fields := strings.Fields(strings.TrimSpace(out))
	if len(fields) < 3 {
		return 0, 0, fmt.Errorf("unexpected git version output %q", out)
	}
	parts := strings.Split(fields[2], ".")
	if len(parts) < 2 {
		return 0, 0, fmt.Errorf("unexpected git version output %q", out)
	}
	major, err = strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, fmt.Errorf("parse git major version from %q: %w", out, err)
	}
	minor, err = strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, fmt.Errorf("parse git minor version from %q: %w", out, err)
	}
	c.versionMajor, c.versionMinor, c.versionCached = major, minor, true
	return major, minor, nil
}

// CheckMergeTreeSupport fails when git is too old for `merge-tree --write-tree`.
func (c *Client) CheckMergeTreeSupport(ctx context.Context) error {
	major, minor, err := c.Version(ctx)
	if err != nil {
		return err
	}
	if major < 2 || (major == 2 && minor < minMergeTreeMinor) {
		return fmt.Errorf("%w: merge-tree --write-tree needs git 2.%d or newer, found %d.%d",
			ErrOldGit, minMergeTreeMinor, major, minor)
	}
	return nil
}

// Toplevel resolves the absolute path of the repository working tree that dir
// belongs to. It works inside a linked worktree, where .git is a file.
func (c *Client) Toplevel(ctx context.Context) (string, error) {
	out, err := c.run(ctx, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	path := strings.TrimSpace(out)
	if path == "" {
		return "", errors.New("git rev-parse returned an empty toplevel")
	}
	return filepath.Clean(path), nil
}

// CurrentBranch reports the checked-out branch name. It returns an empty string
// when HEAD is detached.
func (c *Client) CurrentBranch(ctx context.Context) (string, error) {
	out, err := c.run(ctx, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return "", err
	}
	branch := strings.TrimSpace(out)
	if branch == "HEAD" {
		return "", nil
	}
	return branch, nil
}

// ResolveRef resolves ref to a commit hash.
func (c *Client) ResolveRef(ctx context.Context, ref string) (string, error) {
	out, err := c.run(ctx, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// BranchExists reports whether a local branch exists.
func (c *Client) BranchExists(ctx context.Context, branch string) (bool, error) {
	_, _, err := c.runFull(ctx, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	if err == nil {
		return true, nil
	}
	if strings.Contains(err.Error(), "needed a single revision") {
		return false, nil
	}
	// --quiet suppresses output and exits non-zero when the ref is missing.
	return false, nil
}

// IsIgnored reports whether path is matched by any ignore rule. It is how the
// worktree module decides whether it must append .ak/ to .gitignore.
func (c *Client) IsIgnored(ctx context.Context, path string) (bool, error) {
	_, _, err := c.runFull(ctx, "check-ignore", "-q", "--", path)
	if err == nil {
		return true, nil
	}
	if strings.Contains(err.Error(), "exit status 1") || strings.Contains(err.Error(), "no such path") {
		return false, nil
	}
	return false, nil
}

// Worktree is one entry of `git worktree list`.
type Worktree struct {
	Path   string
	HEAD   string
	Branch string
	Bare   bool
}

// WorktreeAdd creates a worktree at path on a new branch based on base.
func (c *Client) WorktreeAdd(ctx context.Context, path, branch, base string) error {
	_, err := c.run(ctx, "worktree", "add", "-b", branch, "--", path, base)
	return err
}

// WorktreeAddExisting creates a worktree at path from an existing branch.
func (c *Client) WorktreeAddExisting(ctx context.Context, path, branch string) error {
	_, err := c.run(ctx, "worktree", "add", "--", path, branch)
	return err
}

// WorktreeList parses `git worktree list --porcelain` into structured entries.
// The porcelain format is stable across git versions, unlike the default output.
func (c *Client) WorktreeList(ctx context.Context) ([]Worktree, error) {
	out, err := c.run(ctx, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var worktrees []Worktree
	var current *Worktree
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case strings.HasPrefix(line, "worktree "):
			if current != nil {
				worktrees = append(worktrees, *current)
			}
			current = &Worktree{Path: strings.TrimPrefix(line, "worktree ")}
		case strings.HasPrefix(line, "HEAD ") && current != nil:
			current.HEAD = strings.TrimPrefix(line, "HEAD ")
		case strings.HasPrefix(line, "branch ") && current != nil:
			ref := strings.TrimPrefix(line, "branch ")
			current.Branch = strings.TrimPrefix(ref, "refs/heads/")
		case line == "bare" && current != nil:
			current.Bare = true
		case line == "detached" && current != nil:
			current.Branch = ""
		}
	}
	if current != nil {
		worktrees = append(worktrees, *current)
	}
	return worktrees, nil
}

// WorktreeRemove removes the worktree at path. It refuses a dirty worktree
// unless force is set, and git refuses to remove the main worktree regardless.
func (c *Client) WorktreeRemove(ctx context.Context, path string, force bool) error {
	args := []string{"worktree", "remove"}
	if force {
		args = append(args, "--force")
	}
	args = append(args, "--", path)
	_, err := c.run(ctx, args...)
	return err
}

// WorktreePrune clears bookkeeping for worktrees deleted outside git.
func (c *Client) WorktreePrune(ctx context.Context) error {
	_, err := c.run(ctx, "worktree", "prune")
	return err
}

// StatusPorcelain reports the raw `git status --porcelain` output for the
// worktree. An empty result means the worktree is clean.
func (c *Client) StatusPorcelain(ctx context.Context) (string, error) {
	return c.run(ctx, "status", "--porcelain")
}

// IsClean reports whether the worktree has no staged, unstaged or untracked
// changes.
func (c *Client) IsClean(ctx context.Context) (bool, error) {
	out, err := c.StatusPorcelain(ctx)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) == "", nil
}

// IsCleanReadOnly is IsClean without optional locks: it does not refresh the
// index or write any file, which is what read-only scans such as prune dry-run
// need.
func (c *Client) IsCleanReadOnly(ctx context.Context) (bool, error) {
	out, err := c.run(ctx, "--no-optional-locks", "status", "--porcelain")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) == "", nil
}

// UnmergedCommits counts commits on branch that are not reachable from base.
func (c *Client) UnmergedCommits(ctx context.Context, branch, base string) (int, error) {
	out, err := c.run(ctx, "rev-list", "--count", base+".."+branch)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return 0, fmt.Errorf("parse commit count %q: %w", out, err)
	}
	return n, nil
}

// Diff returns the diff of branch against base, optionally limited to a stat
// summary. The diff is the reviewable change a user sees before merging.
func (c *Client) Diff(ctx context.Context, base, branch string, stat bool) (string, error) {
	args := []string{"diff"}
	if stat {
		args = append(args, "--stat")
	}
	args = append(args, base+"..."+branch)
	return c.run(ctx, args...)
}

// DiffCapBytes is the most diff output DiffCapped keeps, 2 MiB. A larger change
// is truncated instead of being buffered in full.
const DiffCapBytes = 2 << 20

// DiffCapped returns the diff of branch against base, streaming stdout and
// keeping at most DiffCapBytes of it. truncated reports that git produced more
// output than the cap; the excess is drained and discarded so the child never
// blocks on a full pipe.
func (c *Client) DiffCapped(ctx context.Context, base, branch string) (diff string, truncated bool, err error) {
	out := &capWriter{limit: DiffCapBytes}
	_, err = c.runStream(ctx, out, "diff", base+"..."+branch)
	return out.String(), out.truncated, err
}

// capWriter keeps at most limit bytes of what is written to it and discards the
// rest, so a caller can bound memory without stalling the child process.
type capWriter struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (w *capWriter) Write(p []byte) (int, error) {
	remaining := w.limit - w.buf.Len()
	if remaining <= 0 {
		if len(p) > 0 {
			w.truncated = true
		}
		return len(p), nil
	}
	if len(p) > remaining {
		w.buf.Write(p[:remaining])
		w.truncated = true
		return len(p), nil
	}
	w.buf.Write(p)
	return len(p), nil
}

func (w *capWriter) String() string { return w.buf.String() }

// DiffIsEmpty reports whether the three-dot diff between the two resolved tips
// is empty. It runs `git diff --quiet`, which exits 1 as soon as it knows there
// are changes, instead of listing every changed path: the merge gate only asks
// whether there is anything to merge.
func (c *Client) DiffIsEmpty(ctx context.Context, pair RefPair) (bool, error) {
	_, _, err := c.runFull(ctx, "diff", "--quiet", pair.Base+"..."+pair.Branch)
	if err == nil {
		return true, nil
	}
	if isExitStatus(err, 1) {
		return false, nil
	}
	return false, err
}

// MergeTreeResult is the outcome of a merge-tree check.
type MergeTreeResult struct {
	// Tree is the tree object of a clean merge; empty when there is a conflict.
	Tree string
	// Conflicts lists the paths that conflict, one per stage.
	Conflicts []string
}

// MergeTree runs `git merge-tree --write-tree` to detect conflicts without
// touching the index or working tree. A clean merge returns a result with no
// conflicts; a conflicting merge returns ErrMergeConflict wrapping the paths.
// It distinguishes conflicts (exit 1) from real errors (exit > 1).
func (c *Client) MergeTree(ctx context.Context, base, branch string) (MergeTreeResult, error) {
	if err := c.CheckMergeTreeSupport(ctx); err != nil {
		return MergeTreeResult{}, err
	}
	return c.mergeTree(ctx, base, branch)
}

// MergeTreeAt is MergeTree on already-resolved tips, so a caller that resolved
// them (the merge gate) does not pay for resolution twice.
func (c *Client) MergeTreeAt(ctx context.Context, pair RefPair) (MergeTreeResult, error) {
	if err := c.CheckMergeTreeSupport(ctx); err != nil {
		return MergeTreeResult{}, err
	}
	return c.mergeTree(ctx, pair.Base, pair.Branch)
}

func (c *Client) mergeTree(ctx context.Context, base, branch string) (MergeTreeResult, error) {
	stdout, stderr, err := c.runFull(ctx, "merge-tree", "--write-tree", "--name-only", "--no-messages", base, branch)
	if err == nil {
		return MergeTreeResult{Tree: firstLine(stdout)}, nil
	}
	if ctx.Err() != nil {
		return MergeTreeResult{}, err
	}
	// A conflict exits 1 and prints the conflicted paths. Anything else is a
	// real error (bad ref, missing object) and must not be reported as a conflict.
	if isExitStatus(err, 1) {
		// merge-tree prints the merged tree OID on the first line even when
		// the merge conflicts; only the lines after it are conflicted paths.
		conflicts := splitLines(stdout)
		if len(conflicts) > 0 {
			conflicts = conflicts[1:]
		}
		if len(conflicts) == 0 {
			return MergeTreeResult{}, fmt.Errorf("git merge-tree reported a conflict with no paths")
		}
		return MergeTreeResult{Conflicts: conflicts}, fmt.Errorf("%w: %s",
			ErrMergeConflict, strings.Join(conflicts, ", "))
	}
	msg := strings.TrimSpace(stderr)
	if msg == "" {
		msg = err.Error()
	}
	return MergeTreeResult{}, fmt.Errorf("git merge-tree: %s", msg)
}

// MergeFastForwardOnly fast-forwards the current branch of this worktree to
// revision, refusing anything but a fast-forward. The merge gate uses it only
// after writing a clean merge commit, only when the caller opted in, and only
// on a worktree that has the base branch checked out, so the checkout does not
// keep a stale index.
func (c *Client) MergeFastForwardOnly(ctx context.Context, revision string) error {
	_, err := c.mergeFastForwardOnly(ctx, revision)
	return err
}

// mergeFastForwardOnly runs the fast-forward merge and reports git's error
// (if any) without claiming anything about the resulting ref.
func (c *Client) mergeFastForwardOnly(ctx context.Context, revision string) (string, error) {
	return c.run(ctx, "merge", "--ff-only", "--no-edit", revision)
}

// MergeFastForwardOnlyWithRef is MergeFastForwardOnly plus the ref HEAD
// points at after the attempt, so a caller does not pay a second rev-parse
// just to learn the outcome of a clean fast-forward.
//
// On success the returned ref is revision itself: a successful
// `merge --ff-only revision` has moved HEAD to revision, so no extra
// resolve is spawned. Callers should pass a full commit hash, as the merge
// gate does, if they compare the result against one.
//
// On failure git may or may not have moved the ref (a refusal leaves it
// untouched; a failure after the update leaves it at revision), so the
// ref cannot be inferred. Only then is HEAD resolved, exactly as the
// caller resolved it before; ffErr carries the merge failure and
// resolveErr is non-nil only when that fallback resolve failed (now is
// then empty).
func (c *Client) MergeFastForwardOnlyWithRef(ctx context.Context, revision string) (now string, ffErr error, resolveErr error) {
	if _, err := c.mergeFastForwardOnly(ctx, revision); err != nil {
		now, resolveErr = c.ResolveRef(ctx, "HEAD")
		return now, err, resolveErr
	}
	return revision, nil, nil
}

// MergeCommit merges branch into the current branch with an explicit commit
// message. It is used by the merge gate after its checks pass.
func (c *Client) MergeCommit(ctx context.Context, branch, message string) error {
	_, err := c.run(ctx, "merge", "--no-ff", "--no-edit", "-m", message, branch)
	return err
}

// AddAll stages every change in the worktree except Antakarsa's own .ak/
// state directory. The .gitignore append that ignores .ak/ is an
// uncommitted edit to the main worktree by design, so a child worktree's
// checkout does not carry it; without the exclusion, a state database an
// antakarsa invocation inside the worktree creates (for example the
// launched agent checking sibling tasks) would be swept into the task
// commit.
func (c *Client) AddAll(ctx context.Context) error {
	_, err := c.run(ctx, "add", "-A", "--", ".", ":(exclude).ak", ":(exclude).ak/**")
	return err
}

// Commit records the staged changes with message and returns the new commit.
func (c *Client) Commit(ctx context.Context, message string) (string, error) {
	if _, err := c.run(ctx, "commit", "--no-gpg-sign", "-m", message); err != nil {
		return "", err
	}
	return c.ResolveRef(ctx, "HEAD")
}

// HasStagedChanges reports whether the index differs from HEAD.
func (c *Client) HasStagedChanges(ctx context.Context) (bool, error) {
	_, _, err := c.runFull(ctx, "diff", "--cached", "--quiet")
	if err == nil {
		return false, nil
	}
	if isExitStatus(err, 1) {
		return true, nil
	}
	return false, err
}

// isExitStatus reports whether err is a git command exiting with code.
func isExitStatus(err error, code int) bool {
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode() == code
	}
	return strings.Contains(err.Error(), "exit status "+strconv.Itoa(code))
}

func splitLines(s string) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		out = append(out, line)
	}
	return out
}

func firstLine(s string) string {
	lines := splitLines(s)
	if len(lines) == 0 {
		return ""
	}
	return lines[0]
}
