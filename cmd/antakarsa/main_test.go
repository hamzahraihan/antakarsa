package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSandboxExtraHosts(t *testing.T) {
	cases := []struct {
		name    string
		value   string
		want    []string
		wantErr string
	}{
		{name: "unset", value: "", want: nil},
		{name: "blank", value: "  ", want: nil},
		{
			name:  "two hosts with spaces",
			value: " api.sandbase.ai, 100milionseek.top ",
			want:  []string{"api.sandbase.ai", "100milionseek.top"},
		},
		{name: "empty entry", value: "api.example.com,", wantErr: "empty entry"},
		{name: "scheme is not a hostname", value: "https://api.example.com", wantErr: "not a plain hostname"},
		{name: "port is not a hostname", value: "api.example.com:443", wantErr: "not a plain hostname"},
		{name: "underscore is not a hostname", value: "bad_host", wantErr: "not a plain hostname"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("ANTAKARSA_AGENTBOX_EXTRA_HOSTS", tc.value)
			got, err := sandboxExtraHosts()
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("sandboxExtraHosts() = %v, want an error mentioning %q", got, tc.wantErr)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Errorf("error = %q, want it to mention %q", err.Error(), tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("sandboxExtraHosts(): %v", err)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Errorf("hosts = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMergeNetworkHosts(t *testing.T) {
	got := mergeNetworkHosts(
		[]string{"opencode.ai"},
		[]string{"opencode.ai", "api.sandbase.ai", "API.SANDBASE.AI", "api.anthropic.com"},
	)
	want := "opencode.ai,api.sandbase.ai,api.anthropic.com"
	if strings.Join(got, ",") != want {
		t.Errorf("merged hosts = %v, want %s", got, want)
	}
	if got := mergeNetworkHosts(nil, nil); len(got) != 0 {
		t.Errorf("mergeNetworkHosts(nil, nil) = %v, want empty", got)
	}
}

// TestHandleListTasksWithoutDatabaseIsReadOnly pins that listing tasks in a
// repo where no task has ever run emits the empty list and creates nothing:
// the TUI plugin calls list-tasks passively on load in any repo.
func TestHandleListTasksWithoutDatabaseIsReadOnly(t *testing.T) {
	root := t.TempDir()

	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stdout = w
	handleListTasks([]string{"--repo", root, "--json"})
	os.Stdout = oldStdout
	if err := w.Close(); err != nil {
		t.Fatalf("close pipe writer: %v", err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read captured stdout: %v", err)
	}
	if err := r.Close(); err != nil {
		t.Errorf("close pipe reader: %v", err)
	}

	if got := strings.TrimSpace(string(out)); got != "{\n  \"tasks\": []\n}" {
		t.Errorf("list-tasks --json = %q, want the empty {tasks: []} shape", got)
	}
	if _, err := os.Stat(filepath.Join(root, ".ak")); !os.IsNotExist(err) {
		t.Errorf("stat .ak after list-tasks: err = %v, want not-exist (no .ak, DB or WAL created)", err)
	}
}

// TestSandboxPersistentHome pins the per-agent derivation: <root>/sandbox-home/<agent>
// beside the worktree, with path-ish names refused.
func TestSandboxPersistentHome(t *testing.T) {
	wt := filepath.Join("repo", ".ak", "worktree-opencode")
	want := filepath.Join("repo", ".ak", "sandbox-home", "opencode")
	got, err := sandboxPersistentHome(wt, "opencode")
	if err != nil {
		t.Fatalf("sandboxPersistentHome: %v", err)
	}
	if got != want {
		t.Errorf("persistent home = %q, want %q", got, want)
	}
	for _, name := range []string{"", ".", "..", "a/b"} {
		if _, err := sandboxPersistentHome(wt, name); err == nil {
			t.Errorf("sandboxPersistentHome(%q): want an error", name)
		}
	}
}
