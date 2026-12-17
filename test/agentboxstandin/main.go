// Command agentboxstandin is a test double for the agentbox CLI that the
// Agentbox runner shells out to. It implements the call shape version 2 of the
// interface uses:
//
//	agentboxstandin run --project <dir> --json --net <off|proxy> [--config <toml>]
//	    [--cpu-limit <seconds>] [--memory-limit <bytes>] [--timeout <seconds>]
//	    -- <agent...>
//
// and does exactly three things: it emits a started event and one denied event
// in agentbox's version 1 JSON stream, then replaces itself with the agent
// command. It confines nothing. Its only purpose is to prove the seam between
// the runner, the CLI wiring and get_status end to end without a real sandbox,
// so the e2e test can run on every platform, Windows included.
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

// event is one line of agentbox's version 1 JSON event stream. Fields that do
// not apply to a type are omitted, matching the real envelope.
type event struct {
	Version      int    `json:"version"`
	Type         string `json:"type"`
	Path         string `json:"path,omitempty"`
	Kind         string `json:"kind,omitempty"`
	PolicyChange string `json:"policy_change,omitempty"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "agentboxstandin:", err)
		os.Exit(2)
	}
}

// run parses the flags, reports a blocked write outside the project through the
// JSON stream, and runs the agent command with inherited stdio. It returns an
// error only for its own misuse; a failing agent exits through its own code.
func run(args []string) error {
	if len(args) == 0 || args[0] != "run" {
		return fmt.Errorf("want the run subcommand, got %q", args)
	}
	if len(args) == 2 && args[1] == "--help" {
		fmt.Fprintln(os.Stdout, usage())
		return nil
	}
	project, agentArgs, err := parse(args[1:])
	if err != nil {
		return err
	}

	for _, ev := range []event{
		{Version: 1, Type: "started"},
		{
			Version:      1,
			Type:         "denied",
			Path:         filepath.Join(filepath.Dir(project), "blocked-by-sandbox.txt"),
			Kind:         "write",
			PolicyChange: "allow_write",
		},
	} {
		line, err := json.Marshal(ev)
		if err != nil {
			return fmt.Errorf("encode event: %w", err)
		}
		if _, err := fmt.Fprintln(os.Stdout, string(line)); err != nil {
			return fmt.Errorf("write event: %w", err)
		}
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

// usage describes the call shape. AGENTBOX_STANDIN_HELP_OMIT removes one flag
// from the text so a test can simulate an upstream rename without a second
// stand-in binary.
func usage() string {
	flags := []string{
		"--project <dir>",
		"--json",
		"--net <off|proxy>",
		"--config <toml>",
		"--cpu-limit <seconds>",
		"--memory-limit <bytes>",
		"--timeout <seconds>",
		"--home-dir <dir>",
		"--writable-path <dir>",
		"--allow-mnt",
	}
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

// parse walks the flags up to "--" and returns the project directory and the
// agent argv. Unknown arguments are refused rather than ignored, so a change to
// the layout fails the test instead of silently passing.
func parse(args []string) (string, []string, error) {
	var project string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--project":
			if i+1 >= len(args) {
				return "", nil, fmt.Errorf("--project needs a value")
			}
			i++
			project = args[i]
		case "--json", "--allow-mnt":
		case "--net", "--config", "--cpu-limit", "--memory-limit", "--timeout", "--home-dir", "--writable-path":
			if i+1 >= len(args) {
				return "", nil, fmt.Errorf("%s needs a value", args[i])
			}
			i++
		case "--":
			agentArgs := args[i+1:]
			if len(agentArgs) == 0 {
				return "", nil, fmt.Errorf("no agent command after --")
			}
			if project == "" {
				return "", nil, fmt.Errorf("missing --project")
			}
			return project, agentArgs, nil
		default:
			return "", nil, fmt.Errorf("unknown argument %q", args[i])
		}
	}
	return "", nil, fmt.Errorf("missing -- before the agent command")
}
