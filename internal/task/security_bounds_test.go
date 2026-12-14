package task

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/contract"
)

func TestRecursionGuardFailsClosedOnMalformedDepth(t *testing.T) {
	allowed := []string{"", "0", "00"}
	for _, value := range allowed {
		t.Run("allowed/"+value, func(t *testing.T) {
			t.Setenv("ANTAKARSA_DEPTH", value)
			if err := recursionGuard(); err != nil {
				t.Fatalf("recursionGuard() with %q = %v, want nil", value, err)
			}
		})
	}

	malformed := []string{"x", "1x", "-1", "0x1", " 1", "1 ", "+1", "9999999999999999999999"}
	for _, value := range malformed {
		t.Run("malformed/"+value, func(t *testing.T) {
			t.Setenv("ANTAKARSA_DEPTH", value)
			err := recursionGuard()
			if !errors.Is(err, contract.ErrRecursion) {
				t.Fatalf("recursionGuard() with %q = %v, want ErrRecursion", value, err)
			}
		})
	}

	// A well-formed positive depth is still refused as before.
	t.Setenv("ANTAKARSA_DEPTH", "1")
	if err := recursionGuard(); !errors.Is(err, contract.ErrRecursion) {
		t.Fatalf("recursionGuard() with \"1\" = %v, want ErrRecursion", err)
	}
}

func TestCreateRejectsHugeTimeoutBeforeCreatingWorktree(t *testing.T) {
	t.Setenv("ANTAKARSA_DEPTH", "")
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{LaunchSupervisor: noSupervisor})

	res, err := svc.Create(context.Background(), contract.CreateTaskArgs{
		Name: "huge-timeout", Prompt: "p", Mode: contract.ModeLaunch, Timeout: 1e308,
	})
	if !errors.Is(err, contract.ErrInvalidInput) {
		t.Fatalf("Create with timeout 1e308 error = %v, want ErrInvalidInput", err)
	}
	if res.TaskID != "" {
		t.Fatalf("Create returned a task despite rejecting the timeout: %+v", res)
	}
	matches, globErr := filepath.Glob(filepath.Join(dir, ".ak", "worktree-*"))
	if globErr != nil {
		t.Fatal(globErr)
	}
	if len(matches) != 0 {
		t.Fatalf("worktree was created before timeout validation: %v", matches)
	}
}

func TestCreatePreservesTimeoutDefaultsAndNormalTimeouts(t *testing.T) {
	t.Setenv("ANTAKARSA_DEPTH", "")
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{
		MaxConcurrent:    10,
		LaunchSupervisor: noSupervisor,
		DefaultTimeout:   30 * time.Minute,
	})

	cases := []struct {
		name    string
		timeout float64
		want    float64
	}{
		{"normal-timeout", 7, 7},
		{"zero-timeout", 0, 1800},
		{"negative-timeout", -5, 1800},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := svc.Create(context.Background(), contract.CreateTaskArgs{
				Name: tc.name, Prompt: "p", Mode: contract.ModeLaunch, Timeout: tc.timeout,
			})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			if res.Timeout == nil || *res.Timeout != tc.want {
				t.Fatalf("result timeout = %v, want %v", res.Timeout, tc.want)
			}
		})
	}
}

func TestWaitArgsRejectsHugeTimeout(t *testing.T) {
	t.Setenv("ANTAKARSA_DEPTH", "")
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{})

	_, err := svc.WaitArgs(context.Background(), contract.WaitArgs{
		TaskIDs: []string{"t_missing"}, Timeout: 1e308,
	})
	if !errors.Is(err, contract.ErrInvalidInput) {
		t.Fatalf("WaitArgs with timeout 1e308 error = %v, want ErrInvalidInput", err)
	}
	if !strings.Contains(err.Error(), "too large") {
		t.Fatalf("WaitArgs error = %v, want the bound to be named", err)
	}

	_, err = svc.WaitArgs(context.Background(), contract.WaitArgs{
		TaskIDs: []string{"t_missing"}, Timeout: math.NaN(),
	})
	if !errors.Is(err, contract.ErrInvalidInput) {
		t.Fatalf("WaitArgs with NaN timeout error = %v, want ErrInvalidInput", err)
	}
}

func TestWaitArgsPreservesExistingTimeoutBehaviour(t *testing.T) {
	t.Setenv("ANTAKARSA_DEPTH", "")
	dir, st := newTestRepo(t)
	svc := testService(dir, st, Config{})

	// Non-positive timeouts still reach Wait, which rejects them.
	_, err := svc.WaitArgs(context.Background(), contract.WaitArgs{
		TaskIDs: []string{"t_missing"}, Timeout: 0,
	})
	if !errors.Is(err, contract.ErrInvalidInput) {
		t.Fatalf("WaitArgs with timeout 0 error = %v, want ErrInvalidInput", err)
	}

	// A normal timeout is accepted and reaches the task lookup.
	_, err = svc.WaitArgs(context.Background(), contract.WaitArgs{
		TaskIDs: []string{"t_missing"}, Timeout: 5,
	})
	if !errors.Is(err, contract.ErrNotFound) {
		t.Fatalf("WaitArgs with timeout 5 error = %v, want ErrNotFound", err)
	}
}

func TestSecondsToDurationBounds(t *testing.T) {
	if _, err := secondsToDuration(1e308); !errors.Is(err, contract.ErrInvalidInput) {
		t.Fatalf("secondsToDuration(1e308) error = %v, want ErrInvalidInput", err)
	}
	if d, err := secondsToDuration(7); err != nil || d != 7*time.Second {
		t.Fatalf("secondsToDuration(7) = %v, %v, want 7s, nil", d, err)
	}
	if d, err := secondsToDuration(-1); err != nil || d != -time.Second {
		t.Fatalf("secondsToDuration(-1) = %v, %v, want -1s, nil", d, err)
	}
}
