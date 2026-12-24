package edit

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIsProtectedPathCaseVariants(t *testing.T) {
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"/w/.git/config", true},
		{"/w/.GIT/config", true},
		{"/w/.Git/hooks/pre-commit", true},
		{"/w/.mcp-filepuff.json", true},
		{"/w/.MCP-Filepuff.JSON", true},
		{"/w/src/main.go", false},
		{"/w/.github/ci.yml", false},
		{"/w/.gitignore", false},
	} {
		t.Run(tc.path, func(t *testing.T) {
			if got := isProtectedPath(tc.path); got != tc.want {
				t.Fatalf("isProtectedPath(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}
}

// caseInsensitiveFS reports whether dir folds case in file names.
func caseInsensitiveFS(t *testing.T, dir string) bool {
	t.Helper()
	probe := filepath.Join(dir, "CaseProbe")
	if err := os.WriteFile(probe, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := os.Stat(filepath.Join(dir, "caseprobe"))
	return err == nil
}

func TestProtectedPathsDeniedWithCaseVariants(t *testing.T) {
	dir := t.TempDir()
	if !caseInsensitiveFS(t, dir) {
		t.Skip("temp dir is on a case-sensitive filesystem; case aliases of .git cannot reach the real directory")
	}
	if err := os.MkdirAll(filepath.Join(dir, ".git", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitCfg := filepath.Join(dir, ".git", "config")
	if err := os.WriteFile(gitCfg, []byte("[core]\n\tbare = false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, ".mcp-filepuff.json")
	if err := os.WriteFile(cfg, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := mkEngine(t)
	for _, tc := range []struct {
		name string
		path string
		ed   ASTEdit
	}{
		{"replace .GIT/config", filepath.Join(dir, ".GIT", "config"), ASTEdit{Operation: EditReplace, Selector: ASTSelector{Text: "bare = false"}, NewContent: "bare = true"}},
		{"create .Git/hooks/pre-commit", filepath.Join(dir, ".Git", "hooks", "pre-commit"), ASTEdit{Operation: EditCreate, NewContent: "#!/bin/sh\n"}},
		{"replace .MCP-filepuff.json", filepath.Join(dir, ".MCP-filepuff.json"), ASTEdit{Operation: EditReplace, Selector: ASTSelector{Text: "{}"}, NewContent: "{\"a\":1}"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ed := tc.ed
			ed.File = tc.path
			res, _ := e.Apply(context.Background(), &ed)
			if res.Success || !strings.Contains(res.Error, ".git") {
				t.Fatalf("write allowed: %+v", res)
			}
		})
	}
	if b, _ := os.ReadFile(gitCfg); !strings.Contains(string(b), "bare = false") {
		t.Fatalf(".git/config modified: %q", b)
	}
	if b, _ := os.ReadFile(cfg); string(b) != "{}\n" {
		t.Fatalf("config modified: %q", b)
	}
}

func TestProtectedOnDiskSameFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".git", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	hook := filepath.Join(dir, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(hook, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if !protectedOnDisk(hook) {
		t.Fatal("real hook not protected")
	}
	if protectedOnDisk(filepath.Join(dir, "other.txt")) {
		t.Fatal("ordinary path protected")
	}
}

func TestLockKeySharedByHardLinks(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.txt")
	b := filepath.Join(dir, "b.txt")
	if err := os.WriteFile(a, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(a, b); err != nil {
		t.Skipf("hard links unsupported: %v", err)
	}
	if lockKey(a) != lockKey(b) {
		t.Fatalf("hard links got different keys: %q %q", lockKey(a), lockKey(b))
	}
	missing := filepath.Join(dir, "new.txt")
	if lockKey(missing) != missing {
		t.Fatalf("missing file key = %q, want its path", lockKey(missing))
	}
}

func TestApplyKeepsHardLink(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.txt")
	b := filepath.Join(dir, "b.txt")
	if err := os.WriteFile(a, []byte("alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(a, b); err != nil {
		t.Skipf("hard links unsupported: %v", err)
	}
	res, _ := mkEngine(t).Apply(context.Background(), &ASTEdit{
		File: a, Operation: EditReplace, Selector: ASTSelector{Text: "alpha"}, NewContent: "beta",
	})
	if !res.Success || !res.Applied {
		t.Fatalf("edit failed: %+v", res)
	}
	if got, _ := os.ReadFile(b); string(got) != "beta\n" {
		t.Fatalf("hard link not updated: %q", got)
	}
}

func TestApplyInReadOnlyDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(p, []byte("alpha\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	res, _ := mkEngine(t).Apply(context.Background(), &ASTEdit{
		File: p, Operation: EditReplace, Selector: ASTSelector{Text: "alpha"}, NewContent: "beta",
	})
	if !res.Success || !res.Applied {
		t.Fatalf("edit failed: %+v", res)
	}
	if got, _ := os.ReadFile(p); string(got) != "beta\n" {
		t.Fatalf("content = %q", got)
	}
}
