// Command agentboxstandin is a test double for the agentbox CLI that the
// Agentbox runner shells out to. It implements the frozen call shape
//
//	agentboxstandin run --profile <json-file> --violations-json -- <agent...>
//
// and does exactly three things: it reads the profile document, prints one
// machine-readable violation, and replaces itself with the agent command. It
// confines nothing. Its only purpose is to prove the seam between the runner,
// the CLI wiring and get_status end to end without a real sandbox, so the e2e
// test can run on every platform, Windows included.
//
// It lives outside the shipped command on purpose: nothing in cmd/ or
// internal/ knows about it, and the release build never includes it.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// profile is the part of the profile document the stand-in needs. The real
// agentbox reads the whole document; this test double only proves the paths
// Antakarsa hands over are the ones it expects.
type profile struct {
	Worktree string `json:"worktree"`
	MainTree string `json:"main_tree"`
}

// violation is one blocked action, in the shape ParseViolation accepts.
type violation struct {
	Operation string `json:"op"`
	Path      string `json:"path"`
	Reason    string `json:"reason"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "agentboxstandin:", err)
		os.Exit(2)
	}
}

// run parses the frozen flags, reports one blocked write outside the worktree,
// and runs the agent command with inherited stdio. It returns an error only for
// its own misuse; a failing agent exits through its own code.
func run(args []string) error {
	if len(args) == 0 || args[0] != "run" {
		return fmt.Errorf("want the run subcommand, got %q", args)
	}
	if len(args) == 2 && args[1] == "--help" {
		fmt.Fprintln(os.Stdout, usage())
		return nil
	}
	profilePath, agentArgs, err := parse(args[1:])
	if err != nil {
		return err
	}
	p, err := readProfile(profilePath)
	if err != nil {
		return err
	}

	line, err := json.Marshal(violation{
		Operation: "write",
		Path:      filepath.Join(p.MainTree, "blocked-by-sandbox.txt"),
		Reason:    "write outside the worktree (stand-in)",
	})
	if err != nil {
		return fmt.Errorf("encode violation: %w", err)
	}
	if _, err := fmt.Fprintln(os.Stdout, string(line)); err != nil {
		return fmt.Errorf("write violation: %w", err)
	}

	cmd := exec.Command(agentArgs[0], agentArgs[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			os.Exit(exitErr.ExitCode())
		}
		return fmt.Errorf("run agent: %w", err)
	}
	return nil
}

// usage describes the frozen call shape. AGENTBOX_STANDIN_HELP_OMIT removes
// one flag from the text so a test can simulate an upstream rename without a
// second stand-in binary.
func usage() string {
	flags := []string{"--profile <json-file>", "--violations-json"}
	omit := os.Getenv("AGENTBOX_STANDIN_HELP_OMIT")
	kept := flags[:0]
	for _, flag := range flags {
		if omit != "" && strings.HasPrefix(flag, omit) {
			continue
		}
		kept = append(kept, flag)
	}
	return "usage: agentboxstandin run " + strings.Join(kept, " ") + " -- <agent...>"
}

// parse walks the flags up to "--" and returns the profile path and the agent
// argv. Unknown arguments are refused rather than ignored, so a change to the
// layout fails the test instead of silently passing.
func parse(args []string) (string, []string, error) {
	var profilePath string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--profile":
			if i+1 >= len(args) {
				return "", nil, fmt.Errorf("--profile needs a value")
			}
			i++
			profilePath = args[i]
		case "--violations-json":
		case "--":
			agentArgs := args[i+1:]
			if len(agentArgs) == 0 {
				return "", nil, fmt.Errorf("no agent command after --")
			}
			if profilePath == "" {
				return "", nil, fmt.Errorf("missing --profile")
			}
			return profilePath, agentArgs, nil
		default:
			return "", nil, fmt.Errorf("unknown argument %q", args[i])
		}
	}
	return "", nil, fmt.Errorf("missing -- before the agent command")
}

// readProfile decodes the document the runner wrote and refuses one that is
// missing the paths a real sandbox would need.
func readProfile(path string) (profile, error) {
	var p profile
	raw, err := os.ReadFile(path)
	if err != nil {
		return p, fmt.Errorf("read profile: %w", err)
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return p, fmt.Errorf("decode profile: %w", err)
	}
	if p.Worktree == "" {
		return p, fmt.Errorf("profile has no worktree")
	}
	if p.MainTree == "" {
		return p, fmt.Errorf("profile has no main_tree")
	}
	return p, nil
}
