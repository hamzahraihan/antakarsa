package store

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// TestOpenReadOnlyReadsAndNeverCreates pins the doctor contract for the store:
// an existing database is readable, writes are refused, a missing file is an
// error without being created, and reading leaves no WAL/SHM files behind.
func TestOpenReadOnlyReadsAndNeverCreates(t *testing.T) {
	ctx := context.Background()

	// Missing database: must fail and create nothing (not even the directory).
	missingDir := filepath.Join(t.TempDir(), ".ak")
	missingPath := filepath.Join(missingDir, "antakarsa.db")
	if _, err := OpenReadOnly(ctx, missingPath); err == nil {
		t.Fatal("OpenReadOnly on a missing database succeeded, want an error")
	}
	if _, err := os.Stat(missingDir); !os.IsNotExist(err) {
		t.Fatalf("OpenReadOnly created the database directory: %v", err)
	}

	// Existing database with a task row: readable through the read-only handle.
	dir := t.TempDir()
	path := filepath.Join(dir, ".ak", "antakarsa.db")
	rw, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := rw.Create(ctx, sampleTask("t_readonly")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := rw.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Let SQLite checkpoint/remove its WAL/SHM on close; the file itself stays.
	before, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	ro, err := OpenReadOnly(ctx, path)
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	tasks, err := ro.List(ctx)
	if err != nil {
		t.Fatalf("List read-only: %v", err)
	}
	if len(tasks) != 1 || tasks[0].ID != "t_readonly" {
		t.Fatalf("read-only List = %+v, want t_readonly", tasks)
	}
	// Writes are refused on the read-only connection.
	if _, err := ro.Reserve(ctx, ReserveOptions{SessionID: "s", Mode: "attach"}); err == nil {
		t.Fatal("Reserve on a read-only handle succeeded, want an error")
	}
	if err := ro.Close(); err != nil {
		t.Fatalf("Close read-only: %v", err)
	}
	after, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("directory entries changed after read-only open: before %v after %v", names(before), names(after))
	}
}

// TestOpenReadOnlySeesLiveWAL pins the concurrent-writer case: rows still only
// in the writer's WAL are visible to the read-only handle, and the read does
// not need to create anything (the writer owns -wal/-shm).
func TestOpenReadOnlySeesLiveWAL(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, ".ak", "antakarsa.db")
	rw, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer rw.Close()
	if err := rw.Create(ctx, sampleTask("t_live_wal")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	before, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	ro, err := OpenReadOnly(ctx, path)
	if err != nil {
		t.Fatalf("OpenReadOnly with live WAL: %v", err)
	}
	tasks, err := ro.List(ctx)
	if err != nil {
		t.Fatalf("List read-only: %v", err)
	}
	if len(tasks) != 1 || tasks[0].ID != "t_live_wal" {
		t.Fatalf("read-only List = %+v, want the uncheckpointed t_live_wal row", tasks)
	}
	if err := ro.Close(); err != nil {
		t.Fatalf("Close read-only: %v", err)
	}
	after, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatalf("read-only open with a live WAL created files: before %v after %v", names(before), names(after))
	}
}

func names(entries []os.DirEntry) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}
