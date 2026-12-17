package platform

import (
	"runtime"
	"testing"
)

func TestIsWSLPathRecognisesCrossBoundaryRoots(t *testing.T) {
	crossBoundary := []string{
		`//wsl$/Ubuntu/home/dev/repo`,
		`//WSL.LOCALHOST/Ubuntu/home/dev/repo`,
		`/mnt/c/go-projects/antakarsa`,
	}
	for _, path := range crossBoundary {
		if !isWSLPath(path) {
			t.Fatalf("%s should be treated as a WSL path", path)
		}
	}
	native := []string{
		`C:\go-projects\antakarsa`,
		`/home/dev/repo`,
		`/mntx/repo`,
	}
	for _, path := range native {
		if isWSLPath(path) {
			t.Fatalf("%s should not be treated as a WSL path", path)
		}
	}
}

// TestCrossBoundaryClassifies pins the decision table with the host facts passed
// in: CI never runs on Windows, so runtime.GOOS cannot exercise the refusal.
func TestCrossBoundaryClassifies(t *testing.T) {
	cases := []struct {
		name      string
		goos      string
		repoRoot  string
		wslDistro string
		refused   bool
	}{
		{"windows-wsl-unc-path", "windows", `\\wsl$\Ubuntu\repo`, "", true},
		{"windows-mnt-path", "windows", `/mnt/c/repo`, "", true},
		{"windows-native-with-wsl-env", "windows", `C:\go-projects\antakarsa`, "Ubuntu", true},
		{"windows-native-no-wsl-env", "windows", `C:\go-projects\antakarsa`, "", false},
		{"linux-mnt-path", "linux", `/mnt/c/repo`, "", false},
		{"darwin-native", "darwin", `/Users/dev/repo`, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			refused, reason := Classify(tc.goos, tc.repoRoot, tc.wslDistro)
			if refused != tc.refused {
				t.Fatalf("Classify(%q, %q, %q) refused = %t, want %t",
					tc.goos, tc.repoRoot, tc.wslDistro, refused, tc.refused)
			}
			if refused && reason == "" {
				t.Fatal("refused with an empty reason")
			}
			if !refused && reason != "" {
				t.Fatalf("allowed with reason %q, want no reason", reason)
			}
		})
	}
}

// TestReasonComposesRefusalSentence pins the user-facing sentence doctor and
// create_task report, so the prefix and detail cannot drift apart.
func TestReasonComposesRefusalSentence(t *testing.T) {
	want := "cross-boundary setup refused: Windows host with a WSL repository; run the binary, plugin and repo in one environment"
	if got := Reason(crossBoundaryDetail); got != want {
		t.Fatalf("Reason(%q) = %q, want %q", crossBoundaryDetail, got, want)
	}
}

// TestWSLFromMirrorsAgentboxDetection pins the /proc/version decision agentbox
// makes: only a Linux kernel whose version text names Microsoft is WSL, and the
// match is case-insensitive.
func TestWSLFromMirrorsAgentboxDetection(t *testing.T) {
	cases := []struct {
		name    string
		goos    string
		version string
		want    bool
	}{
		{"wsl-kernel", "linux", "Linux version 6.18.58.1-microsoft-standard-WSL2 (gcc ...)", true},
		{"wsl-kernel-capitalised", "linux", "Linux version 5.15.90.1-Microsoft-standard-WSL2 (gcc ...)", true},
		{"plain-linux", "linux", "Linux version 6.8.0-45-generic (buildd@lcy02) ...", false},
		{"windows-host", "windows", "Linux version 6.18.58.1-microsoft-standard-WSL2", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := wslFrom(tc.goos, tc.version); got != tc.want {
				t.Fatalf("wslFrom(%q, %q) = %t, want %t", tc.goos, tc.version, got, tc.want)
			}
		})
	}
}

// TestUnderMntIsSeparatorSafe pins the /mnt classification: /mnt itself and any
// path inside it match, while a sibling with the same prefix (/mntx) does not.
func TestUnderMntIsSeparatorSafe(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{"/mnt", true},
		{"/mnt/", true},
		{"/mnt/g/repo", true},
		{"/mnt/g/../x", true},
		{"/mntx/repo", false},
		{"/home/dev/repo", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := underMnt(tc.path); got != tc.want {
			t.Errorf("underMnt(%q) = %t, want %t", tc.path, got, tc.want)
		}
	}
}

// TestAgentboxHidesPathFollowsWSLAndMnt overrides the /proc/version seam: on a
// WSL host /mnt is hidden, elsewhere it is not. Only a Linux host can be WSL, so
// the host-dependent half is skipped where GOOS cannot be forced.
func TestAgentboxHidesPathFollowsWSLAndMnt(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("WSL() is only true on a Linux host; the wslFrom table covers the decision")
	}
	original := readProcVersion
	t.Cleanup(func() { readProcVersion = original })

	readProcVersion = func() string { return "Linux version 6.18.58.1-microsoft-standard-WSL2" }
	if !AgentboxHidesPath("/mnt/g/repo") {
		t.Error("a WSL host should hide a path under /mnt")
	}
	if AgentboxHidesPath("/home/dev/repo") {
		t.Error("a path outside /mnt is never hidden")
	}

	readProcVersion = func() string { return "Linux version 6.8.0-45-generic" }
	if AgentboxHidesPath("/mnt/g/repo") {
		t.Error("a plain Linux host does not hide /mnt")
	}
}
