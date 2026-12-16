package platform

import "testing"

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
