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
//	main/.git/worktrees/wt/gitdir      ("<abs>/wt/.git")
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
	writeFile(t, filepath.Join(wtGitDir, "gitdir"), filepath.Join(worktree, ".git")+"\n")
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

func TestIsPathAllowed_ForgedGitLayout(t *testing.T) {
	base := t.TempDir()
	victim := filepath.Join(base, "victim")
	if err := os.MkdirAll(filepath.Join(victim, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	evil := filepath.Join(base, "evil")
	if err := os.MkdirAll(filepath.Join(evil, "gd"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(evil, ".git"), "gitdir: ./gd\n")
	writeFile(t, filepath.Join(evil, "gd", "commondir"), filepath.Join(victim, ".git")+"\n")

	cfg := &Config{WorkspaceRoot: evil, AllowWorktrees: true}
	if cfg.IsPathAllowed(filepath.Join(victim, "secret")) {
		t.Error("forged commondir: victim repo allowed")
	}

	// Forgery with a back-reference still fails: gd is not under <common>/worktrees/.
	writeFile(t, filepath.Join(evil, "gd", "gitdir"), filepath.Join(evil, ".git")+"\n")
	if cfg.IsPathAllowed(filepath.Join(victim, "secret")) {
		t.Error("forged back-reference: victim repo allowed")
	}

	// Forged worktrees/ layout whose common dir is the attacker's own.
	evil2 := filepath.Join(base, "evil2")
	gd := filepath.Join(evil2, "worktrees", "gd")
	if err := os.MkdirAll(gd, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(evil2, ".git"), "gitdir: "+gd+"\n")
	writeFile(t, filepath.Join(gd, "commondir"), "../..\n")
	writeFile(t, filepath.Join(gd, "gitdir"), filepath.Join(evil2, ".git")+"\n")
	cfg2 := &Config{WorkspaceRoot: evil2, AllowWorktrees: true}
	if cfg2.IsPathAllowed(filepath.Join(victim, "secret")) {
		t.Error("self-consistent forged worktree: victim repo allowed")
	}

	// Forged worktrees entry in a repo the workspace owns, pointing at a victim dir.
	evil3 := filepath.Join(base, "evil3")
	entry := filepath.Join(evil3, ".git", "worktrees", "x")
	if err := os.MkdirAll(entry, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(entry, "gitdir"), filepath.Join(victim, ".git")+"\n")
	cfg3 := &Config{WorkspaceRoot: evil3, AllowWorktrees: true}
	if cfg3.IsPathAllowed(filepath.Join(victim, "secret")) {
		t.Error("forged worktrees entry: victim allowed")
	}
}

func TestIsPathAllowed_WorktreeScope(t *testing.T) {
	mainTree, worktree := makeWorktreeLayout(t)

	t.Run("workspace subdirectory of repo gains nothing", func(t *testing.T) {
		sub := filepath.Join(mainTree, "pkg")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := &Config{WorkspaceRoot: sub, AllowWorktrees: true}
		for _, p := range []string{filepath.Join(mainTree, ".ssh", "id"), filepath.Join(worktree, "f.go")} {
			if cfg.IsPathAllowed(p) {
				t.Errorf("IsPathAllowed(%q) = true, want false", p)
			}
		}
	})

	t.Run("home dotfiles repo does not expose siblings", func(t *testing.T) {
		home := t.TempDir()
		if err := os.MkdirAll(filepath.Join(home, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		proj := filepath.Join(home, "proj")
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		cfg := &Config{WorkspaceRoot: proj, AllowWorktrees: true}
		if cfg.IsPathAllowed(filepath.Join(home, ".ssh", "id_ed25519")) {
			t.Error("dotfiles repo: ~/.ssh allowed")
		}
	})

	t.Run("sibling linked worktree allowed", func(t *testing.T) {
		wt2 := filepath.Join(filepath.Dir(mainTree), "wt2")
		gd := filepath.Join(mainTree, ".git", "worktrees", "wt2")
		for _, d := range []string{wt2, gd} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		writeFile(t, filepath.Join(wt2, ".git"), "gitdir: "+gd+"\n")
		writeFile(t, filepath.Join(gd, "commondir"), "../..\n")
		writeFile(t, filepath.Join(gd, "gitdir"), filepath.Join(wt2, ".git")+"\n")
		cfg := &Config{WorkspaceRoot: worktree, AllowWorktrees: true}
		if !cfg.IsPathAllowed(filepath.Join(wt2, "f.go")) {
			t.Error("sibling worktree denied")
		}
	})

	t.Run("main tree from linked worktree allowed", func(t *testing.T) {
		cfg := &Config{WorkspaceRoot: worktree, AllowWorktrees: true}
		if !cfg.IsPathAllowed(filepath.Join(mainTree, "f.go")) {
			t.Error("main tree denied")
		}
	})

	t.Run("unrelated directory beside the repo denied", func(t *testing.T) {
		cfg := &Config{WorkspaceRoot: mainTree, AllowWorktrees: true}
		if cfg.IsPathAllowed(filepath.Join(filepath.Dir(mainTree), "unrelated", "f")) {
			t.Error("unrelated dir allowed")
		}
	})
}

func TestIsPathAllowed_CaseInsensitiveFS(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "proj")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	alt := filepath.Join(dir, "Proj")
	a, errA := os.Stat(root)
	b, errB := os.Stat(alt)
	if errA != nil || errB != nil || !os.SameFile(a, b) {
		t.Skip("filesystem is case-sensitive")
	}
	cfg := &Config{WorkspaceRoot: root}
	for _, p := range []string{filepath.Join(alt, "new.go"), alt} {
		if !cfg.IsPathAllowed(p) {
			t.Errorf("IsPathAllowed(%q) = false, want true", p)
		}
	}
	if cfg.IsPathAllowed(filepath.Join(dir, "other", "x")) {
		t.Error("unrelated path allowed")
	}
}

func TestApplyFileConfig_OnlyNarrows(t *testing.T) {
	tests := []struct {
		name          string
		start         Config
		file          string
		wantWorktrees bool
		wantSymlinks  bool
	}{
		{"file cannot enable", Config{}, `{"allow_worktrees":true,"follow_symlinks":true}`, false, false},
		{"file can disable", Config{AllowWorktrees: true, FollowSymlinks: true}, `{"allow_worktrees":false,"follow_symlinks":false}`, false, false},
		{"absent keys keep value", Config{AllowWorktrees: true, FollowSymlinks: true}, `{"max_file_size":5}`, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := tt.start
			if err := applyFileConfig(&cfg, []byte(tt.file)); err != nil {
				t.Fatal(err)
			}
			if cfg.AllowWorktrees != tt.wantWorktrees || cfg.FollowSymlinks != tt.wantSymlinks {
				t.Errorf("got worktrees=%v symlinks=%v", cfg.AllowWorktrees, cfg.FollowSymlinks)
			}
		})
	}
}
