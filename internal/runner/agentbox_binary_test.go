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
			name:    "env name agentbox cannot keep",
			profile: agent.Profile{Env: []string{"ANTHROPIC_API_KEY"}},
			spec:    SandboxSpec{Worktree: dir},
			want:    "credential proxy",
		},
		{
			name:    "env assignment",
			profile: agent.Profile{Env: []string{"ANTHROPIC_API_KEY=sk-x"}},
			spec:    SandboxSpec{Worktree: dir},
			want:    "not a variable name",
		},
		{
			name:    "writable path outside the worktree",
			profile: agent.Profile{WritablePaths: []string{"/home/u/.claude"}},
			spec:    SandboxSpec{Worktree: dir},
			want:    "writes only inside the worktree",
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

// TestAgentboxStagesHomeReadOnlyFiles pins contract v3 seeding: a read-only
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
	fakeAgent := filepath.Join(t.TempDir(), "fake-agent")
	script := "#!/bin/sh\n" +
		"printf 'args:'; for a in \"$@\"; do printf ' <%s>' \"$a\"; done; echo\n" +
		"cat \"$HOME/.config/opencode/opencode.json\"; echo\n" +
		"exit 7\n"
	if err := os.WriteFile(fakeAgent, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	sandboxHome := t.TempDir()
	cmd := exec.Command("/bin/sh", "-c",
		seedScript([]string{".config/opencode/opencode.json"}),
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
}

// TestAgentboxRefusesUnstageableHomeFiles pins the fail-closed side of
// seeding: a home read-only path that cannot be staged (missing, a
// directory, or over the size cap) refuses the launch naming the path, and a
// writable path outside both the worktree and the home is still refused.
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
			name:    "directory as read-only path under home",
			profile: agent.Profile{ReadOnlyPaths: []string{filepath.Join(home, ".config")}},
			want:    "not a regular file",
		},
		{
			name:    "oversized read-only file under home",
			profile: agent.Profile{ReadOnlyPaths: []string{oversized}},
			want:    "exceeds the",
		},
		{
			name:    "writable path outside worktree and home",
			profile: agent.Profile{WritablePaths: []string{"/elsewhere/state"}},
			want:    "sandbox HOME",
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

// TestAgentboxBuiltInAgentProfileBoundary pins where contract v3 leaves the
// built-in adapters: claude is still refused before anything starts because
// its profile keeps API-key environment variables agentbox cannot pass
// (credentials must come from a file or the credential proxy, not inherited
// env); gemini's profile is writable paths under the home only, which the
// sandbox HOME satisfies; opencode's read-only config file is staged when it
// exists on the host and named as the refusal when it does not. The
// fabricated-home staging behaviour itself is pinned by
// TestAgentboxStagesHomeReadOnlyFiles, which does not depend on the host.
func TestAgentboxBuiltInAgentProfileBoundary(t *testing.T) {
	dir := t.TempDir()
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

	t.Run("claude refused on env", func(t *testing.T) {
		a, ok := registry.Get("claude")
		if !ok {
			t.Skip("claude is not available on this host")
		}
		if _, err := sbx.Build(agent.Command{Path: "true"}, a.SandboxProfile(), spec); err == nil {
			t.Fatal("Build accepted the claude profile, want a refusal on its env vars")
		} else if !strings.Contains(err.Error(), "cannot keep environment variable") {
			t.Errorf("error = %q, want the env refusal", err)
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

	t.Run("opencode staged or named missing", func(t *testing.T) {
		a, ok := registry.Get("opencode")
		if !ok {
			t.Skip("opencode is not available on this host")
		}
		profile := a.SandboxProfile()
		if len(profile.ReadOnlyPaths) == 0 {
			t.Skip("opencode reports no read-only paths to stage")
		}
		wrapped, err := sbx.Build(agent.Command{Path: "true"}, profile, spec)
		if _, statErr := os.Stat(profile.ReadOnlyPaths[0]); statErr == nil {
			if err != nil {
				t.Fatalf("Build with the host config present: %v", err)
			}
			if indexOf(wrapped.Args, "/bin/sh") < 0 {
				t.Errorf("args = %v, want the bootstrap wrapper", wrapped.Args)
			}
			if wrapped.Cleanup != nil {
				if err := wrapped.Cleanup(); err != nil {
					t.Errorf("Cleanup: %v", err)
				}
			}
			return
		}
		if err == nil {
			t.Fatalf("Build accepted the profile with its config file missing: %v", wrapped.Args)
		}
		if !strings.Contains(err.Error(), "cannot stage") {
			t.Errorf("error = %q, want the staging refusal naming the missing file", err)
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
		"--timeout <SECONDS> --cpu-limit <SECONDS> --memory-limit <BYTES> -- <COMMAND>..."
	if missing := MissingFlags(full); len(missing) != 0 {
		t.Fatalf("MissingFlags = %v, want none", missing)
	}
	want := []string{"--json", "--net", "--timeout", "--cpu-limit", "--memory-limit"}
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
