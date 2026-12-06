package agent

import (
	"runtime"
	"strings"
	"testing"
)

func TestCheckLaunchable(t *testing.T) {
	tests := []struct {
		goos    string
		path    string
		wantErr bool
	}{
		// A batch shim under a spaced path cannot carry arguments on Windows.
		{"windows", `C:\Users\Asep Saepuloh\AppData\Roaming\npm\opencode.cmd`, true},
		{"windows", `C:\Users\Asep Saepuloh\AppData\Roaming\npm\claude.BAT`, true},
		{"windows", "C:\\Users\\Asep Saepuloh\\npm\\opencode.Cmd", true},
		// Same shim in a path that needs no quoting starts fine.
		{"windows", `C:\tools\opencode.cmd`, false},
		{"windows", `C:\Program Files\nodejs\node.exe`, false},
		{"windows", `C:\Users\Asep Saepuloh\bin\opencode.exe`, false},
		// Outside Windows a batch-file rule does not apply.
		{"linux", "/opt/my tools/opencode", false},
		{"darwin", "/Users/me/opencode.cmd", false},
		{"linux", "/usr/local/bin/opencode", false},
	}
	for _, tc := range tests {
		err := checkLaunchable(tc.goos, "opencode", tc.path)
		if tc.wantErr {
			if err == nil {
				t.Errorf("checkLaunchable(%q, %q) = nil, want a refusal", tc.goos, tc.path)
				continue
			}
			for _, want := range []string{"batch shim", "WSL2", "ANTAKARSA_AGENT_BIN_OPENCODE"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("checkLaunchable(%q, %q) = %q, want it to mention %q", tc.goos, tc.path, err, want)
				}
			}
			continue
		}
		if err != nil {
			t.Errorf("checkLaunchable(%q, %q) = %v, want nil", tc.goos, tc.path, err)
		}
	}
}

func TestNeedsQuoting(t *testing.T) {
	for _, s := range []string{"", "a b", "a\tb", `a"b`} {
		if !needsQuoting(s) {
			t.Errorf("needsQuoting(%q) = false, want true", s)
		}
	}
	for _, s := range []string{`C:\tools\opencode.cmd`, "/usr/local/bin/opencode"} {
		if needsQuoting(s) {
			t.Errorf("needsQuoting(%q) = true, want false", s)
		}
	}
}

// TestResolveAgentBinaryRefusesSpacedShimOnWindows pins the user-visible
// behaviour: the error names the agent and the shim, so a task fails with a
// reason instead of an opaque cmd.exe message.
func TestResolveAgentBinaryRefusesSpacedShimOnWindows(t *testing.T) {
	if got, err := resolveAgentBinary("opencode", `C:\tools\opencode.cmd`); err != nil || got != `C:\tools\opencode.cmd` {
		t.Fatalf("resolveAgentBinary(unspaced shim) = %q, %v", got, err)
	}

	_, err := resolveAgentBinary("opencode", `C:\Users\Asep Saepuloh\npm\opencode.cmd`)
	if runtime.GOOS != "windows" {
		if err != nil {
			t.Fatalf("a non-windows platform refused the shim: %v", err)
		}
		return
	}
	if err == nil {
		t.Fatal("a spaced batch shim was accepted on windows")
	}
	if !strings.Contains(err.Error(), "agent opencode:") {
		t.Fatalf("error = %q, want it to name the agent", err)
	}
	if !strings.Contains(err.Error(), "batch shim") {
		t.Fatalf("error = %q, want the batch-shim refusal", err)
	}
}

func TestEnvBinaryOverride(t *testing.T) {
	cases := map[string]string{
		"opencode": "ANTAKARSA_AGENT_BIN_OPENCODE",
		"claude":   "ANTAKARSA_AGENT_BIN_CLAUDE",
		"oh-my-pi": "ANTAKARSA_AGENT_BIN_OH_MY_PI",
		"a.b":      "ANTAKARSA_AGENT_BIN_A_B",
	}
	for name, want := range cases {
		if got := EnvBinaryOverride(name); got != want {
			t.Errorf("EnvBinaryOverride(%q) = %q, want %q", name, got, want)
		}
	}
}

// TestLookupBinaryPrefersTheOverride pins that an exported variable wins over
// PATH, which is the only way to run a built-in adapter whose PATH entry is a
// shim Antakarsa refuses.
func TestLookupBinaryPrefersTheOverride(t *testing.T) {
	want := `C:\tools\opencode.exe`
	t.Setenv(EnvBinaryOverride("opencode"), want)
	got, err := LookupBinary("opencode")
	if err != nil {
		t.Fatalf("LookupBinary: %v", err)
	}
	if got != want {
		t.Fatalf("LookupBinary = %q, want the override %q", got, want)
	}
	if _, err := resolveAgentBinary("opencode", ""); err != nil {
		t.Fatalf("resolveAgentBinary without an explicit path ignored the override: %v", err)
	}
}

func TestLookupBinaryRefusesASpacedShimOverride(t *testing.T) {
	t.Setenv(EnvBinaryOverride("opencode"), `C:\Users\Me Myself\npm\opencode.cmd`)
	_, err := LookupBinary("opencode")
	if runtime.GOOS != "windows" {
		if err != nil {
			t.Fatalf("a non-windows platform refused the override: %v", err)
		}
		return
	}
	if err == nil {
		t.Fatal("a spaced batch shim override was accepted on windows")
	}
	if !strings.Contains(err.Error(), "the override") {
		t.Fatalf("error = %q, want it to name the override as the source", err)
	}
}

// TestLookupBinaryMissingName reports a name that is nowhere as an agent error
// rather than an empty path.
func TestLookupBinaryMissingName(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Setenv(EnvBinaryOverride("no-such-agent"), "")
	if _, err := LookupBinary("no-such-agent"); err == nil {
		t.Fatal("LookupBinary accepted an agent that is not on PATH")
	}
}
