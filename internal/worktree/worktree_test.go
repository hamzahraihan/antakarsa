package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSlug(t *testing.T) {
	cases := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "plain", input: "add auth", want: "add-auth"},
		{name: "mixed case", input: "Add Auth", want: "add-auth"},
		{name: "symbols collapse", input: "feat: login!!!", want: "feat-login"},
		{name: "leading and trailing spaces", input: "  trim me  ", want: "trim-me"},
		{name: "already slug", input: "task-42", want: "task-42"},
		{name: "unicode folds", input: "café au lait", want: "caf-au-lait"},
		{name: "empty", input: "   ", wantErr: true},
		{name: "dot", input: ".", wantErr: true},
		{name: "dotdot", input: "..", wantErr: true},
		{name: "forward slash", input: "a/b", wantErr: true},
		{name: "back slash", input: `a\b`, wantErr: true},
		{name: "leading dash", input: "-rf", wantErr: true},
		{name: "only symbols", input: "!!!", wantErr: true},
		{name: "control char", input: "a\x00b", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Slug(tc.input)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Slug(%q) = %q, want error", tc.input, got)
				}
				if !errors.Is(err, ErrInvalidName) {
					t.Fatalf("Slug(%q) error = %v, want ErrInvalidName", tc.input, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Slug(%q): %v", tc.input, err)
			}
			if got != tc.want {
				t.Errorf("Slug(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestSlugLongNameIsTruncatedAndUnique(t *testing.T) {
	long1 := strings.Repeat("a", 120) + "-one"
	long2 := strings.Repeat("a", 120) + "-two"
	s1, err := Slug(long1)
	if err != nil {
		t.Fatalf("Slug long1: %v", err)
	}
	s2, err := Slug(long2)
	if err != nil {
		t.Fatalf("Slug long2: %v", err)
	}
	if len(s1) > maxSlugLen+1+8 {
		t.Errorf("slug length = %d, want <= %d", len(s1), maxSlugLen+9)
	}
	if s1 == s2 {
		t.Errorf("two different long names produced the same slug %q", s1)
	}
}

func TestAllocateSuffixAvoidsCollisions(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	first, err := AllocateSuffix(ctx, root, "demo", nil)
	if err != nil {
		t.Fatalf("AllocateSuffix: %v", err)
	}
	if err := os.MkdirAll(first.Path, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	second, err := AllocateSuffix(ctx, root, "demo", nil)
	if err != nil {
		t.Fatalf("AllocateSuffix second: %v", err)
	}
	if second.Path == first.Path {
		t.Fatalf("AllocateSuffix reused %q", first.Path)
	}
	if !strings.HasSuffix(second.Path, "worktree-demo-2") || second.Branch != "ak/demo-2" {
		t.Errorf("second candidate = %+v, want suffix worktree-demo-2 and ak/demo-2", second)
	}
}

type fakeBranches map[string]bool

func (f fakeBranches) BranchExists(_ context.Context, branch string) (bool, error) {
	return f[branch], nil
}

func TestInspectReportsPathAndBranchCollisions(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	candidate, err := Inspect(ctx, root, "demo", fakeBranches{"ak/demo": true})
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	if candidate.PathExists || !candidate.BranchExists || !candidate.Taken() {
		t.Fatalf("candidate = %+v, want only branch taken", candidate)
	}
	if err := os.MkdirAll(candidate.Path, 0o755); err != nil {
		t.Fatal(err)
	}
	candidate, err = Inspect(ctx, root, "demo", fakeBranches{"ak/demo": true})
	if err != nil {
		t.Fatalf("Inspect path+branch: %v", err)
	}
	if !candidate.PathExists || !candidate.BranchExists {
		t.Fatalf("candidate = %+v, want path and branch taken", candidate)
	}
	if _, err := AllocateSuffix(ctx, root, "demo", fakeBranches{"ak/demo": true, "ak/demo-2": true}); err != nil {
		t.Fatalf("AllocateSuffix skipping branches: %v", err)
	}
}

func TestEnsureInside(t *testing.T) {
	root := t.TempDir()
	if err := EnsureInside(root, filepath.Join(root, "child", "deep")); err != nil {
		t.Fatalf("inside path rejected: %v", err)
	}
	if err := EnsureInside(root, filepath.Join(root, "..", "escape")); !errors.Is(err, ErrEscapesRoot) {
		t.Fatalf("escaping path error = %v, want ErrEscapesRoot", err)
	}
}

type fakeChecker struct {
	ignored map[string]bool
	err     error
}

func (f fakeChecker) IsIgnored(_ context.Context, path string) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	return f.ignored[path], nil
}

func TestEnsureGitignoreCreatesFile(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	root := filepath.Join(repo, ".ak")
	checker := fakeChecker{ignored: map[string]bool{}}

	warning, err := EnsureGitignore(ctx, checker, repo, root)
	if err != nil {
		t.Fatalf("EnsureGitignore: %v", err)
	}
	if warning != "" {
		t.Fatalf("unexpected warning: %s", warning)
	}
	data, err := os.ReadFile(filepath.Join(repo, ".gitignore"))
	if err != nil {
		t.Fatalf("read .gitignore: %v", err)
	}
	if string(data) != ".ak/\n" {
		t.Errorf(".gitignore = %q, want %q", data, ".ak/\n")
	}
}

func TestEnsureGitignorePreservesContentAndCRLF(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	root := filepath.Join(repo, ".ak")
	original := "node_modules/\r\ndist/\r\n"
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(original), 0o644); err != nil {
		t.Fatalf("seed .gitignore: %v", err)
	}
	checker := fakeChecker{ignored: map[string]bool{}}

	if _, err := EnsureGitignore(ctx, checker, repo, root); err != nil {
		t.Fatalf("EnsureGitignore: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(repo, ".gitignore"))
	if err != nil {
		t.Fatalf("read .gitignore: %v", err)
	}
	if string(data) != original+".ak/\r\n" {
		t.Errorf(".gitignore = %q, want %q", data, original+".ak/\r\n")
	}
}

func TestEnsureGitignoreAppendsNewlineBeforeRule(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	root := filepath.Join(repo, ".ak")
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte("dist/"), 0o644); err != nil {
		t.Fatalf("seed .gitignore: %v", err)
	}
	checker := fakeChecker{ignored: map[string]bool{}}
	if _, err := EnsureGitignore(ctx, checker, repo, root); err != nil {
		t.Fatalf("EnsureGitignore: %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(repo, ".gitignore"))
	if string(data) != "dist/\n.ak/\n" {
		t.Errorf(".gitignore = %q, want %q", data, "dist/\n.ak/\n")
	}
}

func TestEnsureGitignoreSkipsWhenAlreadyIgnored(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	root := filepath.Join(repo, ".ak")
	original := "*.log\n.ak/\n"
	if err := os.WriteFile(filepath.Join(repo, ".gitignore"), []byte(original), 0o644); err != nil {
		t.Fatalf("seed .gitignore: %v", err)
	}
	checker := fakeChecker{ignored: map[string]bool{".ak/": true}}
	if _, err := EnsureGitignore(ctx, checker, repo, root); err != nil {
		t.Fatalf("EnsureGitignore: %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(repo, ".gitignore"))
	if string(data) != original {
		t.Errorf("already-ignored .gitignore changed to %q", data)
	}
}

func TestEnsureGitignoreIsAppendedOnce(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	root := filepath.Join(repo, ".ak")
	checker := fakeChecker{ignored: map[string]bool{}}
	if _, err := EnsureGitignore(ctx, checker, repo, root); err != nil {
		t.Fatalf("first EnsureGitignore: %v", err)
	}
	// After the first run git would now report the path as ignored.
	checker.ignored[".ak/"] = true
	if _, err := EnsureGitignore(ctx, checker, repo, root); err != nil {
		t.Fatalf("second EnsureGitignore: %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(repo, ".gitignore"))
	if strings.Count(string(data), ".ak/") != 1 {
		t.Errorf(".gitignore contains .ak/ %d times, want 1: %q",
			strings.Count(string(data), ".ak/"), data)
	}
}

func TestEnsureGitignoreWarnsWhenUnwritable(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	root := filepath.Join(repo, ".ak")
	// A directory where the file should be makes reading/writing fail.
	if err := os.Mkdir(filepath.Join(repo, ".gitignore"), 0o755); err != nil {
		t.Fatalf("mkdir .gitignore: %v", err)
	}
	checker := fakeChecker{ignored: map[string]bool{}}
	warning, err := EnsureGitignore(ctx, checker, repo, root)
	if err != nil {
		t.Fatalf("EnsureGitignore returned error, want warning: %v", err)
	}
	if warning == "" {
		t.Fatal("expected a warning when .gitignore cannot be written")
	}
}

func TestEnsureGitignoreSkipsSymlinkedGitignore(t *testing.T) {
	for _, tc := range []struct {
		name     string
		dangling bool
	}{
		{name: "symlink to outside file"},
		{name: "dangling symlink", dangling: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			repo := t.TempDir()
			root := filepath.Join(repo, ".ak")
			outsideDir := t.TempDir()
			target := filepath.Join(outsideDir, "outside.gitignore")
			original := []byte("outside\r\n")
			if !tc.dangling {
				if err := os.WriteFile(target, original, 0o644); err != nil {
					t.Fatalf("seed outside target: %v", err)
				}
			}
			link := filepath.Join(repo, ".gitignore")
			if err := os.Symlink(target, link); err != nil {
				t.Skipf("symlink not available: %v", err)
			}
			checker := fakeChecker{ignored: map[string]bool{}}
			warning, err := EnsureGitignore(ctx, checker, repo, root)
			if err != nil {
				t.Fatalf("EnsureGitignore returned error, want warning: %v", err)
			}
			if warning == "" {
				t.Fatal("expected a warning when .gitignore is a symlink")
			}
			if tc.dangling {
				if _, statErr := os.Stat(target); !errors.Is(statErr, os.ErrNotExist) {
					t.Errorf("dangling symlink target was created (stat err = %v)", statErr)
				}
			} else {
				data, readErr := os.ReadFile(target)
				if readErr != nil {
					t.Fatalf("read outside target: %v", readErr)
				}
				if string(data) != string(original) {
					t.Errorf("outside target changed to %q, want byte-identical %q", data, original)
				}
			}
			if info, lstatErr := os.Lstat(link); lstatErr != nil || info.Mode()&os.ModeSymlink == 0 {
				t.Errorf(".gitignore should remain a symlink (info=%v err=%v)", info, lstatErr)
			}
		})
	}
}

func TestEnsureGitignoreSkipsExternalRoot(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	external := t.TempDir()
	checker := fakeChecker{ignored: map[string]bool{}}
	warning, err := EnsureGitignore(ctx, checker, repo, external)
	if err != nil {
		t.Fatalf("EnsureGitignore: %v", err)
	}
	if warning != "" {
		t.Fatalf("unexpected warning: %s", warning)
	}
	if _, statErr := os.Stat(filepath.Join(repo, ".gitignore")); !errors.Is(statErr, os.ErrNotExist) {
		t.Error(".gitignore should not be created for an external root")
	}
}

func TestPrepareDefaultRoot(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	res, err := Prepare(ctx, fakeChecker{ignored: map[string]bool{}}, Options{
		RepoRoot: repo,
		Name:     "Add Auth",
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if res.Slug != "add-auth" {
		t.Errorf("slug = %q, want add-auth", res.Slug)
	}
	wantRoot := filepath.Join(repo, ".ak")
	if filepath.Clean(res.Root) != filepath.Clean(wantRoot) {
		t.Errorf("root = %q, want %q", res.Root, wantRoot)
	}
	if res.GitignoreWarning != "" {
		t.Errorf("unexpected warning: %s", res.GitignoreWarning)
	}
}

func TestPrepareOverrideOutsideRepo(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	external := t.TempDir()
	res, err := Prepare(ctx, fakeChecker{ignored: map[string]bool{}}, Options{
		RepoRoot:     repo,
		Name:         "task",
		RootOverride: external,
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if filepath.Clean(res.Root) != filepath.Clean(external) {
		t.Errorf("root = %q, want %q", res.Root, external)
	}
	if _, statErr := os.Stat(filepath.Join(repo, ".gitignore")); !errors.Is(statErr, os.ErrNotExist) {
		t.Error(".gitignore must not be touched for an external override")
	}
}

func TestPrepareDefaultRootOutsideRepo(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	external := t.TempDir()
	res, err := Prepare(ctx, fakeChecker{ignored: map[string]bool{}}, Options{
		RepoRoot:    repo,
		Name:        "task",
		DefaultRoot: external,
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if filepath.Clean(res.Root) != filepath.Clean(external) {
		t.Errorf("root = %q, want %q", res.Root, external)
	}
	if _, statErr := os.Stat(filepath.Join(repo, ".gitignore")); !errors.Is(statErr, os.ErrNotExist) {
		t.Error(".gitignore must not be touched for an external default root")
	}
}

func TestPrepareRootPrecedence(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	override := t.TempDir()
	host := t.TempDir()
	def := t.TempDir()
	checker := fakeChecker{ignored: map[string]bool{}}

	res, err := Prepare(ctx, checker, Options{
		RepoRoot: repo, Name: "a", RootOverride: override, HostRoot: host, DefaultRoot: def,
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if filepath.Clean(res.Root) != filepath.Clean(override) {
		t.Errorf("override+host+default: root = %q, want override %q", res.Root, override)
	}

	res, err = Prepare(ctx, checker, Options{
		RepoRoot: repo, Name: "a", HostRoot: host, DefaultRoot: def,
	})
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if filepath.Clean(res.Root) != filepath.Clean(host) {
		t.Errorf("host+default: root = %q, want host %q", res.Root, host)
	}
}

func FuzzSlug(f *testing.F) {
	for _, seed := range []string{"task", "a/b", "..", "-bad", "issue #42", strings.Repeat("x", 100)} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, name string) {
		slug, err := Slug(name)
		if err != nil {
			return
		}
		if slug == "" {
			t.Fatalf("Slug(%q) returned an empty slug", name)
		}
		if strings.ContainsAny(slug, `/\`) || slug == "." || slug == ".." {
			t.Fatalf("Slug(%q) = %q, which is not a safe path component", name, slug)
		}
		if len(slug) > 64+1+8 {
			t.Fatalf("Slug(%q) = %q, length %d exceeds maximum", name, slug, len(slug))
		}
	})
}
