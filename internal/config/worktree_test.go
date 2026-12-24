package config

import (
	"os"
	"path/filepath"
	"testing"
)

// makeWorktreeLayout builds, under a fresh temp dir, a main working tree and a
// linked worktree that share a git common directory — mirroring the on-disk
// format that `git worktree add` produces (verified against real git):
//
//	main/.git/                         (directory — common dir)
//	main/.git/worktrees/wt/commondir   ("../..")
//	wt/.git                            (file: "gitdir: <abs>/main/.git/worktrees/wt")
func makeWorktreeLayout(t *testing.T) (mainTree, worktree string) {
	t.Helper()
	root := t.TempDir()
	mainTree = filepath.Join(root, "main")
	worktree = filepath.Join(root, "wt")
	wtGitDir := filepath.Join(mainTree, ".git", "worktrees", "wt")

	for _, d := range []string{mainTree, worktree, wtGitDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(worktree, ".git"), "gitdir: "+wtGitDir+"\n")
	writeFile(t, filepath.Join(wtGitDir, "commondir"), "../..\n")
	return mainTree, worktree
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestIsPathAllowed_Worktree(t *testing.T) {
	mainTree, worktree := makeWorktreeLayout(t)

	// A second, unrelated repository (its own .git directory).
	otherRoot := t.TempDir()
	otherRepo := filepath.Join(otherRoot, "other")
	if err := os.MkdirAll(filepath.Join(otherRepo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A plain directory that is not a git repository at all.
	nonRepo := t.TempDir()

	tests := []struct {
		name     string
		cfg      *Config
		path     string
		expected bool
	}{
		{
			name:     "file in linked worktree from main workspace",
			cfg:      &Config{WorkspaceRoot: mainTree, AllowWorktrees: true},
			path:     filepath.Join(worktree, "file.go"),
			expected: true,
		},
		{
			name:     "file in main tree from worktree workspace",
			cfg:      &Config{WorkspaceRoot: worktree, AllowWorktrees: true},
			path:     filepath.Join(mainTree, "file.go"),
			expected: true,
		},
		{
			name:     "non-existent new file in worktree is allowed",
			cfg:      &Config{WorkspaceRoot: mainTree, AllowWorktrees: true},
			path:     filepath.Join(worktree, "pkg", "newfile.go"),
			expected: true,
		},
		{
			name:     "in-root file still allowed with worktree awareness on",
			cfg:      &Config{WorkspaceRoot: mainTree, AllowWorktrees: true},
			path:     filepath.Join(mainTree, "main.go"),
			expected: true,
		},
		{
			name:     "worktree rejected when awareness disabled",
			cfg:      &Config{WorkspaceRoot: mainTree, AllowWorktrees: false},
			path:     filepath.Join(worktree, "file.go"),
			expected: false,
		},
		{
			name:     "different repository rejected",
			cfg:      &Config{WorkspaceRoot: mainTree, AllowWorktrees: true},
			path:     filepath.Join(otherRepo, "file.go"),
			expected: false,
		},
		{
			name:     "non-git sibling directory rejected",
			cfg:      &Config{WorkspaceRoot: mainTree, AllowWorktrees: true},
			path:     filepath.Join(nonRepo, "file.go"),
			expected: false,
		},
		{
			name:     "traversal still blocked with awareness on",
			cfg:      &Config{WorkspaceRoot: mainTree, AllowWorktrees: true},
			path:     filepath.Join(mainTree, "../../../etc/passwd"),
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.cfg.IsPathAllowed(tt.path); got != tt.expected {
				t.Errorf("IsPathAllowed(%q) = %v, want %v", tt.path, got, tt.expected)
			}
		})
	}
}

func TestAllowWorktrees_DefaultAndEnv(t *testing.T) {
	if !Default().AllowWorktrees {
		t.Error("Default().AllowWorktrees = false, want true (worktree awareness on by default)")
	}

	t.Setenv("MCP_ALLOW_WORKTREES", "false")
	cfg, err := Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AllowWorktrees {
		t.Error("AllowWorktrees = true after MCP_ALLOW_WORKTREES=false, want false")
	}
}
