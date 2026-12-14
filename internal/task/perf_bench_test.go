package task

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/hamzahraihan/antakarsa/internal/agent"
	"github.com/hamzahraihan/antakarsa/internal/git"
	"github.com/hamzahraihan/antakarsa/internal/runner"
	"github.com/hamzahraihan/antakarsa/internal/store"
)

// BenchmarkWaitOnePass100IDs measures one Wait poll pass over 100 tasks.
// Every task is already terminal, so Wait reads all 100 rows and returns on
// the first pass instead of sleeping 100ms per poll: the poll loop's per-ID
// store read is measured without paying its backoff.
func BenchmarkWaitOnePass100IDs(b *testing.B) {
	ctx := context.Background()
	dir := b.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "state.db"))
	if err != nil {
		b.Fatalf("store.Open: %v", err)
	}
	b.Cleanup(func() { _ = st.Close() })

	ids := make([]string, 100)
	for i := range ids {
		id := fmt.Sprintf("t_%03d", i)
		if err := st.Create(ctx, store.Task{
			ID:           id,
			Name:         "bench",
			Mode:         "attach",
			Status:       "completed",
			Outcome:      "succeeded",
			RepoRoot:     dir,
			WorktreePath: filepath.Join(dir, "wt"),
			Branch:       "ak/bench",
			BaseBranch:   "main",
		}); err != nil {
			b.Fatalf("Create: %v", err)
		}
		ids[i] = id
	}
	svc := New(dir, st, git.New(dir), &agent.Fake{}, runner.Direct{}, Config{})

	res, err := svc.Wait(ctx, ids, time.Minute)
	if err != nil {
		b.Fatalf("Wait: %v", err)
	}
	if res.Outcome != "finished" || len(res.Finished) != len(ids) {
		b.Fatalf("Wait outcome=%q finished=%d, want finished/%d", res.Outcome, len(res.Finished), len(ids))
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := svc.Wait(ctx, ids, time.Minute); err != nil {
			b.Fatalf("Wait: %v", err)
		}
	}
}
