// Package config provides configuration management for the MCP file operations server.
package config

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	json "github.com/goccy/go-json"
	ferrors "github.com/lukaszraczylo/mcp-filepuff/pkg/errors"
	"github.com/lukaszraczylo/mcp-filepuff/pkg/protocol"
)

// Config holds all configuration options for the MCP server.
type Config struct {
	Formatters                 map[string]string `json:"-"`
	WorkspaceRoot              string            `json:"workspace_root"`
	FormatterTimeout           time.Duration     `json:"-"`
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
	DefaultFormatterTimeout           = 5 * time.Second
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
		FormatterTimeout:           DefaultFormatterTimeout,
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
		if err := applyFileConfig(cfg, data); err != nil {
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

	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// applyFileConfig merges the workspace config file into cfg. The file is untrusted,
// so it can switch the security flags off but never on.
func applyFileConfig(cfg *Config, data []byte) error {
	allowWorktrees, followSymlinks := cfg.AllowWorktrees, cfg.FollowSymlinks
	if err := json.Unmarshal(data, cfg); err != nil {
		return err
	}
	// Formatters run commands, so only the trusted environment can set them.
	var keys map[string]json.RawMessage
	if json.Unmarshal(data, &keys) == nil {
		if _, ok := keys["formatters"]; ok {
			slog.Warn("ignoring formatters in .mcp-filepuff.json: it is untrusted, use MCP_FORMATTERS")
		}
	}
	cfg.AllowWorktrees = cfg.AllowWorktrees && allowWorktrees
	cfg.FollowSymlinks = cfg.FollowSymlinks && followSymlinks
	return nil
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

	if v := os.Getenv("MCP_FORMATTER_TIMEOUT"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			c.FormatterTimeout = d
		}
	}

	if v := os.Getenv("MCP_FORMATTERS"); v != "" {
		c.Formatters = parseFormatters(v)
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

// parseFormatters decodes MCP_FORMATTERS, a JSON object of language name to
// command line. Bad input is logged and skipped so startup never fails.
func parseFormatters(raw string) map[string]string {
	formatters := make(map[string]string)
	var entries map[string]string
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		slog.Warn("ignoring MCP_FORMATTERS: invalid JSON object", "error", err)
		return formatters
	}
	for name, command := range entries {
		lang := protocol.ParseLanguage(name)
		if lang == protocol.LangUnknown {
			slog.Warn("ignoring MCP_FORMATTERS entry: unknown language", "language", name)
			continue
		}
		if strings.TrimSpace(command) == "" {
			slog.Warn("ignoring MCP_FORMATTERS entry: empty command", "language", name)
			continue
		}
		formatters[string(lang)] = command
	}
	return formatters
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
	if !strings.HasPrefix(rel, "..") || withinDir(absRoot, absPath) {
		return true
	}

	// Outside the workspace root. With worktree awareness on, allow the path when it
	// lies in the repository's main working tree or one of its listed linked worktrees.
	if c.AllowWorktrees {
		return allowedAsWorktree(absRoot, absPath)
	}
	return false
}

// withinDir reports whether path is dir or lies inside it. After the string
// comparison fails it compares by file identity, so a case-insensitive filesystem
// accepts a path spelled with different case.
func withinDir(dir, path string) bool {
	if rel, err := filepath.Rel(dir, path); err == nil && !strings.HasPrefix(rel, "..") {
		return true
	}
	dirInfo, err := os.Stat(dir)
	if err != nil {
		return false
	}
	for p := path; ; {
		if info, err := os.Stat(p); err == nil && os.SameFile(dirInfo, info) {
			return true
		}
		parent := filepath.Dir(p)
		if parent == p {
			return false
		}
		p = parent
	}
}

// allowedAsWorktree reports whether absPath lies in the main working tree or a
// linked worktree of the repository whose top level is absRoot. A workspace that is
// only a subdirectory of a repository gains nothing.
func allowedAsWorktree(absRoot, absPath string) bool {
	repo, ok := findRepo(absRoot)
	if !ok || !sameDir(repo.top, absRoot) {
		return false
	}
	// A git dir the workspace holds must not name a common dir outside it.
	if withinDir(absRoot, repo.gitDir) && !withinDir(absRoot, repo.common) {
		return false
	}
	for _, tree := range worktreeRoots(repo.common) {
		if withinDir(tree, absPath) {
			return true
		}
	}
	return false
}

func sameDir(a, b string) bool {
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}

// repoInfo describes the repository that owns a directory.
type repoInfo struct {
	top    string // directory holding .git
	gitDir string // per-worktree git directory
	common string // git common directory
}

// findRepo walks up from startDir to the first .git entry and validates it. A .git
// file is accepted only when its git directory points back at it and sits under
// <common>/worktrees/, so a forged file cannot name an arbitrary repository.
func findRepo(startDir string) (repoInfo, bool) {
	for dir := startDir; ; {
		gitPath := filepath.Join(dir, ".git")
		if info, err := os.Stat(gitPath); err == nil {
			if info.IsDir() {
				g := resolveDir(gitPath)
				return repoInfo{top: dir, gitDir: g, common: g}, true
			}
			return repoFromGitFile(gitPath, dir)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return repoInfo{}, false
		}
		dir = parent
	}
}

func repoFromGitFile(gitFile, worktreeDir string) (repoInfo, bool) {
	gitDir, ok := readGitdirPath(gitFile, worktreeDir, "gitdir:")
	if !ok {
		return repoInfo{}, false
	}
	if !pointsBack(gitDir, gitFile) {
		return repoInfo{}, false
	}
	cd, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err != nil {
		return repoInfo{}, false
	}
	common := strings.TrimSpace(string(cd))
	if !filepath.IsAbs(common) {
		common = filepath.Join(gitDir, common)
	}
	common = resolveDir(common)
	gitDir = resolveDir(gitDir)
	wtParent := filepath.Dir(gitDir)
	if filepath.Base(wtParent) != "worktrees" || filepath.Dir(wtParent) != common {
		return repoInfo{}, false
	}
	return repoInfo{top: worktreeDir, gitDir: gitDir, common: common}, true
}

// readGitdirPath reads file, strips prefix (when non-empty) and returns the path it
// holds, made absolute against base.
func readGitdirPath(file, base, prefix string) (string, bool) {
	data, err := os.ReadFile(file)
	if err != nil {
		return "", false
	}
	val := strings.TrimSpace(string(data))
	if prefix != "" {
		var found bool
		if val, found = strings.CutPrefix(val, prefix); !found {
			return "", false
		}
		val = strings.TrimSpace(val)
	}
	if val == "" {
		return "", false
	}
	if !filepath.IsAbs(val) {
		val = filepath.Join(base, val)
	}
	return val, true
}

// pointsBack reports whether <gitDir>/gitdir names the .git file gitFile.
func pointsBack(gitDir, gitFile string) bool {
	ref, ok := readGitdirPath(filepath.Join(gitDir, "gitdir"), gitDir, "")
	if !ok {
		return false
	}
	refInfo, err := os.Stat(ref)
	if err != nil {
		return false
	}
	fileInfo, err := os.Stat(gitFile)
	return err == nil && os.SameFile(refInfo, fileInfo)
}

// worktreeRoots lists the working trees of the repository: the main tree (when the
// common dir is a .git directory) and each linked worktree that points back at its
// entry under <common>/worktrees/.
func worktreeRoots(common string) []string {
	var roots []string
	if filepath.Base(common) == ".git" {
		roots = append(roots, filepath.Dir(common))
	}
	entries, err := os.ReadDir(filepath.Join(common, "worktrees"))
	if err != nil {
		return roots
	}
	for _, e := range entries {
		entryDir := filepath.Join(common, "worktrees", e.Name())
		gitFile, ok := readGitdirPath(filepath.Join(entryDir, "gitdir"), entryDir, "")
		if !ok {
			continue
		}
		// The worktree's own .git file must name this entry, or the entry is forged.
		wtDir := filepath.Dir(gitFile)
		got, ok := readGitdirPath(gitFile, wtDir, "gitdir:")
		if !ok || !sameDir(got, entryDir) {
			continue
		}
		roots = append(roots, resolveDir(wtDir))
	}
	return roots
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
	if c.MaxFileSize <= 0 {
		return ferrors.NewInvalidConfig(fmt.Sprintf("max_file_size must be positive, got %d", c.MaxFileSize))
	}
	if c.MaxParseSize <= 0 {
		return ferrors.NewInvalidConfig(fmt.Sprintf("max_parse_size must be positive, got %d", c.MaxParseSize))
	}
	if c.LSPTimeout <= 0 {
		return ferrors.NewInvalidConfig(fmt.Sprintf("lsp_timeout must be positive, got %v", c.LSPTimeout))
	}
	if c.WorkspaceRoot != "" {
		info, err := os.Stat(c.WorkspaceRoot)
		if err != nil {
			if os.IsNotExist(err) {
				return ferrors.NewInvalidConfig(fmt.Sprintf("workspace_root does not exist: %s", c.WorkspaceRoot))
			}
			return ferrors.Wrap(ferrors.ErrInvalidConfig, "cannot access workspace_root", err)
		}
		if !info.IsDir() {
			return ferrors.NewInvalidConfig(fmt.Sprintf("workspace_root is not a directory: %s", c.WorkspaceRoot))
		}
	}
	return nil
}
