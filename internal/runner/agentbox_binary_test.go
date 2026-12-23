package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/hamzahraihan/antakarsa/internal/agent"
)

// writeFakeAgentbox creates a tiny stand-in shell script that emits one denied
// event in agentbox's version 1 JSON stream and then exec's the agent. It
// returns the path to the fake. On Windows the stand-in cannot be built with
// /bin/sh, so it returns "".
func writeFakeAgentbox(t *testing.T, dir string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		return ""
	}
	script := `#!/bin/sh
# fake agentbox: emit one denied event, then run the agent
while [ "$1" != "--" ]; do
  shift
done
shift
echo '{"version":1,"type":"denied","path":"/outside","kind":"write","policy_change":"allow_write"}'
exec "$@"
`
	bin := filepath.Join(dir, "fake-agentbox")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake agentbox: %v", err)
	}
	return bin
}

// TestAgentboxRunnerSurfacesViolations runs the full Agentbox runner with a
// POSIX stand-in sandbox that reports one blocked write, and asserts the
// denied event is translated into a collected violation. Skipped on Windows.
func TestAgentboxRunnerSurfacesViolations(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake-agentbox stand-in requires POSIX sh")
	}
	dir := t.TempDir()
	bin := writeFakeAgentbox(t, dir)
	sbx, err := NewAgentboxCLI(bin)
	if err != nil {
		t.Fatalf("NewAgentboxCLI: %v", err)
	}
	profile := agent.Profile{Env: []string{"PATH"}}
	spec := SandboxSpec{
		Worktree:     dir,
		CommonGitDir: "/repo/.git",
		MainTree:     "/repo",
		Home:         "/home/u",
	}
	runner := Agentbox{Sandbox: sbx, Profile: profile, Spec: spec}

	cmd := agent.Command{Path: "true", Dir: dir, Env: []string{"PATH=/usr/bin"}}
	var mu sync.Mutex
	var forwarded int
	hooks := Hooks{
		OnStart: func(int) {},
		OnLine:  func(Stream, []byte) { mu.Lock(); forwarded++; mu.Unlock() },
	}
	result, err := runner.Run(context.Background(), cmd, hooks)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.ExitCode != 0 {
		t.Fatalf("exit = %d, want 0", result.ExitCode)
	}
	if len(result.Violations) != 1 {
		t.Fatalf("violations = %+v, want one", result.Violations)
	}
	if v := result.Violations[0]; v.Operation != "denied" || v.Path != "/outside" {
		t.Fatalf("violation = %+v, want the stand-in's denied event", v)
	}
	mu.Lock()
	defer mu.Unlock()
	if forwarded < 1 {
		t.Errorf("forwarded %d lines, want at least one (the violation)", forwarded)
	}
}

func TestNewAgentboxCLIRefusesAMissingBinary(t *testing.T) {
	_, err := NewAgentboxCLI("definitely-not-a-binary-antakarsa-test")
	if err == nil {
		t.Fatal("expected an error for a missing binary")
	}
}

// TestAgentboxCLIBuildsTheStableFlagLayout pins the real agentbox argv: the
// worktree is the project, the network mode is always explicit, and each
// non-zero limit becomes its flag before the `--` separator.
func TestAgentboxCLIBuildsTheStableFlagLayout(t *testing.T) {
	dir := t.TempDir()
	sbx := agentboxCLI{binary: "agentbox"}
	profile := agent.Profile{
		Env:           []string{"PATH", "HOME"},
		WritablePaths: []string{filepath.Join(dir, "state")},
	}
	spec := SandboxSpec{
		Worktree: dir,
		Limits:   Limits{CPUSeconds: 2, MemoryBytes: 256 << 20, WallClockSeconds: 90},
	}
	cmd := agent.Command{
		Path: "true",
		Args: []string{"--flag"},
		Dir:  dir,
		Env:  []string{"PATH=/usr/bin", "ANTHROPIC_API_KEY=sk-secret"},
	}

	wrapped, err := sbx.Build(cmd, profile, spec)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []string{
		"run", "--project", dir, "--json", "--net", "off",
		"--cpu-limit", "2", "--memory-limit", "268435456", "--timeout", "90",
		"--", "true", "--flag",
	}
	if !slicesEqual(wrapped.Args, want) {
		t.Errorf("args = %v, want %v", wrapped.Args, want)
	}
	if wrapped.Path != "agentbox" {
		t.Errorf("Path = %q, want agentbox", wrapped.Path)
	}
	// The adapter does not filter the environment itself: agentbox does.
	if strings.Join(wrapped.Env, "\n") != strings.Join(cmd.Env, "\n") {
		t.Errorf("env = %v, want it passed through unchanged", wrapped.Env)
	}
	if wrapped.Cleanup != nil {
		t.Error("Cleanup must be nil when no proxy config was written")
	}
}

// TestAgentboxCLIPersistentHome pins the contract v6 home knob: --home-dir is
// created (0700) and passed before `--` when Spec.PersistentHome is set, it is
// absent when empty, Cleanup never removes it, and a persistent home inside
// the worktree or equal to the host home refuses.
func TestAgentboxCLIPersistentHome(t *testing.T) {
	dir := t.TempDir()
	wt := filepath.Join(dir, "wt")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	hostHome := filepath.Join(dir, "host-home")
	sbx := agentboxCLI{binary: "agentbox"}
	profile := agent.Profile{}
	cmd := agent.Command{Path: "true", Args: []string{"--flag"}, Dir: wt}

	// Empty persistent home: no flag.
	wrapped, err := sbx.Build(cmd, profile, SandboxSpec{Worktree: wt, Home: hostHome})
	if err != nil {
		t.Fatalf("Build without persistent home: %v", err)
	}
	if indexOf(wrapped.Args, "--home-dir") >= 0 {
		t.Errorf("args = %v, want no --home-dir", wrapped.Args)
	}
	if wrapped.Cleanup != nil {
		_ = wrapped.Cleanup()
	}

	ph := filepath.Join(dir, "persistent-home")
	wrapped, err = sbx.Build(cmd, profile, SandboxSpec{Worktree: wt, Home: hostHome, PersistentHome: ph})
	if err != nil {
		t.Fatalf("Build with persistent home: %v", err)
	}
	at := indexOf(wrapped.Args, "--home-dir")
	if at < 0 || at+1 >= len(wrapped.Args) || wrapped.Args[at+1] != ph {
		t.Fatalf("args = %v, want --home-dir %s", wrapped.Args, ph)
	}
	if sep := indexOf(wrapped.Args, "--"); sep != at+2 {
		t.Errorf("args = %v, want --home-dir immediately before --", wrapped.Args)
	}
	info, err := os.Stat(ph)
	if err != nil || !info.IsDir() {
		t.Fatalf("persistent home not created: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Errorf("persistent home mode = %o, want 0700", info.Mode().Perm())
	}
	if wrapped.Cleanup != nil {
		if err := wrapped.Cleanup(); err != nil {
			t.Errorf("Cleanup: %v", err)
		}
	}
	if _, err := os.Stat(ph); err != nil {
		t.Errorf("Cleanup removed the persistent home: %v", err)
	}

	for name, bad := range map[string]string{
		"inside worktree": filepath.Join(wt, "home"),
		"is host home":    hostHome,
	} {
		_, err := sbx.Build(cmd, profile, SandboxSpec{Worktree: wt, Home: hostHome, PersistentHome: bad})
		if err == nil || !strings.Contains(err.Error(), "persistent home") {
			t.Errorf("%s: Build error = %v, want a persistent home refusal", name, err)
		}
	}
}

// TestAgentboxCLIWritablePaths pins the contract v7 extra writable binds:
// a profile writable path outside the worktree and the host home is created
// (0700) and passed as --writable-path before `--`, Cleanup never removes it,
// and the filesystem root, the host home itself, a hidden credential subtree
// of the host home, the main tree and the common git directory refuse.
func TestAgentboxCLIWritablePaths(t *testing.T) {
	base := t.TempDir()
	home := filepath.Join(base, "home")
	repo := filepath.Join(base, "repo")
	wt := filepath.Join(repo, ".ak", "worktree")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	spec := SandboxSpec{
		Worktree:     wt,
		MainTree:     repo,
		Home:         home,
		CommonGitDir: filepath.Join(repo, ".git"),
	}
	sbx := agentboxCLI{binary: "agentbox"}
	cmd := agent.Command{Path: "true", Args: []string{"--flag"}, Dir: wt}

	// No extra path: no flag.
	wrapped, err := sbx.Build(cmd, agent.Profile{}, spec)
	if err != nil {
		t.Fatalf("Build without extra writable paths: %v", err)
	}
	if indexOf(wrapped.Args, "--writable-path") >= 0 {
		t.Errorf("args = %v, want no --writable-path", wrapped.Args)
	}
	if wrapped.Cleanup != nil {
		_ = wrapped.Cleanup()
	}

	// Extra path outside worktree, home and main tree: bound writable.
	extra := filepath.Join(t.TempDir(), "state")
	profile := agent.Profile{WritablePaths: []string{extra}}
	wrapped, err = sbx.Build(cmd, profile, spec)
	if err != nil {
		t.Fatalf("Build with extra writable path: %v", err)
	}
	at := indexOf(wrapped.Args, "--writable-path")
	if at < 0 || at+1 >= len(wrapped.Args) || wrapped.Args[at+1] != resolvedPath(extra) {
		t.Fatalf("args = %v, want --writable-path %s", wrapped.Args, resolvedPath(extra))
	}
	if sep := indexOf(wrapped.Args, "--"); sep != at+2 {
		t.Errorf("args = %v, want --writable-path immediately before --", wrapped.Args)
	}
	info, err := os.Stat(extra)
	if err != nil || !info.IsDir() {
		t.Fatalf("extra writable path not created: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Errorf("extra writable path mode = %o, want 0700", info.Mode().Perm())
	}
	if wrapped.Cleanup != nil {
		if err := wrapped.Cleanup(); err != nil {
			t.Errorf("Cleanup: %v", err)
		}
	}
	if _, err := os.Stat(extra); err != nil {
		t.Errorf("Cleanup removed the extra writable path: %v", err)
	}

	root := filepath.VolumeName(extra) + string(filepath.Separator)
	for name, tc := range map[string]struct {
		path string
		want string
	}{
		"filesystem root":       {root, "filesystem root"},
		"host home itself":      {home, "host home"},
		"hidden credential dir": {filepath.Join(home, ".ssh", "state"), "hidden credential"},
		"main tree":             {filepath.Join(repo, "state"), "main working tree"},
		"common git directory":  {filepath.Join(repo, ".git", "state"), "common git directory"},
	} {
		_, err := sbx.Build(cmd, agent.Profile{WritablePaths: []string{tc.path}}, spec)
		if err == nil || !strings.Contains(err.Error(), "writable") || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Build error = %v, want a writable-path refusal mentioning %q", name, err, tc.want)
		}
	}
}

// TestAgentboxCLIMntVisibility pins the WSL /mnt rule: every path agentbox
// would mask (worktree, persistent home, common git dir, main tree, extra
// writable path) refuses the launch unless AllowMnt is set, and then
// --allow-mnt appears exactly once, just before the `--` separator. The
// platform decision is stubbed: this test pins Build's use of it, not WSL
// detection itself.
func TestAgentboxCLIMntVisibility(t *testing.T) {
	original := agentboxHidesPath
	t.Cleanup(func() { agentboxHidesPath = original })
	// Match /mnt at any depth: a Windows test host resolves a Unix-style
	// path under its current drive, so the stub must still recognise it.
	agentboxHidesPath = func(path string) bool {
		return strings.Contains(filepath.ToSlash(path), "/mnt/")
	}

	sbx := agentboxCLI{binary: "agentbox"}
	cmd := agent.Command{Path: "true", Dir: t.TempDir()}
	wt := t.TempDir()

	refusals := map[string]SandboxSpec{
		"worktree":        {Worktree: "/mnt/repo/wt"},
		"persistent home": {Worktree: wt, PersistentHome: "/mnt/home/agent"},
		"common git dir":  {Worktree: wt, CommonGitDir: "/mnt/repo/.git"},
		"main tree":       {Worktree: wt, MainTree: "/mnt/repo"},
	}
	for name, spec := range refusals {
		t.Run(name+" refused", func(t *testing.T) {
			_, err := sbx.Build(cmd, agent.Profile{}, spec)
			if err == nil || !strings.Contains(err.Error(), "under /mnt") || !strings.Contains(err.Error(), "ANTAKARSA_AGENTBOX_ALLOW_MNT") {
				t.Fatalf("Build error = %v, want a /mnt refusal naming ANTAKARSA_AGENTBOX_ALLOW_MNT", err)
			}
		})
	}

	t.Run("extra writable path refused", func(t *testing.T) {
		extra := filepath.Join(t.TempDir(), "mnt", "state")
		_, err := sbx.Build(cmd, agent.Profile{WritablePaths: []string{extra}}, SandboxSpec{Worktree: wt, Home: t.TempDir()})
		if err == nil || !strings.Contains(err.Error(), "under /mnt") || !strings.Contains(err.Error(), "ANTAKARSA_AGENTBOX_ALLOW_MNT") {
			t.Fatalf("Build error = %v, want a /mnt refusal naming ANTAKARSA_AGENTBOX_ALLOW_MNT", err)
		}
	})

	t.Run("allow-mnt once when a path is hidden", func(t *testing.T) {
		wrapped, err := sbx.Build(cmd, agent.Profile{}, SandboxSpec{Worktree: "/mnt/repo/wt", AllowMnt: true})
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		if count := countArg(wrapped.Args, "--allow-mnt"); count != 1 {
			t.Fatalf("args = %v, want --allow-mnt exactly once", wrapped.Args)
		}
		if at, sep := indexOf(wrapped.Args, "--allow-mnt"), indexOf(wrapped.Args, "--"); at != sep-1 {
			t.Errorf("args = %v, want --allow-mnt immediately before --", wrapped.Args)
		}
	})

	t.Run("no allow-mnt when nothing is hidden", func(t *testing.T) {
		wrapped, err := sbx.Build(cmd, agent.Profile{}, SandboxSpec{Worktree: t.TempDir(), AllowMnt: true})
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		if indexOf(wrapped.Args, "--allow-mnt") >= 0 {
			t.Errorf("args = %v, want no --allow-mnt without a hidden path", wrapped.Args)
		}
	})

	t.Run("ordinary spec unchanged", func(t *testing.T) {
		dir := t.TempDir()
		wrapped, err := sbx.Build(cmd, agent.Profile{}, SandboxSpec{Worktree: dir})
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		want := []string{"run", "--project", dir, "--json", "--net", "off", "--", "true"}
		if !slicesEqual(wrapped.Args, want) {
			t.Errorf("args = %v, want %v", wrapped.Args, want)
		}
	})
}

// countArg counts exact occurrences of flag in args.
func countArg(args []string, flag string) int {
	count := 0
	for _, arg := range args {
		if arg == flag {
			count++
		}
	}
	return count
}

// TestAgentboxCLIWritesAProxyConfigForNetworkHosts pins that hosts become an
// exact proxy allowlist in a private file outside the worktree, removed by
// Cleanup.
func TestAgentboxCLIWritesAProxyConfigForNetworkHosts(t *testing.T) {
	dir := t.TempDir()
	sbx := agentboxCLI{binary: "agentbox"}
	profile := agent.Profile{NetworkHosts: []string{"api.example.com", "example.org"}}

	wrapped, err := sbx.Build(agent.Command{Path: "true"}, profile, SandboxSpec{Worktree: dir})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	netAt := indexOf(wrapped.Args, "--net")
	if netAt < 0 || wrapped.Args[netAt+1] != "proxy" {
		t.Fatalf("args = %v, want --net proxy", wrapped.Args)
	}
	configAt := indexOf(wrapped.Args, "--config")
	if configAt < 0 || configAt+1 >= len(wrapped.Args) {
		t.Fatalf("args = %v, want --config <file>", wrapped.Args)
	}
	config := wrapped.Args[configAt+1]
	data, err := os.ReadFile(config)
	if err != nil {
		t.Fatalf("read proxy config: %v", err)
	}
	want := "[proxy]\nallow = [\"api.example.com\", \"example.org\"]\n"
	if string(data) != want {
		t.Errorf("proxy config = %q, want %q", data, want)
	}
	if wrapped.Cleanup == nil {
		t.Fatal("Cleanup is nil with a proxy config")
	}
	if err := wrapped.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(config)); !os.IsNotExist(err) {
		t.Errorf("proxy config directory still present: %v", err)
	}
}

// TestAgentboxRefusesUnsupportedProfileFields pins the fail-closed rule: a
// profile field agentbox cannot enforce is an error, never a silent drop.
func TestAgentboxRefusesUnsupportedProfileFields(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name    string
		profile agent.Profile
		spec    SandboxSpec
		want    string
	}{
		{
			name:    "env name starting with a digit",
			profile: agent.Profile{Env: []string{"1TOKEN"}},
			spec:    SandboxSpec{Worktree: dir},
			want:    "not a variable name",
		},
		{
			name:    "env name with a dash",
			profile: agent.Profile{Env: []string{"MY-TOKEN"}},
			spec:    SandboxSpec{Worktree: dir},
			want:    "not a variable name",
		},
		{
			name:    "env assignment",
			profile: agent.Profile{Env: []string{"ANTHROPIC_API_KEY=sk-x"}},
			spec:    SandboxSpec{Worktree: dir},
			want:    "not a variable name",
		},
		{
			name:    "read-only path inside the worktree",
			profile: agent.Profile{ReadOnlyPaths: []string{filepath.Join(dir, "protected")}},
			spec:    SandboxSpec{Worktree: dir},
			want:    "read-only inside the writable worktree",
		},
		{
			name: "common git dir inside the worktree",
			spec: SandboxSpec{Worktree: dir, CommonGitDir: filepath.Join(dir, ".git")},
			want: "read-only inside the writable worktree",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sbx := agentboxCLI{binary: "agentbox"}
			wrapped, err := sbx.Build(agent.Command{Path: "true"}, tc.profile, tc.spec)
			if err == nil {
				t.Fatalf("Build accepted the profile: %v", wrapped.Args)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to mention %q", err, tc.want)
			}
		})
	}
}

// TestCheckAgentboxProfileRefusesWritableReadOnlyOverlap pins row16: a
// writable path and a read-only path in one profile must not overlap in
// either direction (ancestor, descendant or equal), while sibling and
// disjoint paths stay allowed — built-in profiles name sibling dirs.
func TestCheckAgentboxProfileRefusesWritableReadOnlyOverlap(t *testing.T) {
	base := t.TempDir()
	spec := SandboxSpec{
		Worktree: filepath.Join(base, "worktree"),
		Home:     filepath.Join(base, "home"),
	}
	cases := []struct {
		name       string
		writable   string
		readOnly   string
		wantRefuse bool
	}{
		{
			name:       "writable ancestor of read-only refused",
			writable:   filepath.Join(base, "shared"),
			readOnly:   filepath.Join(base, "shared", "protected"),
			wantRefuse: true,
		},
		{
			name:       "read-only ancestor of writable refused",
			writable:   filepath.Join(base, "shared", "state"),
			readOnly:   filepath.Join(base, "shared"),
			wantRefuse: true,
		},
		{
			name:       "equal paths refused",
			writable:   filepath.Join(base, "same"),
			readOnly:   filepath.Join(base, "same"),
			wantRefuse: true,
		},
		{
			name:     "siblings under a common parent allowed",
			writable: filepath.Join(base, "shared", "state"),
			readOnly: filepath.Join(base, "shared", "config"),
		},
		{
			name:     "disjoint paths allowed",
			writable: filepath.Join(base, "state"),
			readOnly: filepath.Join(base, "config"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			profile := agent.Profile{
				WritablePaths: []string{tc.writable},
				ReadOnlyPaths: []string{tc.readOnly},
			}
			err := checkAgentboxProfile(profile, spec)
			if tc.wantRefuse {
				if err == nil {
					t.Fatalf("checkAgentboxProfile accepted overlapping writable %q and read-only %q", tc.writable, tc.readOnly)
				}
				if !strings.Contains(err.Error(), "overlaps") {
					t.Errorf("error = %q, want it to mention the overlap", err)
				}
				return
			}
			if err != nil {
				t.Errorf("checkAgentboxProfile refused non-overlapping writable %q and read-only %q: %v", tc.writable, tc.readOnly, err)
			}
		})
	}
}

// seedDirOf extracts the staging directory Build passed to the bootstrap
// wrapper: argv is [..., "--", "/bin/sh", "-c", script, "sh", seedDir, ...].
func seedDirOf(t *testing.T, args []string) string {
	t.Helper()
	for i, arg := range args {
		if arg == "-c" && i+3 < len(args) {
			return args[i+3]
		}
	}
	t.Fatalf("args %v carry no bootstrap -c wrapper", args)
	return ""
}

// TestAgentboxStagesHomeReadOnlyFiles pins home file seeding: a read-only
// profile file under the host home is copied into a private staging
// directory (0600) and the agent is wrapped in a bootstrap shell that copies
// it into the sandbox HOME before exec'ing the agent argv unchanged. Cleanup
// removes both the staging directory and any proxy config directory.
func TestAgentboxStagesHomeReadOnlyFiles(t *testing.T) {
	home := t.TempDir()
	worktree := t.TempDir()
	cfg := filepath.Join(home, ".config", "opencode", "opencode.json")
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatal(err)
	}
	content := []byte(`{"model":"from-host"}`)
	if err := os.WriteFile(cfg, content, 0o644); err != nil {
		t.Fatal(err)
	}
	profile := agent.Profile{
		ReadOnlyPaths: []string{cfg},
		WritablePaths: []string{
			filepath.Join(home, ".local", "share", "opencode"),
			filepath.Join(worktree, "state"),
		},
		NetworkHosts: []string{"api.example.com"},
	}
	spec := SandboxSpec{Worktree: worktree, Home: home}
	sbx := agentboxCLI{binary: "agentbox"}
	wrapped, err := sbx.Build(agent.Command{Path: "true", Args: []string{"--flag"}}, profile, spec)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	seedDir := seedDirOf(t, wrapped.Args)
	// The wrapper sits exactly where the agent argv was; the agent and its
	// own arguments follow it unchanged.
	at := indexOf(wrapped.Args, "/bin/sh")
	if at < 0 || at+4 >= len(wrapped.Args) {
		t.Fatalf("args = %v, want a /bin/sh bootstrap wrapper", wrapped.Args)
	}
	wantScript := `set -eu; mkdir -p "$HOME/.config/opencode"; cp "$1/.config/opencode/opencode.json" "$HOME/.config/opencode/opencode.json"; shift; exec "$@"`
	if got := wrapped.Args[at+2]; got != wantScript {
		t.Errorf("bootstrap script = %q, want %q", got, wantScript)
	}
	if wrapped.Args[at+3] != "sh" || wrapped.Args[at+4] != seedDir ||
		wrapped.Args[at+5] != "true" || wrapped.Args[at+6] != "--flag" {
		t.Errorf("wrapper argv = %v, want sh <seedDir> true --flag after the script", wrapped.Args[at:])
	}
	staged := filepath.Join(seedDir, ".config", "opencode", "opencode.json")
	data, err := os.ReadFile(staged)
	if err != nil {
		t.Fatalf("read staged file: %v", err)
	}
	if string(data) != string(content) {
		t.Errorf("staged content = %q, want the host file %q", data, content)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(staged)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("staged file mode = %o, want 0600", perm)
		}
	}
	// On Unix the staging directory must not sit under the host /tmp: the
	// sandbox child's private /tmp would hide it (see seedStagingParent).
	if runtime.GOOS != "windows" {
		if info, err := os.Stat("/var/tmp"); err == nil && info.IsDir() {
			if !strings.HasPrefix(seedDir, "/var/tmp/") {
				t.Errorf("seed directory = %q, want it under /var/tmp", seedDir)
			}
		}
	}
	configAt := indexOf(wrapped.Args, "--config")
	if configAt < 0 || configAt+1 >= len(wrapped.Args) {
		t.Fatalf("args = %v, want a proxy --config", wrapped.Args)
	}
	proxyConfig := wrapped.Args[configAt+1]

	if wrapped.Cleanup == nil {
		t.Fatal("Cleanup is nil when staging and proxy files were written")
	}
	if err := wrapped.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(seedDir); !os.IsNotExist(err) {
		t.Errorf("seed directory still present after Cleanup")
	}
	if _, err := os.Stat(filepath.Dir(proxyConfig)); !os.IsNotExist(err) {
		t.Errorf("proxy config directory still present after Cleanup")
	}
}

// TestSeedScriptExecutesAgentArgv runs the bootstrap wrapper for real: it
// must copy the staged file into the sandbox HOME and then exec exactly the
// agent argv (binary first, then its arguments), propagating the exit code.
// Regression test: `shift 2` once also dropped the agent binary, so the
// wrapper tried to exec the agent's first argument ("run: not found") —
// caught by the real sandboxed opencode demo, not by the argv-shape test.
func TestSeedScriptExecutesAgentArgv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("bootstrap wrapper is a POSIX sh script")
	}
	seedDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(seedDir, ".config", "opencode"), 0o755); err != nil {
		t.Fatal(err)
	}
	staged := []byte(`{"model":"seeded"}`)
	if err := os.WriteFile(filepath.Join(seedDir, ".config", "opencode", "opencode.json"), staged, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(seedDir, ".cache", "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seedDir, ".cache", "pkg", "code.js"), []byte("tree-code"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The staged env file the wrapper sources (contract v5) before exec.
	if err := os.WriteFile(filepath.Join(seedDir, seedEnvFileName), []byte("export DEMO_TOKEN='s3cr3t'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fakeAgent := filepath.Join(t.TempDir(), "fake-agent")
	script := "#!/bin/sh\n" +
		"printf 'args:'; for a in \"$@\"; do printf ' <%s>' \"$a\"; done; echo\n" +
		"cat \"$HOME/.config/opencode/opencode.json\"; echo\n" +
		"cat \"$HOME/.cache/pkg/code.js\"; echo\n" +
		"printf 'token=<%s>\\n' \"$DEMO_TOKEN\"\n" +
		"exit 7\n"
	if err := os.WriteFile(fakeAgent, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	sandboxHome := t.TempDir()
	cmd := exec.Command("/bin/sh", "-c",
		seedScript([]string{".config/opencode/opencode.json"}, []string{".cache/pkg"}, true),
		"sh", seedDir, fakeAgent, "run", "--flag", "prompt text")
	cmd.Env = []string{"HOME=" + sandboxHome, "PATH=" + os.Getenv("PATH")}
	out, err := cmd.Output()
	if err == nil {
		t.Fatal("fake agent exit 7 was not propagated through exec")
	}
	if exitErr, ok := err.(*exec.ExitError); !ok || exitErr.ExitCode() != 7 {
		t.Fatalf("run wrapper: err = %v, want exit code 7", err)
	}
	got := string(out)
	if !strings.Contains(got, "args: <run> <--flag> <prompt text>") {
		t.Errorf("wrapper output = %q, want the agent argv unchanged after the binary", got)
	}
	if !strings.Contains(got, string(staged)) {
		t.Errorf("wrapper output = %q, want the seeded file visible under the sandbox HOME", got)
	}
	if _, err := os.Stat(filepath.Join(sandboxHome, ".config", "opencode", "opencode.json")); err != nil {
		t.Errorf("seeded file not copied into sandbox HOME: %v", err)
	}
	if !strings.Contains(got, "tree-code") {
		t.Errorf("wrapper output = %q, want the seeded tree file visible under the sandbox HOME", got)
	}
	if _, err := os.Stat(filepath.Join(sandboxHome, ".cache", "pkg", "code.js")); err != nil {
		t.Errorf("seeded tree file not copied into sandbox HOME: %v", err)
	}
	// DEMO_TOKEN is not in the wrapper process's own environment, so it can
	// only appear if the wrapper sourced the staged env file before exec.
	if !strings.Contains(got, "token=<s3cr3t>") {
		t.Errorf("wrapper output = %q, want the staged env var exported for the agent", got)
	}
}

// TestAgentboxInjectsProfileEnv pins contract v5 env mapping: a profile
// env name set in the host environment is staged as a 0600 env file the
// bootstrap wrapper sources — single-quote-escaped, so quotes and newlines
// in a value survive byte for byte — while a name agentbox supplies itself
// and a name that is unset on the host are both skipped. With nothing set
// and nothing staged there is no wrapper at all.
func TestAgentboxInjectsProfileEnv(t *testing.T) {
	home := t.TempDir()
	worktree := t.TempDir()
	sbx := agentboxCLI{binary: "agentbox"}
	profile := agent.Profile{
		Env: []string{"DEMO_TOKEN", "OPTIONAL_MISSING", "PATH"},
	}
	spec := SandboxSpec{Worktree: worktree, Home: home}
	cmd := agent.Command{
		Path: "true",
		Env:  []string{"DEMO_TOKEN=va'lue\nsecond line", "PATH=/usr/bin"},
	}
	wrapped, err := sbx.Build(cmd, profile, spec)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	seedDir := seedDirOf(t, wrapped.Args)
	data, err := os.ReadFile(filepath.Join(seedDir, seedEnvFileName))
	if err != nil {
		t.Fatalf("read staged env file: %v", err)
	}
	want := "export DEMO_TOKEN='va'\\''lue\nsecond line'\n"
	if string(data) != want {
		t.Errorf("staged env = %q, want %q", data, want)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(seedDir, seedEnvFileName))
		if err != nil {
			t.Fatalf("stat staged env file: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("staged env mode = %o, want 0600", info.Mode().Perm())
		}
	}
	scriptAt := indexOf(wrapped.Args, "-c")
	if scriptAt < 0 || !strings.Contains(wrapped.Args[scriptAt+1], ". \"$1/"+seedEnvFileName+"\"; ") {
		t.Errorf("args = %v, want the wrapper to source the staged env file", wrapped.Args)
	}
	if wrapped.Cleanup == nil {
		t.Fatal("Cleanup is nil with a staged env file")
	}
	if err := wrapped.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(seedDir); !os.IsNotExist(err) {
		t.Errorf("seed directory still present after Cleanup: %v", err)
	}

	t.Run("nothing set means no wrapper", func(t *testing.T) {
		wrapped, err := sbx.Build(
			agent.Command{Path: "true", Env: []string{}},
			agent.Profile{Env: []string{"OPTIONAL_MISSING"}},
			spec,
		)
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		if indexOf(wrapped.Args, "/bin/sh") >= 0 {
			t.Errorf("args = %v, want no bootstrap wrapper when no env is staged", wrapped.Args)
		}
	})
}

// TestAgentboxStagesHomeReadOnlyDirectories pins contract v4 directory
// seeding: a read-only directory tree under the host home (a plugin cache)
// is walked and each regular file is staged for the bootstrap copy, while
// symlinks inside the tree are not reproduced and empty directories are
// dropped. The bootstrap copies each tree with one cp -R, so the script
// stays small however many files the tree holds.
func TestAgentboxStagesHomeReadOnlyDirectories(t *testing.T) {
	home := t.TempDir()
	worktree := t.TempDir()
	write := func(rel, content string) string {
		p := filepath.Join(home, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cfg := write(".config/opencode/opencode.json", `{"model":"from-host"}`)
	write(".cache/opencode/npm/pkg/data.txt", "seeded-data")
	index := write(".cache/opencode/npm/pkg/index.js", "plugin-code")
	if err := os.MkdirAll(filepath.Join(home, ".cache", "opencode", "npm", "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		link := filepath.Join(home, ".cache", "opencode", "npm", "link.js")
		if err := os.Symlink(filepath.Join("pkg", "index.js"), link); err != nil {
			t.Fatal(err)
		}
	}
	profile := agent.Profile{
		ReadOnlyPaths: []string{cfg, filepath.Join(home, ".cache", "opencode", "npm")},
		WritablePaths: []string{
			// A sibling of the read-only npm tree, not its ancestor:
			// overlapping writable/read-only pairs are refused (row16).
			filepath.Join(home, ".cache", "opencode", "state"),
			filepath.Join(worktree, "state"),
		},
		NetworkHosts: []string{"api.example.com"},
	}
	spec := SandboxSpec{Worktree: worktree, Home: home}
	sbx := agentboxCLI{binary: "agentbox"}
	wrapped, err := sbx.Build(agent.Command{Path: "true", Args: []string{"--flag"}}, profile, spec)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	seedDir := seedDirOf(t, wrapped.Args)
	at := indexOf(wrapped.Args, "/bin/sh")
	if at < 0 || at+2 >= len(wrapped.Args) {
		t.Fatalf("args = %v, want a /bin/sh bootstrap wrapper", wrapped.Args)
	}
	wantScript := `set -eu; mkdir -p "$HOME/.config/opencode"; cp "$1/.config/opencode/opencode.json" "$HOME/.config/opencode/opencode.json"; mkdir -p "$HOME/.cache/opencode"; cp -R "$1/.cache/opencode/npm" "$HOME/.cache/opencode/npm"; shift; exec "$@"`
	if got := wrapped.Args[at+2]; got != wantScript {
		t.Errorf("bootstrap script = %q, want %q", got, wantScript)
	}
	stagedIndex := filepath.Join(seedDir, ".cache", "opencode", "npm", "pkg", "index.js")
	data, err := os.ReadFile(stagedIndex)
	if err != nil {
		t.Fatalf("read staged tree file: %v", err)
	}
	if string(data) != "plugin-code" {
		t.Errorf("staged content = %q, want the host file %q", data, "plugin-code")
	}
	if _, err := os.Stat(index); err != nil {
		t.Fatal(err)
	}
	if wrapped.Cleanup == nil {
		t.Fatal("Cleanup is nil when staging and proxy files were written")
	}
	if err := wrapped.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(seedDir); !os.IsNotExist(err) {
		t.Errorf("seed directory still present after Cleanup")
	}
}

// TestAgentboxRefusesStagedTreeOverTotalCap pins the total staging bound:
// several tree files that each fit the per-file cap still refuse the
// launch once their sum passes the total cap, rather than staging an
// unbounded cache tree.
func TestAgentboxRefusesStagedTreeOverTotalCap(t *testing.T) {
	oldTotal := maxStagedTotalBytes
	maxStagedTotalBytes = 10
	defer func() { maxStagedTotalBytes = oldTotal }()

	home := t.TempDir()
	worktree := t.TempDir()
	tree := filepath.Join(home, "tree")
	if err := os.MkdirAll(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(tree, name), []byte("12345678"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	profile := agent.Profile{ReadOnlyPaths: []string{tree}}
	spec := SandboxSpec{Worktree: worktree, Home: home}
	sbx := agentboxCLI{binary: "agentbox"}
	if _, err := sbx.Build(agent.Command{Path: "true"}, profile, spec); err == nil {
		t.Fatal("Build accepted a staged tree over the total cap")
	} else if !strings.Contains(err.Error(), "total staging cap") {
		t.Errorf("error = %q, want it to mention the total staging cap", err.Error())
	}
}

// TestAgentboxRefusesUnstageableHomeFiles pins the fail-closed side of
// seeding: a home read-only path that cannot be staged (missing, over a
// size cap, quote-unsafe, or the home itself) refuses the launch naming
// the path.
func TestAgentboxRefusesUnstageableHomeFiles(t *testing.T) {
	home := t.TempDir()
	worktree := t.TempDir()
	spec := SandboxSpec{Worktree: worktree, Home: home}
	sbx := agentboxCLI{binary: "agentbox"}

	if err := os.MkdirAll(filepath.Join(home, ".config"), 0o755); err != nil {
		t.Fatal(err)
	}
	oversized := filepath.Join(home, "big.json")
	f, err := os.OpenFile(oversized, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxStagedFileBytes + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()

	bigTree := filepath.Join(home, "bigtree")
	if err := os.MkdirAll(bigTree, 0o755); err != nil {
		t.Fatal(err)
	}
	bigMember, err := os.OpenFile(filepath.Join(bigTree, "big.bin"), os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if err := bigMember.Truncate(maxStagedTreeFileBytes + 1); err != nil {
		t.Fatal(err)
	}
	bigMember.Close()

	badTree := filepath.Join(home, "badtree")
	if err := os.MkdirAll(badTree, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badTree, "bad$name.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name    string
		profile agent.Profile
		want    string
	}{
		{
			name:    "missing read-only file under home",
			profile: agent.Profile{ReadOnlyPaths: []string{filepath.Join(home, ".config", "nope.json")}},
			want:    "cannot stage",
		},
		{
			name:    "host home itself as read-only path",
			profile: agent.Profile{ReadOnlyPaths: []string{home}},
			want:    "cannot stage",
		},
		{
			name:    "oversized read-only file under home",
			profile: agent.Profile{ReadOnlyPaths: []string{oversized}},
			want:    "exceeds the",
		},
		{
			name:    "oversized file inside a read-only directory",
			profile: agent.Profile{ReadOnlyPaths: []string{bigTree}},
			want:    "exceeds the",
		},
		{
			name:    "quote-unsafe file inside a read-only directory",
			profile: agent.Profile{ReadOnlyPaths: []string{badTree}},
			want:    "cannot be quoted safely",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wrapped, err := sbx.Build(agent.Command{Path: "true"}, tc.profile, spec)
			if err == nil {
				t.Fatalf("Build accepted the profile: %v", wrapped.Args)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to mention %q", err.Error(), tc.want)
			}
		})
	}
}

// TestAgentboxBuiltInAgentProfileBoundary pins where contract v5 leaves the
// built-in adapters: claude's profile is accepted now that its API-key
// environment variables are staged into the sandbox by the bootstrap
// wrapper (contract v5), instead of being refused; gemini's profile is
// writable paths under the home only, which the sandbox HOME satisfies;
// opencode's shipped profile shape (config file plus npm plugin cache) is
// accepted against a fabricated home. The staging and injection behaviour
// itself is pinned by the fabricated-home tests above, which do not depend
// on the host.
func TestAgentboxBuiltInAgentProfileBoundary(t *testing.T) {
	dir := t.TempDir()
	// Keep the registry's config lookup off the real user directory.
	t.Setenv("ANTAKARSA_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	realHome, err := os.UserHomeDir()
	if err != nil || realHome == "" {
		t.Skip("no home directory to map profiles against")
	}
	registry, err := agent.LoadRegistry(dir)
	if err != nil {
		t.Fatalf("load registry: %v", err)
	}
	spec := SandboxSpec{Worktree: dir, Home: realHome}
	sbx := agentboxCLI{binary: "agentbox"}

	t.Run("claude accepted via env injection", func(t *testing.T) {
		a, ok := registry.Get("claude")
		if !ok {
			t.Skip("claude is not available on this host")
		}
		// Re-root onto a fabricated home so staging never touches the
		// host's real ~/.claude.json, and supply a dummy API key: the
		// profile's env names are accepted under contract v5 and staged
		// into the sandbox by the bootstrap wrapper.
		home := t.TempDir()
		if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
		profile := a.SandboxProfile()
		reroot := func(paths []string) []string {
			out := append([]string(nil), paths...)
			for i, p := range out {
				rel, err := filepath.Rel(realHome, p)
				if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
					out[i] = filepath.Join(home, rel)
				}
			}
			return out
		}
		profile.ReadOnlyPaths = reroot(profile.ReadOnlyPaths)
		profile.WritablePaths = reroot(profile.WritablePaths)
		cmd := agent.Command{
			Path: "true",
			Env:  []string{"ANTHROPIC_API_KEY=dummy-for-test"},
		}
		wrapped, err := sbx.Build(cmd, profile, SandboxSpec{Worktree: dir, Home: home})
		if err != nil {
			t.Fatalf("Build refused the claude profile, want acceptance via env injection: %v", err)
		}
		if indexOf(wrapped.Args, "/bin/sh") < 0 {
			t.Errorf("args = %v, want the bootstrap wrapper (staged env)", wrapped.Args)
		}
		if wrapped.Cleanup != nil {
			if err := wrapped.Cleanup(); err != nil {
				t.Errorf("Cleanup: %v", err)
			}
		}
	})

	t.Run("gemini accepted via sandbox HOME", func(t *testing.T) {
		a, ok := registry.Get("gemini")
		if !ok {
			t.Skip("gemini is not available on this host")
		}
		wrapped, err := sbx.Build(agent.Command{Path: "true"}, a.SandboxProfile(), spec)
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		if indexOf(wrapped.Args, "/bin/sh") >= 0 {
			t.Errorf("args = %v, want no bootstrap wrapper when nothing is staged", wrapped.Args)
		}
	})

	t.Run("opencode profile accepted against a fabricated home", func(t *testing.T) {
		a, ok := registry.Get("opencode")
		if !ok {
			t.Skip("opencode is not available on this host")
		}
		// Re-root the shipped profile's home-relative paths onto a small
		// fabricated home. Staging the host's real npm plugin cache here
		// made this subtest copy hundreds of megabytes on developer
		// machines (and time out); the staging behaviour itself is pinned
		// hermetically by the fabricated-home tests above.
		home := t.TempDir()
		for _, rel := range []string{
			".config/opencode/opencode.json",
			".cache/opencode/npm/pkg/index.js",
		} {
			p := filepath.Join(home, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		profile := a.SandboxProfile()
		if len(profile.ReadOnlyPaths) == 0 {
			t.Skip("opencode reports no read-only paths to stage")
		}
		reroot := func(paths []string) []string {
			out := append([]string(nil), paths...)
			for i, p := range out {
				rel, err := filepath.Rel(realHome, p)
				if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
					out[i] = filepath.Join(home, rel)
				}
			}
			return out
		}
		profile.ReadOnlyPaths = reroot(profile.ReadOnlyPaths)
		profile.WritablePaths = reroot(profile.WritablePaths)
		wrapped, err := sbx.Build(agent.Command{Path: "true"}, profile, SandboxSpec{Worktree: dir, Home: home})
		if err != nil {
			t.Fatalf("Build with the shipped opencode profile shape: %v", err)
		}
		if indexOf(wrapped.Args, "/bin/sh") < 0 {
			t.Errorf("args = %v, want the bootstrap wrapper", wrapped.Args)
		}
		if wrapped.Cleanup != nil {
			if err := wrapped.Cleanup(); err != nil {
				t.Errorf("Cleanup: %v", err)
			}
		}
	})
}

// TestWithinWorktreeResolvesSymlinkedRoots pins the macOS case: t.TempDir and
// the caller report /var/..., while the kernel and agentbox report
// /private/var/.... A path that does not exist yet must still count as inside
// when its parent resolves under the worktree.
func TestWithinWorktreeResolvesSymlinkedRoots(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if !withinWorktree(link, filepath.Join(link, "not-created-yet")) {
		t.Error("a not-yet-created path under the worktree must count as inside")
	}
	if withinWorktree(link, filepath.Join(dir, "outside")) {
		t.Error("a sibling path must count as outside")
	}
}

// TestFilterLineTranslatesAgentboxEvents pins the event unwrapping: child
// output is forwarded, a denial becomes a violation, and unknown lines survive.
func TestFilterLineTranslatesAgentboxEvents(t *testing.T) {
	sbx := agentboxCLI{binary: "agentbox"}
	cases := []struct {
		name       string
		stream     Stream
		line       string
		wantStream Stream
		wantLine   string
		wantKeep   bool
	}{
		{
			name:       "stdout",
			stream:     StreamStderr,
			line:       `{"version":1,"type":"stdout","text":"hi\n"}`,
			wantStream: StreamStdout,
			wantLine:   "hi",
			wantKeep:   true,
		},
		{
			name:       "stderr",
			stream:     StreamStdout,
			line:       `{"version":1,"type":"stderr","text":"bad\n"}`,
			wantStream: StreamStderr,
			wantLine:   "bad",
			wantKeep:   true,
		},
		{
			name:       "denied becomes a violation",
			stream:     StreamStderr,
			line:       `{"version":1,"type":"denied","path":"/x","kind":"write","policy_change":"allow_write"}`,
			wantStream: StreamStdout,
			wantKeep:   true,
		},
		{
			name:       "limit hit",
			stream:     StreamStdout,
			line:       `{"version":1,"type":"limit_hit","kind":"CPU limit"}`,
			wantStream: StreamStderr,
			wantLine:   "agentbox: limit hit: CPU limit",
			wantKeep:   true,
		},
		{
			name:     "started is dropped",
			stream:   StreamStdout,
			line:     `{"version":1,"type":"started","command":["true"]}`,
			wantKeep: false,
		},
		{
			name:     "exited is dropped",
			stream:   StreamStdout,
			line:     `{"version":1,"type":"exited","code":0,"timed_out":false}`,
			wantKeep: false,
		},
		{
			name:     "empty text is dropped",
			stream:   StreamStdout,
			line:     `{"version":1,"type":"stdout","text":""}`,
			wantKeep: false,
		},
		{
			name:       "unknown version passes through",
			stream:     StreamStdout,
			line:       `{"version":2,"type":"stdout","text":"hi\n"}`,
			wantStream: StreamStdout,
			wantLine:   `{"version":2,"type":"stdout","text":"hi\n"}`,
			wantKeep:   true,
		},
		{
			name:       "plain line passes through",
			stream:     StreamStderr,
			line:       "agentbox: run started",
			wantStream: StreamStderr,
			wantLine:   "agentbox: run started",
			wantKeep:   true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stream, line, keep := sbx.FilterLine(tc.stream, []byte(tc.line))
			if keep != tc.wantKeep {
				t.Fatalf("keep = %v, want %v", keep, tc.wantKeep)
			}
			if !keep {
				return
			}
			if stream != tc.wantStream {
				t.Errorf("stream = %v, want %v", stream, tc.wantStream)
			}
			if tc.wantLine != "" && string(line) != tc.wantLine {
				t.Errorf("line = %q, want %q", line, tc.wantLine)
			}
			if tc.name == "denied becomes a violation" {
				v, ok := ParseViolation(line)
				if !ok {
					t.Fatalf("denied line is not a violation: %s", line)
				}
				if v.Operation != "denied" || v.Path != "/x" || v.Reason != "write allow_write" {
					t.Errorf("violation = %+v", v)
				}
			}
		})
	}
}

func TestIsViolationIsAnAliasForParseViolation(t *testing.T) {
	v, ok := IsViolation([]byte(`{"op":"read","path":"/x","reason":"blocked"}`))
	if !ok {
		t.Fatal("IsViolation returned false for a valid line")
	}
	if v.Operation != "read" || v.Path != "/x" || v.Reason != "blocked" {
		t.Errorf("violation = %+v", v)
	}
	if _, ok := IsViolation([]byte(`plain agent output`)); ok {
		t.Error("IsViolation matched a plain line")
	}
}

func TestMissingFlagsChecksTheFrozenSet(t *testing.T) {
	full := "usage: agentbox run --project <PROJECT> --json --net <on|off|install|proxy> " +
		"--timeout <SECONDS> --cpu-limit <SECONDS> --memory-limit <BYTES> --home-dir <DIR> --writable-path <DIR> --allow-mnt -- <COMMAND>..."
	if missing := MissingFlags(full); len(missing) != 0 {
		t.Fatalf("MissingFlags = %v, want none", missing)
	}
	want := []string{"--json", "--net", "--timeout", "--cpu-limit", "--memory-limit", "--home-dir", "--writable-path", "--allow-mnt"}
	if got := MissingFlags("usage: agentbox run --project <PROJECT>"); !slicesEqual(got, want) {
		t.Fatalf("MissingFlags = %v, want %v", got, want)
	}
	if got := MissingFlags(""); !slicesEqual(got, requiredFlags) {
		t.Fatalf("MissingFlags = %v, want every required flag", got)
	}
}

// slicesEqual compares two string slices element by element.
func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// indexOf returns the position of want in values, or -1.
func indexOf(values []string, want string) int {
	for i, value := range values {
		if value == want {
			return i
		}
	}
	return -1
}
