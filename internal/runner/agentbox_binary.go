package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/platform"
	"github.com/hamzahraihan/antakarsa/internal/procutil"
)

// agentboxCLI runs an agent under the real `agentbox` binary:
//
//	agentbox run --project <worktree> --json --net <off|proxy> [--config <toml>]
//	    [--cpu-limit <seconds>] [--memory-limit <bytes>] [--timeout <seconds>]
//	    -- <agent-path> <agent-args...>
//
// agentbox prints one JSON event per line on stdout (schema version 1). The
// adapter unwraps the child's stdout and stderr and turns a `denied` event into
// an Antakarsa violation. Anything the profile asks for that agentbox cannot
// honour makes Build fail; it is never silently dropped.
type agentboxCLI struct {
	binary string
}

// NewAgentboxCLI returns a Sandbox that wraps the agentbox binary at
// binaryPath. An empty path means the binary is looked up on PATH. The
// returned error names a missing binary so the runner fails before it
// starts the child, not after it is halfway through a task.
func NewAgentboxCLI(binaryPath string) (Sandbox, error) {
	bin := binaryPath
	if bin == "" {
		bin = "agentbox"
	}
	if _, err := exec.LookPath(bin); err != nil {
		return nil, fmt.Errorf("runner: agentbox: %w", err)
	}
	return agentboxCLI{binary: bin}, nil
}

// Name implements Sandbox.
func (s agentboxCLI) Name() string { return "agentbox" }

// agentboxKeptEnv is the child environment agentbox itself constructs: an
// empty environment plus this allowlist. Agentbox never passes inherited
// variables beyond it. A profile may still name other variables (contract
// v5): Build stages the named values that are set in the host environment
// into the seed directory (0600, removed at run end) and the bootstrap
// wrapper exports them before exec'ing the agent, because that wrapper is
// agentbox's own child process and the variables become part of the
// child's environment from inside the sandbox. A named variable that is
// not set on the host is skipped, never invented.
var agentboxKeptEnv = map[string]bool{
	"PATH": true,
	"HOME": true,
	"LANG": true,
	"TERM": true,
}

// validEnvName reports whether name is a plain environment variable name:
// a letter or underscore followed by letters, digits or underscores. A
// profile names variables, never assignments, so anything else (including
// an embedded '=') is refused rather than quoted into the seed.
func validEnvName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		switch {
		case r == '_', 'A' <= r && r <= 'Z', 'a' <= r && r <= 'z':
		case i > 0 && '0' <= r && r <= '9':
		default:
			return false
		}
	}
	return true
}

// profileEnvAssignments resolves a profile's env names against the host
// environment the command would inherit: the first occurrence of a name in
// environ wins (the same values the child would see unconfined). Names
// agentbox itself supplies are skipped — the sandbox supplies them — as
// are names absent from environ. A nil environ means the real host
// environment, matching how a nil Command.Env inherits.
func profileEnvAssignments(profile agent.Profile, environ []string) [][2]string {
	if environ == nil {
		environ = os.Environ()
	}
	values := map[string]string{}
	for _, entry := range environ {
		name, value, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if _, seen := values[name]; !seen {
			values[name] = value
		}
	}
	var assignments [][2]string
	seen := map[string]bool{}
	for _, name := range profile.Env {
		if seen[name] || agentboxKeptEnv[name] {
			continue
		}
		seen[name] = true
		if value, ok := values[name]; ok {
			assignments = append(assignments, [2]string{name, value})
		}
	}
	return assignments
}

// seedEnvFileName is the staged file (at the staging directory's root, not
// under the sandbox HOME) holding the exported profile variables the
// bootstrap wrapper sources before exec. It shares the seed directory's
// 0700/0600 discipline and lifetime, so a secret staged here lives exactly
// as long as a seeded config file would.
const seedEnvFileName = ".antakarsa-env.sh"

// seedEnvScript renders assignments as export lines with single-quote
// escaping, so any value without a NUL — quotes, dollar signs, backticks,
// newlines — reaches the child byte for byte.
func seedEnvScript(assignments [][2]string) string {
	var b strings.Builder
	for _, assignment := range assignments {
		escaped := strings.ReplaceAll(assignment[1], "'", `'\''`)
		fmt.Fprintf(&b, "export %s='%s'\n", assignment[0], escaped)
	}
	return b.String()
}

// agentboxHidesPath reports whether agentbox masks path in its sandbox (a WSL
// host hides /mnt unless --allow-mnt is passed). It is a variable so a test can
// force the answer on any host; the WSL decision itself lives in platform.
var agentboxHidesPath = platform.AgentboxHidesPath

// Build implements Sandbox.
func (s agentboxCLI) Build(cmd agent.Command, profile agent.Profile, spec SandboxSpec) (agent.Command, error) {
	if spec.Worktree == "" {
		return agent.Command{}, fmt.Errorf("runner: agentbox: a worktree is required")
	}
	if err := checkAgentboxProfile(profile, spec); err != nil {
		return agent.Command{}, err
	}
	if err := checkPersistentHome(spec); err != nil {
		return agent.Command{}, err
	}
	allowMnt, err := checkAgentboxMounts(profile, spec)
	if err != nil {
		return agent.Command{}, err
	}
	// Read-only profile files under the host home are staged and copied into
	// the sandbox HOME by a bootstrap wrapper (see stageHomeFiles), and the
	// same wrapper exports profile-named environment variables that are set
	// on the host. This runs after the profile check, so a refused profile
	// never copies or stages anything.
	stagedFiles, stagedDirs, envStaged, seedDir, err := stageHomeFiles(profile, spec, profileEnvAssignments(profile, cmd.Env))
	if err != nil {
		return agent.Command{}, err
	}

	args := []string{"run", "--project", spec.Worktree, "--json"}
	var temporary string
	if len(profile.NetworkHosts) > 0 {
		configFile, dir, err := writeProxyConfig(profile.NetworkHosts)
		if err != nil {
			if seedDir != "" {
				os.RemoveAll(seedDir)
			}
			return agent.Command{}, err
		}
		temporary = dir
		args = append(args, "--net", "proxy", "--config", configFile)
	} else {
		// Always explicit: the recorded mode is the mode that ran even if
		// agentbox's own default changes.
		args = append(args, "--net", "off")
	}
	if spec.Limits.CPUSeconds > 0 {
		args = append(args, "--cpu-limit", strconv.Itoa(spec.Limits.CPUSeconds))
	}
	if spec.Limits.MemoryBytes > 0 {
		args = append(args, "--memory-limit", strconv.FormatInt(spec.Limits.MemoryBytes, 10))
	}
	if spec.Limits.WallClockSeconds > 0 {
		args = append(args, "--timeout", strconv.Itoa(spec.Limits.WallClockSeconds))
	}
	if spec.PersistentHome != "" {
		// Created with owner-only mode when missing; an existing directory
		// keeps its mode. Cleanup below never removes it: persistence
		// across runs is the point of the flag.
		if err := os.MkdirAll(spec.PersistentHome, 0o700); err != nil {
			if seedDir != "" {
				os.RemoveAll(seedDir)
			}
			if temporary != "" {
				os.RemoveAll(temporary)
			}
			return agent.Command{}, fmt.Errorf("runner: agentbox: create persistent home: %w", err)
		}
		args = append(args, "--home-dir", spec.PersistentHome)
	}
	for _, path := range extraWritablePaths(profile, spec) {
		// Extra writable binds (contract v7): created with owner-only
		// mode when missing, like the persistent home; an existing
		// directory keeps its mode. Cleanup never removes them.
		if err := os.MkdirAll(path, 0o700); err != nil {
			if seedDir != "" {
				os.RemoveAll(seedDir)
			}
			if temporary != "" {
				os.RemoveAll(temporary)
			}
			return agent.Command{}, fmt.Errorf("runner: agentbox: create writable path %q: %w", path, err)
		}
		args = append(args, "--writable-path", path)
	}
	if allowMnt {
		// Opt-in for a WSL host: without it agentbox masks /mnt before it
		// changes into the project, so a worktree on a Windows drive could
		// not even start. /mnt stays read-only; the project, home and
		// writable-path binds under it are applied after the mask.
		args = append(args, "--allow-mnt")
	}
	if seedDir != "" {
		// Bootstrap wrapper: copy the staged files into the sandbox HOME,
		// then exec the real agent with its argv unchanged. The shell is
		// agentbox's own child process, so the agent's prompt and exit code
		// are preserved by the exec.
		args = append(args, "--", "/bin/sh", "-c", seedScript(stagedFiles, stagedDirs, envStaged), "sh", seedDir, cmd.Path)
	} else {
		args = append(args, "--", cmd.Path)
	}
	args = append(args, cmd.Args...)

	wrapped := agent.Command{
		Path:  s.binary,
		Args:  args,
		Dir:   cmd.Dir,
		Env:   cmd.Env,
		Stdin: cmd.Stdin,
	}
	var cleanups []func() error
	if temporary != "" {
		cleanups = append(cleanups, func() error { return os.RemoveAll(temporary) })
	}
	if seedDir != "" {
		cleanups = append(cleanups, func() error { return os.RemoveAll(seedDir) })
	}
	if len(cleanups) > 0 {
		wrapped.Cleanup = func() error {
			var first error
			for _, cleanup := range cleanups {
				if err := cleanup(); err != nil && first == nil {
					first = err
				}
			}
			return first
		}
	}
	return wrapped, nil
}

// checkAgentboxProfile refuses what agentbox cannot enforce. agentbox makes
// every path outside the project read-only and grants writes only inside the
// project, its ephemeral HOME and /tmp; it starts the child with a fixed
// environment allowlist. Contract v4 maps the profile's home-relative paths
// onto that sandbox HOME: a writable path under the host home is writable
// there (ephemerally), and a read-only file or directory tree under the host
// home is staged and copied in by Build. Contract v5 maps profile env names
// the same way: a name agentbox supplies itself needs nothing, and any
// other valid name is honoured by the bootstrap wrapper exporting the host
// value when one is set (an unset name is documented as skipped). Contract
// v6: when Spec.PersistentHome is set, the sandbox HOME is a caller-owned
// directory agentbox keeps, so the home-relative writes above persist
// across runs instead of expiring with the run. Contract v7: a writable
// path outside both the worktree and the host home is bound writable at its
// real path with --writable-path (created if missing, caller-owned, never
// deleted), except the filesystem root, the host home itself, the main
// working tree, the common git directory and the host's hidden credential
// subtrees, which are refused below. Silently narrowing the boundary is
// what the contract forbids, so each unhonourable field is an error.
func checkAgentboxProfile(profile agent.Profile, spec SandboxSpec) error {
	for _, name := range profile.Env {
		if !validEnvName(name) {
			return fmt.Errorf("runner: agentbox: profile env entry %q is not a variable name", name)
		}
	}
	for _, path := range profile.WritablePaths {
		if withinWorktree(spec.Worktree, path) {
			continue
		}
		if spec.Home != "" && resolvedPath(path) == resolvedPath(spec.Home) {
			return fmt.Errorf(
				"runner: agentbox: cannot make %q writable; it is the host home, and the sandbox HOME must be its own directory",
				path,
			)
		}
		if hiddenHomePath(spec.Home, path) {
			return fmt.Errorf(
				"runner: agentbox: cannot make %q writable; it is inside a hidden credential subtree of the host home",
				path,
			)
		}
		if _, ok := homeRelative(spec.Home, path); ok {
			// The sandbox HOME is writable at the same home-relative
			// location; writes are discarded when the run ends (unless a
			// persistent home keeps them, contract v6).
			continue
		}
		// Anything else is bound writable at its real path (contract v7),
		// except the locations a profile must never unlock.
		if resolved := resolvedPath(path); filepath.Dir(resolved) == resolved {
			return fmt.Errorf(
				"runner: agentbox: cannot make %q writable; it is the filesystem root",
				path,
			)
		}
		if spec.CommonGitDir != "" && pathWithin(spec.CommonGitDir, path) {
			return fmt.Errorf(
				"runner: agentbox: cannot make %q writable; it is inside the common git directory",
				path,
			)
		}
		if spec.MainTree != "" && pathWithin(spec.MainTree, path) {
			return fmt.Errorf(
				"runner: agentbox: cannot make %q writable; it is inside the main working tree",
				path,
			)
		}
	}
	for _, path := range profile.ReadOnlyPaths {
		if withinWorktree(spec.Worktree, path) {
			return fmt.Errorf(
				"runner: agentbox: cannot make %q read-only inside the writable worktree",
				path,
			)
		}
		// A read-only path under the host home is staged and copied into
		// the sandbox HOME by Build; one anywhere else is readable through
		// agentbox's read-only host mount. Either way it is honoured.
	}
	// A path cannot be both writable and read-only: agentbox can only
	// honour one of the two for an overlapping pair, and silently picking
	// one would widen the writable boundary or drop the read-only
	// protection. Overlap in either direction (ancestor, descendant or
	// equal, all covered by pathWithin) is refused. Sibling paths under a
	// common parent do not overlap and stay allowed.
	for _, writable := range profile.WritablePaths {
		for _, readOnly := range profile.ReadOnlyPaths {
			if pathWithin(writable, readOnly) || pathWithin(readOnly, writable) {
				return fmt.Errorf(
					"runner: agentbox: writable path %q overlaps read-only path %q; a path cannot be both writable and read-only",
					writable, readOnly,
				)
			}
		}
	}
	for _, path := range []string{spec.CommonGitDir, spec.MainTree, spec.Home} {
		if path != "" && withinWorktree(spec.Worktree, path) {
			return fmt.Errorf(
				"runner: agentbox: cannot make %q read-only inside the writable worktree",
				path,
			)
		}
	}
	return nil
}

// maxStagedFileBytes caps one staged read-only file named directly by a
// profile. Profile read-only files are config files; a larger file is a
// state database the caller probably meant as writable, and copying it
// into a seed would import the host's whole agent history (and every
// credential in it) into the sandbox.
const maxStagedFileBytes = 16 << 20

// maxStagedTreeFileBytes caps one file inside a staged read-only directory
// tree, and maxStagedTotalBytes caps everything staged for one launch.
// Directory trees are caches (downloaded plugin packages and their native
// binaries), whose member files legitimately exceed the config-file cap;
// the total cap is the resource bound that keeps a cache tree from filling
// the staging filesystem. Both are variables so tests can shrink them
// instead of staging hundreds of megabytes.
var (
	maxStagedTreeFileBytes int64 = 64 << 20
	maxStagedTotalBytes    int64 = 512 << 20
)

// stageHomeFiles copies each read-only profile path that lives under the
// host home into a private staging directory and returns the staged files'
// and directory trees' home-relative paths (slash-separated), whether a
// staged env file is present, plus the staging directory. envAssign holds
// the profile-named environment variables to stage alongside the files
// (contract v5): when non-empty they are written to seedEnvFileName at the
// staging root, mode 0600, for the bootstrap wrapper to source. A path
// may name a regular file (capped by maxStagedFileBytes) or a directory
// tree (capped per file and in total; symlinks inside a tree are not
// followed or reproduced, and empty directories are not recreated). Build
// wraps the agent in a bootstrap shell that copies the staged files into
// the sandbox HOME before exec'ing the agent, because agentbox owns that
// HOME and Antakarsa cannot write into it from the host. The directory is
// mode 0700 (MkdirTemp's default) and each file 0600; the caller removes
// the directory when the run ends. A missing, unstageable or oversized
// source is an error naming the path, never a silent skip — with one
// stated exception: symlinks inside a staged tree are skipped, because
// following one could import files from outside the tree the profile
// named.
func stageHomeFiles(profile agent.Profile, spec SandboxSpec, envAssign [][2]string) (files []string, dirs []string, envStaged bool, dir string, err error) {
	seen := map[string]bool{}
	var total int64
	fail := func(err error) ([]string, []string, bool, string, error) {
		if dir != "" {
			os.RemoveAll(dir)
		}
		return nil, nil, false, "", err
	}
	ensureDir := func() error {
		if dir != "" {
			return nil
		}
		var err error
		dir, err = os.MkdirTemp(seedStagingParent(spec), "antakarsa-agentbox-seed-")
		if err != nil {
			return fmt.Errorf("create seed directory: %w", err)
		}
		return nil
	}
	copyIntoStaging := func(source, slash string) error {
		if err := ensureDir(); err != nil {
			return err
		}
		dest := filepath.Join(dir, filepath.FromSlash(slash))
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return err
		}
		src, err := os.Open(source)
		if err != nil {
			return err
		}
		dst, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			src.Close()
			return err
		}
		_, copyErr := io.Copy(dst, src)
		closeErr := dst.Close()
		src.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	}
	quotable := func(slash string) bool {
		return !strings.ContainsAny(slash, "'\"`$\\\n\r")
	}
	for _, p := range profile.ReadOnlyPaths {
		rel, ok := homeRelative(spec.Home, p)
		if !ok {
			continue
		}
		slash := filepath.ToSlash(rel)
		if slash == "." {
			return fail(fmt.Errorf("runner: agentbox: cannot stage read-only path %q: the host home itself cannot be seeded into the sandbox HOME", p))
		}
		if !quotable(slash) {
			return fail(fmt.Errorf("runner: agentbox: cannot stage read-only path %q: its home-relative name %q cannot be quoted safely", p, slash))
		}
		source := resolvePath(p)
		info, err := os.Stat(source)
		if err != nil {
			return fail(fmt.Errorf("runner: agentbox: cannot stage read-only path %q: %w", p, err))
		}
		switch {
		case info.IsDir():
			stagedAny := false
			err = filepath.WalkDir(source, func(wp string, entry fs.DirEntry, walkErr error) error {
				if walkErr != nil {
					return fmt.Errorf("runner: agentbox: cannot stage read-only path %q: %w", p, walkErr)
				}
				if wp == source || entry.IsDir() {
					return nil
				}
				if entry.Type()&fs.ModeSymlink != 0 {
					return nil
				}
				if !entry.Type().IsRegular() {
					return fmt.Errorf("runner: agentbox: cannot stage read-only path %q: %q is not a regular file", p, wp)
				}
				memberRel, err := filepath.Rel(source, wp)
				if err != nil {
					return fmt.Errorf("runner: agentbox: cannot stage read-only path %q: %w", p, err)
				}
				memberSlash := slash + "/" + filepath.ToSlash(memberRel)
				if !quotable(memberSlash) {
					return fmt.Errorf("runner: agentbox: cannot stage read-only path %q: its home-relative name %q cannot be quoted safely", p, memberSlash)
				}
				if seen[memberSlash] {
					return nil
				}
				memberInfo, err := entry.Info()
				if err != nil {
					return fmt.Errorf("runner: agentbox: cannot stage read-only path %q: %w", p, err)
				}
				if memberInfo.Size() > maxStagedTreeFileBytes {
					return fmt.Errorf("runner: agentbox: cannot stage read-only path %q: %q (%d bytes) exceeds the %d byte staging cap", p, wp, memberInfo.Size(), maxStagedTreeFileBytes)
				}
				total += memberInfo.Size()
				if total > maxStagedTotalBytes {
					return fmt.Errorf("runner: agentbox: cannot stage read-only path %q: staged files exceed the %d byte total staging cap", p, maxStagedTotalBytes)
				}
				if err := copyIntoStaging(wp, memberSlash); err != nil {
					return fmt.Errorf("runner: agentbox: stage read-only path %q: %w", p, err)
				}
				seen[memberSlash] = true
				stagedAny = true
				return nil
			})
			if err != nil {
				return fail(err)
			}
			// The bootstrap copies the whole staged tree with one cp -R,
			// so a tree only joins the script when at least one file was
			// staged into it; an empty tree seeds nothing.
			if stagedAny {
				dirs = append(dirs, slash)
			}
		case info.Mode().IsRegular():
			if seen[slash] {
				continue
			}
			if info.Size() > maxStagedFileBytes {
				return fail(fmt.Errorf("runner: agentbox: cannot stage read-only path %q: %d bytes exceeds the %d byte staging cap", p, info.Size(), maxStagedFileBytes))
			}
			total += info.Size()
			if total > maxStagedTotalBytes {
				return fail(fmt.Errorf("runner: agentbox: cannot stage read-only path %q: staged files exceed the %d byte total staging cap", p, maxStagedTotalBytes))
			}
			if err := copyIntoStaging(source, slash); err != nil {
				return fail(fmt.Errorf("runner: agentbox: stage read-only path %q: %w", p, err))
			}
			seen[slash] = true
			files = append(files, slash)
		default:
			return fail(fmt.Errorf("runner: agentbox: cannot stage read-only path %q: not a regular file or directory", p))
		}
	}
	if len(envAssign) > 0 {
		// The env file sits at the staging root beside the home-relative
		// tree; a profile that seeds a path of the same name would collide
		// with it, so refuse rather than overwrite either side.
		collides := seen[seedEnvFileName]
		for _, d := range dirs {
			collides = collides || d == seedEnvFileName
		}
		if collides {
			return fail(fmt.Errorf("runner: agentbox: cannot stage profile environment: seed file %q collides with a staged read-only path", seedEnvFileName))
		}
		if err := ensureDir(); err != nil {
			return fail(fmt.Errorf("runner: agentbox: stage profile environment: %w", err))
		}
		if err := os.WriteFile(filepath.Join(dir, seedEnvFileName), []byte(seedEnvScript(envAssign)), 0o600); err != nil {
			return fail(fmt.Errorf("runner: agentbox: stage profile environment: %w", err))
		}
		envStaged = true
	}
	return files, dirs, envStaged, dir, nil
}

// seedStagingParent chooses where the staging directory is created. The
// child reads it from inside the sandbox, so it must sit on a host path the
// sandbox mounts read-only: agentbox's bubblewrap backend gives the child a
// private /tmp, which hides the host /tmp entirely (the December 8 evidence
// run seeded from /var/tmp for exactly this reason). /var/tmp is therefore
// preferred on Unix; the host home (read-only mounted, except for hidden
// credential directories) is the fallback, then the OS temp dir, which is
// what non-Linux test hosts use, where no sandbox runs.
func seedStagingParent(spec SandboxSpec) string {
	if runtime.GOOS != "windows" {
		if info, err := os.Stat("/var/tmp"); err == nil && info.IsDir() {
			return "/var/tmp"
		}
	}
	if spec.Home != "" {
		return spec.Home
	}
	return ""
}

// seedScript is the POSIX shell the bootstrap wrapper runs inside the
// sandbox: copy each staged file from $1 (the staging directory, passed as
// the first argument after the script name) into the matching home-relative
// location under the sandbox HOME, source the staged env file when one is
// present (contract v5), then replace the shell with the agent.
// Staged directory trees are copied with one cp -R each rather than a line
// per member file: a plugin cache holds tens of thousands of files, and a
// per-file script would exceed the OS limit on a single argument.
// `shift` drops $1 (the staging directory; $0 is the placeholder script
// name and is not shifted) so "$@" is exactly the agent argv.
func seedScript(files, dirs []string, envStaged bool) string {
	var b strings.Builder
	b.WriteString("set -eu; ")
	for _, rel := range files {
		if dir := path.Dir(rel); dir != "." {
			fmt.Fprintf(&b, "mkdir -p \"$HOME/%s\"; ", dir)
		}
		fmt.Fprintf(&b, "cp \"$1/%s\" \"$HOME/%s\"; ", rel, rel)
	}
	for _, rel := range dirs {
		if dir := path.Dir(rel); dir != "." {
			fmt.Fprintf(&b, "mkdir -p \"$HOME/%s\"; ", dir)
		}
		fmt.Fprintf(&b, "cp -R \"$1/%s\" \"$HOME/%s\"; ", rel, rel)
	}
	if envStaged {
		fmt.Fprintf(&b, ". \"$1/%s\"; ", seedEnvFileName)
	}
	b.WriteString("shift; exec \"$@\"")
	return b.String()
}

// withinWorktree reports whether path resolves inside worktree.
func withinWorktree(worktree, path string) bool {
	return pathWithin(worktree, path)
}

// homeRelative returns path made relative to home when path resolves inside
// home (including home itself, "."). The home may be empty when the caller
// has no host home to map against.
func homeRelative(home, path string) (string, bool) {
	if home == "" {
		return "", false
	}
	root, err := filepath.Abs(home)
	if err != nil {
		return "", false
	}
	target, err := filepath.Abs(path)
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(resolvePath(root), resolvePath(target))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return rel, true
}

// pathWithin reports whether path resolves inside root.
func pathWithin(root, path string) bool {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	target, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(resolvePath(rootAbs), resolvePath(target))
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// hiddenHomeSubtrees mirrors agentbox's HOST_SECRET_HOME_SUBPATHS: the
// credential directories agentbox hides inside the sandbox even though the
// host root is otherwise readable. A writable profile path under one of
// them is refused outright below rather than honoured through either the
// sandbox-HOME mapping or an extra bind.
var hiddenHomeSubtrees = []string{".ssh", ".aws", ".gnupg", filepath.Join(".config", "gh")}

// hiddenHomePath reports whether path resolves inside one of the host
// home's hidden credential subtrees.
func hiddenHomePath(home, path string) bool {
	if home == "" {
		return false
	}
	for _, sub := range hiddenHomeSubtrees {
		if pathWithin(filepath.Join(home, sub), path) {
			return true
		}
	}
	return false
}

// extraWritablePaths returns the resolved writable profile paths that need
// an explicit --writable-path bind: neither inside the worktree (already
// writable through the project bind) nor under the host home (writable
// through the sandbox HOME). checkAgentboxProfile has already refused the
// ones the contract cannot honour, so every path returned here is passed
// through. Duplicates by resolved spelling collapse to the first.
func extraWritablePaths(profile agent.Profile, spec SandboxSpec) []string {
	var paths []string
	seen := map[string]bool{}
	for _, path := range profile.WritablePaths {
		if withinWorktree(spec.Worktree, path) {
			continue
		}
		if _, ok := homeRelative(spec.Home, path); ok {
			continue
		}
		resolved := resolvedPath(path)
		if seen[resolved] {
			continue
		}
		seen[resolved] = true
		paths = append(paths, resolved)
	}
	return paths
}

// checkPersistentHome refuses target homes the contract cannot honour: a
// directory inside the worktree would be task output, not agent state, and
// the host home itself must stay outside the sandbox. An empty
// PersistentHome is always fine (the ephemeral sandbox HOME).
func checkPersistentHome(spec SandboxSpec) error {
	if spec.PersistentHome == "" {
		return nil
	}
	if withinWorktree(spec.Worktree, spec.PersistentHome) {
		return fmt.Errorf("runner: agentbox: persistent home %q is inside the worktree %q; it must live outside the project", spec.PersistentHome, spec.Worktree)
	}
	if spec.Home != "" && resolvedPath(spec.PersistentHome) == resolvedPath(spec.Home) {
		return fmt.Errorf("runner: agentbox: persistent home %q is the host home; the sandbox HOME must be its own directory", spec.PersistentHome)
	}
	return nil
}

// checkAgentboxMounts refuses paths agentbox hides in its sandbox and reports
// whether --allow-mnt is needed. On WSL, agentbox mounts a tmpfs over /mnt
// (every Windows drive) unless AllowMnt is set, before it changes into the
// project directory, so a worktree, home or git directory under /mnt would
// fail to start. With AllowMnt the mask is skipped: /mnt is exposed read-only,
// while the project, home and writable-path binds under it stay writable.
// Non-WSL hosts hide nothing, so they never get the flag.
func checkAgentboxMounts(profile agent.Profile, spec SandboxSpec) (bool, error) {
	paths := []string{spec.Worktree, spec.PersistentHome, spec.CommonGitDir, spec.MainTree}
	paths = append(paths, extraWritablePaths(profile, spec)...)
	allow := false
	for _, path := range paths {
		if path == "" || !agentboxHidesPath(path) {
			continue
		}
		if !spec.AllowMnt {
			return false, fmt.Errorf(
				"runner: agentbox: %q is under /mnt, which agentbox hides in a WSL sandbox; use a worktree root, repository and home on the Linux filesystem, or set ANTAKARSA_AGENTBOX_ALLOW_MNT=1 to expose /mnt read-only",
				path,
			)
		}
		allow = true
	}
	return allow, nil
}

// resolvedPath absolutizes path and resolves symlinks in the part that
// exists, so two spellings of one directory compare equal.
func resolvedPath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		return resolvePath(abs)
	}
	return resolvePath(path)
}

// resolvePath resolves symlinks in every prefix that exists and keeps the
// remainder as given, so a path that is about to be created still compares
// against a resolved root. macOS reports /var as /private/var, and the caller
// never sees the difference.
func resolvePath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	parent := filepath.Dir(path)
	if parent == path {
		return path
	}
	return filepath.Join(resolvePath(parent), filepath.Base(path))
}

// writeProxyConfig writes a private agentbox config that allows exactly hosts
// in proxy mode. The directory is outside the worktree so the agent cannot
// edit its own egress policy. The caller removes dir when the Run ends.
func writeProxyConfig(hosts []string) (file, dir string, err error) {
	dir, err = os.MkdirTemp("", "antakarsa-agentbox-")
	if err != nil {
		return "", "", fmt.Errorf("runner: agentbox: create proxy config directory: %w", err)
	}
	var text strings.Builder
	text.WriteString("[proxy]\nallow = [")
	for i, host := range hosts {
		if !validHost(host) {
			os.RemoveAll(dir)
			return "", "", fmt.Errorf("runner: agentbox: invalid network host %q", host)
		}
		if i > 0 {
			text.WriteString(", ")
		}
		text.WriteString(strconv.Quote(host))
	}
	text.WriteString("]\n")

	file = filepath.Join(dir, "agentbox.toml")
	if err := os.WriteFile(file, []byte(text.String()), 0o600); err != nil {
		os.RemoveAll(dir)
		return "", "", fmt.Errorf("runner: agentbox: write proxy config: %w", err)
	}
	return file, dir, nil
}

// validHost keeps the host list to plain hostnames: agentbox matches exact
// hostnames, and quoting must not be breakable from a host value.
func validHost(host string) bool {
	if host == "" || len(host) > 253 {
		return false
	}
	for _, r := range host {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '-':
		default:
			return false
		}
	}
	return true
}

// agentboxEvent is one line of agentbox's --json stream (schema version 1).
type agentboxEvent struct {
	Version      int    `json:"version"`
	Type         string `json:"type"`
	Text         string `json:"text"`
	Kind         string `json:"kind"`
	Path         string `json:"path"`
	PolicyChange string `json:"policy_change"`
}

// FilterLine implements LineFilter. It unwraps agentbox's JSON envelope so the
// runner forwards the child's own lines, and turns a denied event into the
// violation shape ParseViolation accepts. A line that is not a version 1
// envelope passes through unchanged: agentbox's own messages are plain stderr,
// and a truncated final event must not disappear.
func (s agentboxCLI) FilterLine(stream Stream, line []byte) (Stream, []byte, bool) {
	var event agentboxEvent
	if err := json.Unmarshal(line, &event); err != nil || event.Version != 1 {
		return stream, line, true
	}
	switch event.Type {
	case "stdout":
		return StreamStdout, []byte(strings.TrimSuffix(event.Text, "\n")), event.Text != ""
	case "stderr":
		return StreamStderr, []byte(strings.TrimSuffix(event.Text, "\n")), event.Text != ""
	case "denied":
		reason := strings.TrimSpace(event.Kind + " " + event.PolicyChange)
		data, err := json.Marshal(Violation{Operation: "denied", Path: event.Path, Reason: reason})
		if err != nil {
			return stream, line, true
		}
		return StreamStdout, data, true
	case "limit_hit":
		return StreamStderr, []byte("agentbox: limit hit: " + event.Kind), true
	default:
		// started and exited carry no child output; the exit code comes from
		// the process status.
		return stream, nil, false
	}
}

// AgentboxContractVersion is the version of the interface in
// docs/agentbox-contract.md: the argv layout, the event translation and the
// violation shape. It is not the Antakarsa tool contract; `doctor` reports
// it as agentbox.contract_version. Bump it here and in that document
// together.
const AgentboxContractVersion = 8

// requiredFlags are the agentbox flags the argv layout depends on. The list is
// deliberately small: these are the flags a launch cannot work without, and
// doctor checks them against the installed binary's help text so an upstream
// rename is visible before a task runs.
var requiredFlags = []string{
	"--project", "--json", "--net", "--timeout", "--cpu-limit", "--memory-limit", "--home-dir", "--writable-path", "--allow-mnt",
}

// MissingFlags reports which required flags do not appear in a `run --help`
// text. An empty result means the text advertises all of them. The check is a
// substring test on purpose: help formatting is the external tool's to change,
// and only the flag names are ours.
func MissingFlags(help string) []string {
	var missing []string
	for _, flag := range requiredFlags {
		if !strings.Contains(help, flag) {
			missing = append(missing, flag)
		}
	}
	return missing
}

// ProbeFlags asks the binary what its run command accepts and reports the
// required flags its help text omits. A binary that cannot answer the probe
// fails the check rather than passing it.
func ProbeFlags(ctx context.Context, binary string) ([]string, error) {
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, binary, "run", "--help")
	procutil.HideWindow(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("runner: agentbox run --help: %w", err)
	}
	return MissingFlags(string(out)), nil
}

// IsViolation is a convenience alias for ParseViolation so callers can
// import runner and use the shorter name.
func IsViolation(line []byte) (Violation, bool) { return ParseViolation(line) }
