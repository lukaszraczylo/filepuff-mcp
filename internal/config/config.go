// Package config provides configuration management for the MCP file operations server.
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	json "github.com/goccy/go-json"
)

// Config holds all configuration options for the MCP server.
type Config struct {
	Formatters                 map[string]string `json:"formatters"`
	WorkspaceRoot              string            `json:"workspace_root"`
	LSPTimeout                 time.Duration     `json:"lsp_timeout"`
	SearchTimeout              time.Duration     `json:"search_timeout"`
	MaxFileSize                int64             `json:"max_file_size"`
	MaxParseSize               int64             `json:"max_parse_size"`
	MaxSearchResults           int               `json:"max_search_results"`
	MaxEditSize                int64             `json:"max_edit_size"`
	EnableLSP                  bool              `json:"enable_lsp"`
	FollowSymlinks             bool              `json:"follow_symlinks"`
	RespectGitignore           bool              `json:"respect_gitignore"`
	AllowWorktrees             bool              `json:"allow_worktrees"`
	ResourceLinkThresholdBytes int               `json:"resource_link_threshold_bytes"`
}

// Default values for configuration.
const (
	DefaultLSPTimeout                 = 10 * time.Second
	DefaultSearchTimeout              = 30 * time.Second
	DefaultMaxFileSize                = 10 * 1024 * 1024 // 10 MB
	DefaultMaxParseSize               = 10 * 1024 * 1024 // 10 MB
	DefaultMaxSearchResults           = 50
	DefaultMaxEditSize                = 100 * 1024 // 100 KB
	DefaultResourceLinkThresholdBytes = 64 * 1024  // 64 KiB
)

// Default returns a Config with default values.
func Default() *Config {
	return &Config{
		WorkspaceRoot:              ".",
		LSPTimeout:                 DefaultLSPTimeout,
		SearchTimeout:              DefaultSearchTimeout,
		MaxFileSize:                DefaultMaxFileSize,
		MaxParseSize:               DefaultMaxParseSize,
		MaxSearchResults:           DefaultMaxSearchResults,
		MaxEditSize:                DefaultMaxEditSize,
		EnableLSP:                  true,
		Formatters:                 make(map[string]string),
		FollowSymlinks:             true,
		RespectGitignore:           true,
		AllowWorktrees:             true,
		ResourceLinkThresholdBytes: DefaultResourceLinkThresholdBytes,
	}
}

// Load loads configuration from environment variables and optional config file.
// Priority: CLI flags > environment variables > config file > defaults.
func Load(workspaceRoot string) (*Config, error) {
	cfg := Default()

	// Set workspace root
	if workspaceRoot != "" {
		absPath, err := filepath.Abs(workspaceRoot)
		if err != nil {
			return nil, err
		}
		cfg.WorkspaceRoot = absPath
	} else if cwd, err := os.Getwd(); err == nil {
		cfg.WorkspaceRoot = cwd
	}

	// Try to load from config file in workspace root.
	// Save WorkspaceRoot before loading config file so it cannot be overridden.
	savedRoot := cfg.WorkspaceRoot
	configPath := filepath.Join(cfg.WorkspaceRoot, ".mcp-filepuff.json")
	if data, err := os.ReadFile(configPath); err == nil {
		if err := json.Unmarshal(data, cfg); err != nil {
			return nil, err
		}
	}
	// Restore WorkspaceRoot — config file must not override path guards.
	cfg.WorkspaceRoot = savedRoot

	// Clamp size/count limits so the config file cannot request excessive memory.
	const maxAllowedSize int64 = 100 * 1024 * 1024 // 100 MB
	const maxAllowedSearchResults = 100000
	if cfg.MaxFileSize > maxAllowedSize {
		cfg.MaxFileSize = maxAllowedSize
	}
	if cfg.MaxParseSize > maxAllowedSize {
		cfg.MaxParseSize = maxAllowedSize
	}
	if cfg.MaxEditSize > maxAllowedSize {
		cfg.MaxEditSize = maxAllowedSize
	}
	if cfg.MaxSearchResults > maxAllowedSearchResults {
		cfg.MaxSearchResults = maxAllowedSearchResults
	}
	if cfg.MaxSearchResults < 0 {
		cfg.MaxSearchResults = 0 // negative would re-enable unbounded search
	}

	// Override from environment variables
	cfg.loadFromEnv()

	return cfg, nil
}

func (c *Config) loadFromEnv() {
	if v := os.Getenv("MCP_WORKSPACE_ROOT"); v != "" {
		if absPath, err := filepath.Abs(v); err == nil {
			c.WorkspaceRoot = absPath
		}
	}

	if v := os.Getenv("MCP_LSP_TIMEOUT"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			c.LSPTimeout = d
		}
	}

	if v := os.Getenv("MCP_SEARCH_TIMEOUT"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			c.SearchTimeout = d
		}
	}

	if v := os.Getenv("MCP_ENABLE_LSP"); v == "false" || v == "0" {
		c.EnableLSP = false
	}

	if v := os.Getenv("MCP_FOLLOW_SYMLINKS"); v == "false" || v == "0" {
		c.FollowSymlinks = false
	}

	if v := os.Getenv("MCP_RESPECT_GITIGNORE"); v == "false" || v == "0" {
		c.RespectGitignore = false
	}

	if v := os.Getenv("MCP_ALLOW_WORKTREES"); v == "false" || v == "0" {
		c.AllowWorktrees = false
	}
}

// ResolvePath returns path as an absolute, cleaned path. A relative path is
// joined to the workspace root, not to the process working directory, so tools
// read the same file that IsPathAllowed checked.
func (c *Config) ResolvePath(path string) string {
	if path == "" || filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	root, err := filepath.Abs(c.WorkspaceRoot)
	if err != nil {
		root = c.WorkspaceRoot
	}
	return filepath.Join(root, path)
}

// IsPathAllowed checks if a path is within the workspace root.
// It resolves symlinks to prevent path traversal attacks. A relative path is
// resolved against the workspace root (see ResolvePath).
func (c *Config) IsPathAllowed(path string) bool {
	if path == "" {
		return false
	}
	absPath, err := filepath.Abs(c.ResolvePath(path))
	if err != nil {
		return false
	}

	// Get absolute path of workspace root
	absRoot, err := filepath.Abs(c.WorkspaceRoot)
	if err != nil {
		return false
	}

	// Always try to resolve workspace root symlinks for consistent comparison
	evalRoot, evalErr := filepath.EvalSymlinks(absRoot)
	if evalErr == nil {
		absRoot = evalRoot
	}

	// For the target path, try to resolve symlinks
	evalPath, evalErr := filepath.EvalSymlinks(absPath)
	if evalErr == nil {
		// File exists and was resolved
		absPath = evalPath
	} else {
		// File doesn't exist - resolve parent directories to match workspace root resolution
		// Walk up the tree until we find an existing directory
		dir := filepath.Dir(absPath)
		remaining := filepath.Base(absPath)

		for dir != "." && dir != "/" && dir != absPath {
			evalDir, evalErr := filepath.EvalSymlinks(dir)
			if evalErr == nil {
				// Found an existing directory, reconstruct the path
				absPath = filepath.Join(evalDir, remaining)
				break
			}
			// Move up one level
			newDir := filepath.Dir(dir)
			if newDir == dir {
				// Reached the root without finding an existing directory
				break
			}
			remaining = filepath.Join(filepath.Base(dir), remaining)
			dir = newDir
		}
	}

	// Compute relative path
	rel, err := filepath.Rel(absRoot, absPath)
	if err != nil {
		return false
	}

	// Check if the path is within workspace (doesn't start with ..)
	// This prevents both "../" attacks and symlink bypasses
	// The workspace root itself (rel == ".") is a valid, allowed path
	if !strings.HasPrefix(rel, "..") {
		return true
	}

	// Outside the workspace root. With worktree awareness on, allow the path when it
	// shares a git common directory with the workspace root — i.e. it is the same
	// repository's main tree or one of its linked worktrees (sibling directories).
	if c.AllowWorktrees {
		return c.allowedAsWorktree(absRoot, absPath)
	}
	return false
}

// allowedAsWorktree reports whether absPath belongs to the same git repository as
// the workspace root. A repository's main working tree and all of its linked
// worktrees share a single git common directory, so equal common directories mean
// the path is part of the same project even though it lives outside the workspace
// root. Returns false when either location is not inside a git repository.
func (c *Config) allowedAsWorktree(absRoot, absPath string) bool {
	rootCommon, ok := gitCommonDir(absRoot)
	if !ok {
		return false
	}
	// absPath may be a file or may not exist yet (new file); start from the nearest
	// directory.
	startDir := absPath
	if info, err := os.Stat(absPath); err != nil || !info.IsDir() {
		startDir = filepath.Dir(absPath)
	}
	pathCommon, ok := gitCommonDir(startDir)
	if !ok {
		return false
	}
	return pathCommon == rootCommon
}

// gitCommonDir returns the resolved git common directory owning startDir, walking
// up the tree until a .git entry is found. A directory .git belongs to a main
// working tree; a file .git ("gitdir: <path>") belongs to a linked worktree whose
// common directory is named by the commondir file in its git directory. Returns
// ok=false when startDir is not inside a git repository.
func gitCommonDir(startDir string) (string, bool) {
	dir := startDir
	for {
		gitPath := filepath.Join(dir, ".git")
		if info, err := os.Stat(gitPath); err == nil {
			if info.IsDir() {
				return resolveDir(gitPath), true
			}
			return commonDirFromGitFile(gitPath, dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", false // reached the filesystem root
		}
		dir = parent
	}
}

// commonDirFromGitFile resolves the git common directory referenced by a linked
// worktree's .git file (worktreeDir/.git, content "gitdir: <path>").
func commonDirFromGitFile(gitFile, worktreeDir string) (string, bool) {
	data, err := os.ReadFile(gitFile)
	if err != nil {
		return "", false
	}
	gitDir, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
	if !ok {
		return "", false
	}
	gitDir = strings.TrimSpace(gitDir)
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(worktreeDir, gitDir)
	}
	// The common directory is named by gitDir/commondir (relative to gitDir),
	// defaulting to gitDir itself when that file is absent.
	common := gitDir
	if cd, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		rel := strings.TrimSpace(string(cd))
		if !filepath.IsAbs(rel) {
			rel = filepath.Join(gitDir, rel)
		}
		common = rel
	}
	return resolveDir(common), true
}

// resolveDir returns the absolute, symlink-resolved form of p, matching the
// canonicalisation IsPathAllowed applies to the workspace root so comparisons are
// consistent.
func resolveDir(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = p
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return abs
}

// Validate validates the configuration and returns an error if invalid.
// Checks include:
// - MaxFileSize and MaxParseSize must be positive
// - LSPTimeout must be positive
// - WorkspaceRoot must exist (when not empty)
func (c *Config) Validate() error {
	// Validate MaxFileSize
	if c.MaxFileSize <= 0 {
		return fmt.Errorf("max_file_size must be positive, got %d", c.MaxFileSize)
	}

	// Validate MaxParseSize
	if c.MaxParseSize <= 0 {
		return fmt.Errorf("max_parse_size must be positive, got %d", c.MaxParseSize)
	}

	// Validate LSPTimeout
	if c.LSPTimeout <= 0 {
		return fmt.Errorf("lsp_timeout must be positive, got %v", c.LSPTimeout)
	}

	// Validate WorkspaceRoot exists
	if c.WorkspaceRoot != "" {
		info, err := os.Stat(c.WorkspaceRoot)
		if err != nil {
			if os.IsNotExist(err) {
				return fmt.Errorf("workspace_root does not exist: %s", c.WorkspaceRoot)
			}
			return fmt.Errorf("cannot access workspace_root: %w", err)
		}
		if !info.IsDir() {
			return fmt.Errorf("workspace_root is not a directory: %s", c.WorkspaceRoot)
		}
	}

	return nil
}
