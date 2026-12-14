package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// benchRepo builds a temporary repository with a branch whose diff is several
// MiB, well past DiffCapBytes, and returns a client plus the branch name. The
// existing newRepo helper takes a *testing.T, so a benchmark needs its own.
func benchRepo(b *testing.B) (*Client, string) {
	b.Helper()
	dir := b.TempDir()
	run := func(args ...string) {
		b.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			b.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	run("init", "-b", "main")
	run("config", "user.name", "Antakarsa Benchmark")
	run("config", "user.email", "bench@antakarsa.invalid")
	run("config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("initial\n"), 0o644); err != nil {
		b.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "initial commit")

	const branch = "ak/bench-diff"
	run("checkout", "-b", branch)
	// Four times the cap of added lines, so git produces far more output than
	// DiffCapped keeps.
	var big strings.Builder
	line := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcde\n"
	for big.Len() < 4*DiffCapBytes {
		big.WriteString(line)
	}
	if err := os.WriteFile(filepath.Join(dir, "big.txt"), []byte(big.String()), 0o644); err != nil {
		b.Fatal(err)
	}
	run("add", "big.txt")
	run("commit", "-m", "add a large file")
	run("checkout", "main")

	return New(dir), branch
}

// BenchmarkDiffCapped measures a capped diff of a multi-MiB change. It also
// pins the contract: the result is exactly DiffCapBytes long and truncated, so
// time and memory are bounded by the cap rather than the diff size.
func BenchmarkDiffCapped(b *testing.B) {
	ctx := context.Background()
	c, branch := benchRepo(b)

	diff, truncated, err := c.DiffCapped(ctx, "main", branch)
	if err != nil {
		b.Fatalf("DiffCapped: %v", err)
	}
	if !truncated {
		b.Fatal("DiffCapped truncated = false, want true for a multi-MiB diff")
	}
	if len(diff) != DiffCapBytes {
		b.Fatalf("len(DiffCapped) = %d, want the cap %d", len(diff), DiffCapBytes)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, _, err := c.DiffCapped(ctx, "main", branch); err != nil {
			b.Fatalf("DiffCapped: %v", err)
		}
	}
}
