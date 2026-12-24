// Package search provides text search functionality using ripgrep.
package search

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	json "github.com/goccy/go-json"
	"github.com/lukaszraczylo/mcp-filepuff/internal/config"
	"github.com/lukaszraczylo/mcp-filepuff/internal/util"
	mcperrors "github.com/lukaszraczylo/mcp-filepuff/pkg/errors"
	"github.com/lukaszraczylo/mcp-filepuff/pkg/protocol"
)

const (
	// maxCollected bounds the matches kept in memory; ripgrep is killed once reached.
	maxCollected = 10000
	// maxLineBytes bounds one ripgrep JSON line (a match on a very long source line).
	maxLineBytes = 16 << 20
	// maxStderrBytes bounds the captured ripgrep stderr.
	maxStderrBytes = 64 << 10
	// maxTextBytes bounds the match and context text kept per line.
	maxTextBytes = 4096
	// maxWarningBytes bounds ripgrep stderr copied into a warning.
	maxWarningBytes = 500
	// pipeBufferBytes is the read buffer size for ripgrep output.
	pipeBufferBytes = 64 << 10
)

// Searcher provides text search functionality using ripgrep.
type Searcher struct {
	cfg    *config.Config
	logger *slog.Logger
	rgPath string
}

// Request represents a search request.
type Request struct {
	Pattern   string
	Paths     []string
	FileTypes []string
	// Globs are ripgrep --glob filters. A leading "!" excludes. Absolute paths and ".." are rejected.
	Globs          []string
	ContextLines   int
	MaxResults     int
	IgnoreCase     bool
	Regex          bool
	IncludeHidden  bool
	FollowSymlinks bool
}

// Result represents a single search result.
type Result struct {
	File      string            `json:"file"`
	MatchText string            `json:"match_text"`
	Language  protocol.Language `json:"language"`
	Context   ContextLines      `json:"context"`
	Line      int               `json:"line"`
	Column    int               `json:"column"`
}

// ContextLines holds lines before and after a match.
type ContextLines struct {
	Before []string `json:"before"`
	After  []string `json:"after"`
}

// SearchResults holds the complete search results.
type SearchResults struct {
	Results []Result `json:"results"`
	// Warnings lists non-fatal problems such as unreadable files or dropped paths.
	Warnings  []string `json:"warnings,omitempty"`
	Total     int      `json:"total"`
	Truncated bool     `json:"truncated"`
	capped    bool
}

// ripgrep JSON output types
type rgMessage struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

// rgText is ripgrep's text-or-bytes value; non-UTF-8 data arrives base64 in Bytes.
type rgText struct {
	Text  string `json:"text"`
	Bytes string `json:"bytes"`
}

func (t rgText) String() string {
	if t.Bytes == "" {
		return t.Text
	}
	raw, err := base64.StdEncoding.DecodeString(t.Bytes)
	if err != nil {
		return ""
	}
	return strings.ToValidUTF8(string(raw), "\uFFFD")
}

type rgMatch struct {
	Path       rgText `json:"path"`
	Lines      rgText `json:"lines"`
	Submatches []struct {
		Match rgText `json:"match"`
		Start int    `json:"start"`
		End   int    `json:"end"`
	} `json:"submatches"`
	LineNumber     int `json:"line_number"`
	AbsoluteOffset int `json:"absolute_offset"`
}

type rgContext struct {
	Path       rgText `json:"path"`
	Lines      rgText `json:"lines"`
	LineNumber int    `json:"line_number"`
}

type rgSummary struct {
	ElapsedTotal struct {
		Secs  int `json:"secs"`
		Nanos int `json:"nanos"`
	} `json:"elapsed_total"`
	Stats struct {
		Searches          int   `json:"searches"`
		SearchesWithMatch int   `json:"searches_with_match"`
		BytesSearched     int64 `json:"bytes_searched"`
		BytesPrinted      int64 `json:"bytes_printed"`
		MatchedLines      int   `json:"matched_lines"`
		Matches           int   `json:"matches"`
	} `json:"stats"`
}

// limitedBuffer keeps at most max bytes and silently drops the rest.
type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.buf.Len(); room > 0 {
		b.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// New creates a new Searcher instance.
func New(cfg *config.Config, logger *slog.Logger) (*Searcher, error) {
	// Detect ripgrep binary
	rgPath, err := exec.LookPath("rg")
	if err != nil {
		return nil, mcperrors.NewRipgrepNotFound()
	}

	return &Searcher{
		cfg:    cfg,
		logger: logger,
		rgPath: rgPath,
	}, nil
}

// Search executes a search and returns results sorted by file, line and column.
// ripgrep is stopped once maxCollected matches are read, so Total can be a lower bound.
func (s *Searcher) Search(ctx context.Context, req *Request) (*SearchResults, error) {
	if req.Pattern == "" {
		return nil, mcperrors.New(mcperrors.ErrInvalidPattern, "pattern cannot be empty").
			WithRemediation("Provide a non-empty search pattern")
	}

	if err := validateGlobs(req.Globs); err != nil {
		return nil, err
	}

	// Validate that at least one provided path is allowed
	if err := s.validatePaths(req.Paths); err != nil {
		return nil, err
	}
	_, dropped := s.splitPaths(req.Paths)

	// Build ripgrep command
	args := s.buildArgs(req)

	s.logger.Debug("executing ripgrep", "args", args)

	// timeoutCtx bounds the whole search. stopCtx also lets us kill rg once enough results are read.
	timeoutCtx, cancel := context.WithTimeout(ctx, s.cfg.SearchTimeout)
	defer cancel()
	stopCtx, stop := context.WithCancel(timeoutCtx)
	defer stop()

	cmd := exec.CommandContext(stopCtx, s.rgPath, args...) // #nosec G204 - rgPath is validated at initialization

	// Set working directory to workspace root
	cmd.Dir = s.cfg.WorkspaceRoot

	stderr := &limitedBuffer{max: maxStderrBytes}
	cmd.Stderr = stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, mcperrors.Wrap(mcperrors.ErrSearchFailed, "ripgrep search failed", err).
			WithContext("pattern", req.Pattern)
	}
	if err := cmd.Start(); err != nil {
		return nil, mcperrors.Wrap(mcperrors.ErrSearchFailed, "ripgrep search failed", err).
			WithContext("pattern", req.Pattern).
			WithRemediation("Ensure ripgrep is installed and executable")
	}

	results, parseErr := s.parseOutput(stdout, req.MaxResults)
	if results != nil && results.capped {
		stop()
	}
	waitErr := cmd.Wait()

	if errors.Is(timeoutCtx.Err(), context.DeadlineExceeded) {
		return nil, mcperrors.NewSearchTimeout(req.Pattern, s.cfg.SearchTimeout.String())
	}
	if parseErr != nil {
		return nil, parseErr
	}

	if len(dropped) > 0 {
		results.Warnings = append(results.Warnings,
			fmt.Sprintf("ignored paths outside the workspace root: %s", strings.Join(dropped, ", ")))
	}

	if waitErr != nil && !results.capped {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) && exitErr.ExitCode() == 1 {
			return results, nil // no matches
		}
		msg := strings.TrimSpace(stderr.buf.String())
		// Exit code 2 with matches means partial results, such as unreadable files.
		if len(results.Results) > 0 && exitErr != nil && exitErr.ExitCode() == 2 {
			results.Warnings = append(results.Warnings, "ripgrep reported errors: "+truncateWarning(msg))
			return results, nil
		}
		err := mcperrors.Wrap(mcperrors.ErrSearchFailed, "ripgrep search failed", waitErr).
			WithContext("pattern", req.Pattern)
		if msg != "" {
			return nil, err.WithContext("stderr", msg).
				WithRemediation("Check search pattern syntax and ensure files are readable")
		}
		return nil, err.WithRemediation("Check search pattern syntax and ensure ripgrep is functioning correctly")
	}
	if results.capped {
		results.Warnings = append(results.Warnings,
			fmt.Sprintf("search stopped after %d matches, so total is a lower bound and later pages can differ", maxCollected))
	}

	return results, nil
}

func truncateWarning(msg string) string {
	if len(msg) <= maxWarningBytes {
		return msg
	}
	return msg[:util.RuneBoundary(msg, maxWarningBytes)] + "..."
}

// validateGlobs rejects globs that could escape the workspace.
func validateGlobs(globs []string) error {
	for _, g := range globs {
		pat := strings.TrimPrefix(g, "!")
		if pat == "" {
			return mcperrors.New(mcperrors.ErrInvalidPattern, "glob cannot be empty").
				WithRemediation("Provide a non-empty glob such as *.go or !vendor/**")
		}
		if filepath.IsAbs(pat) || strings.HasPrefix(pat, "/") {
			return mcperrors.New(mcperrors.ErrInvalidPattern, "glob must not be an absolute path").
				WithContext("glob", g).
				WithRemediation("Use a relative glob such as src/**/*.go")
		}
		for _, seg := range strings.Split(filepath.ToSlash(pat), "/") {
			if seg == ".." {
				return mcperrors.New(mcperrors.ErrInvalidPattern, "glob must not contain '..'").
					WithContext("glob", g).
					WithRemediation("Use the paths parameter to select directories")
			}
		}
	}
	return nil
}

// buildArgs builds the ripgrep command arguments.
func (s *Searcher) buildArgs(req *Request) []string {
	// --no-config stops RIPGREP_CONFIG_PATH from changing flags we depend on.
	args := []string{"--json", "--no-config"}

	// Add context lines
	if req.ContextLines > 0 {
		args = append(args, fmt.Sprintf("--context=%d", req.ContextLines))
	}

	// File type filtering
	for _, ft := range req.FileTypes {
		args = append(args, "--type", ft)
	}

	// Case sensitivity
	if req.IgnoreCase {
		args = append(args, "--ignore-case")
	}

	// Fixed strings (non-regex)
	if !req.Regex {
		args = append(args, "--fixed-strings")
	}

	// Follow symlinks
	if req.FollowSymlinks || s.cfg.FollowSymlinks {
		args = append(args, "--follow")
	}

	if req.IncludeHidden {
		args = append(args, "--hidden")
	}

	for _, g := range req.Globs {
		args = append(args, "--glob="+g)
	}

	// Last glob wins in ripgrep, so the .git exclusion must follow user globs.
	args = append(args, "--glob=!.git/", "--glob=!**/.git/")

	// Respect .gitignore; --no-require-git applies it outside git repositories too.
	if s.cfg.RespectGitignore {
		args = append(args, "--no-require-git")
	} else {
		args = append(args, "--no-ignore")
	}

	// Add pattern
	args = append(args, "--", req.Pattern)

	// Add paths (default to current directory which is workspace root)
	if len(req.Paths) > 0 {
		kept, _ := s.splitPaths(req.Paths)
		args = append(args, kept...)
	} else {
		args = append(args, ".")
	}

	return args
}

// splitPaths resolves paths against the workspace root and separates the
// allowed absolute paths from the ones outside the workspace.
func (s *Searcher) splitPaths(paths []string) (kept, dropped []string) {
	for _, p := range paths {
		abs := s.cfg.ResolvePath(p)
		if s.cfg.IsPathAllowed(abs) && !hasGitComponent(s.displayPath(abs)) {
			kept = append(kept, abs)
		} else {
			dropped = append(dropped, p)
		}
	}
	return kept, dropped
}

// validatePaths checks that at least one caller-provided path is allowed.
// Returns an error if paths were provided but none passed IsPathAllowed.
func (s *Searcher) validatePaths(paths []string) error {
	if len(paths) == 0 {
		return nil // no explicit paths — will default to workspace root
	}
	if kept, _ := s.splitPaths(paths); len(kept) > 0 {
		return nil
	}
	return mcperrors.New(mcperrors.ErrPathNotAllowed, "all provided search paths are outside the workspace root").
		WithContext("paths", fmt.Sprintf("%v", paths)).
		WithRemediation("Provide paths within the workspace root")
}

// resultPathAllowed reports whether a ripgrep result path is within the
// workspace root. ripgrep runs with Dir=WorkspaceRoot and may emit relative
// paths, so a relative path is joined to the root before the check; IsPathAllowed
// then resolves symlinks, rejecting any path that --follow led outside the root.
func (s *Searcher) resultPathAllowed(p string) bool {
	return s.cfg.IsPathAllowed(s.cfg.ResolvePath(p))
}

// hasGitComponent reports whether any path element is .git, ignoring case for
// case-insensitive filesystems.
func hasGitComponent(p string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
		if strings.EqualFold(seg, ".git") {
			return true
		}
	}
	return false
}

// displayPath cleans a ripgrep path and makes it workspace-relative when it lies under the root.
func (s *Searcher) displayPath(p string) string {
	p = filepath.Clean(p)
	if !filepath.IsAbs(p) {
		return p
	}
	root, err := filepath.Abs(s.cfg.WorkspaceRoot)
	if err != nil {
		return p
	}
	rel, err := filepath.Rel(root, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return p
	}
	return rel
}

// readLine reads one line of any length. Lines over max bytes are discarded and reported as tooLong.
func readLine(r *bufio.Reader, max int) (line []byte, tooLong bool, err error) {
	for {
		chunk, rerr := r.ReadSlice('\n')
		if !tooLong {
			if len(line)+len(chunk) > max {
				tooLong = true
				line = nil
			} else {
				line = append(line, chunk...)
			}
		}
		if errors.Is(rerr, bufio.ErrBufferFull) {
			continue
		}
		return line, tooLong, rerr
	}
}

func capText(s string) string {
	if len(s) <= maxTextBytes {
		return s
	}
	return s[:util.RuneBoundary(s, maxTextBytes)]
}

// parseOutput reads ripgrep JSON output until EOF or maxCollected matches.
// Results are sorted by file, line and column before maxResults is applied.
func (s *Searcher) parseOutput(r io.Reader, maxResults int) (*SearchResults, error) {
	results := &SearchResults{
		Results: []Result{},
	}
	limit := max(maxCollected, maxResults)
	matches := 0
	skippedLong := 0

	// Track before-context lines linearly: accumulate context lines until the next match consumes them.
	var pendingBefore []string
	pendingFile := ""
	// lastKept is the index of the newest kept match, or -1 after a dropped match,
	// so after-context never attaches to a different result.
	lastKept := -1

	reader := bufio.NewReaderSize(r, pipeBufferBytes)
loop:
	for {
		line, tooLong, rerr := readLine(reader, maxLineBytes)
		if tooLong {
			skippedLong++
		}
		if len(bytes.TrimSpace(line)) > 0 {
			var msg rgMessage
			if err := json.Unmarshal(line, &msg); err != nil {
				s.logger.Debug("failed to parse ripgrep output line", "error", err)
			} else {
				switch msg.Type {
				case "match":
					var match rgMatch
					if err := json.Unmarshal(msg.Data, &match); err != nil {
						break
					}
					path := match.Path.String()
					matches++

					// Defense in depth: never surface a file outside the workspace root.
					// ripgrep with --follow can traverse a symlink whose target lives
					// outside the root; dropping those matches keeps search from
					// leaking external file content.
					if !s.resultPathAllowed(path) || hasGitComponent(s.displayPath(path)) {
						lastKept = -1
						break
					}

					if len(results.Results) >= limit {
						results.capped = true
						break loop
					}

					display := s.displayPath(path)
					result := Result{
						File:      display,
						Line:      match.LineNumber,
						MatchText: capText(strings.TrimRight(match.Lines.String(), "\n\r")),
						Language:  protocol.DetectLanguage(display),
					}

					// Add column from first submatch
					if len(match.Submatches) > 0 {
						result.Column = match.Submatches[0].Start + 1 // 1-indexed
					}

					// Attach pending before-context if it belongs to this file
					if pendingFile == path && len(pendingBefore) > 0 {
						result.Context.Before = pendingBefore
					}
					pendingBefore = nil
					pendingFile = ""

					results.Results = append(results.Results, result)
					lastKept = len(results.Results) - 1

				case "context":
					var ctx rgContext
					if err := json.Unmarshal(msg.Data, &ctx); err != nil {
						break
					}

					path := ctx.Path.String()
					lineText := capText(strings.TrimRight(ctx.Lines.String(), "\n\r"))

					if lastKept >= 0 {
						last := &results.Results[lastKept]
						if last.File == s.displayPath(path) && ctx.LineNumber > last.Line {
							last.Context.After = append(last.Context.After, lineText)
							break
						}
					}
					if pendingFile != path {
						pendingBefore = nil
						pendingFile = path
					}
					pendingBefore = append(pendingBefore, lineText)

				case "summary":
					var summary rgSummary
					if err := json.Unmarshal(msg.Data, &summary); err != nil {
						break
					}
					results.Total = summary.Stats.Matches
				}
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return nil, fmt.Errorf("error reading ripgrep output: %w", rerr)
		}
	}

	if skippedLong > 0 {
		results.Warnings = append(results.Warnings,
			fmt.Sprintf("skipped %d match lines longer than %d bytes", skippedLong, maxLineBytes))
	}
	results.Total = max(results.Total, matches)

	sort.SliceStable(results.Results, func(i, j int) bool {
		a, b := results.Results[i], results.Results[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Column < b.Column
	})

	if maxResults > 0 && len(results.Results) > maxResults {
		results.Results = results.Results[:maxResults]
		results.Truncated = true
	}
	if results.capped {
		results.Truncated = true
	}

	return results, nil
}

// FormatOptions controls how search results are rendered.
type FormatOptions struct {
	Cluster    bool   // coalesce consecutive matches into line-range blocks
	CursorLine string // if non-empty, appended as a footer line
	Verbose    bool   // if true, emit "Found N matches in M files:" preamble (opt-in)
}

// FormatResults formats search results for display (backward-compat wrapper).
func (s *Searcher) FormatResults(results *SearchResults) string {
	return s.FormatResultsWithOptions(results, FormatOptions{})
}

// FormatResultsWithOptions formats search results with configurable output.
// By default the "Found N matches in M files:" preamble is omitted; set opts.Verbose=true to restore it.
func (s *Searcher) FormatResultsWithOptions(results *SearchResults, opts FormatOptions) string {
	if len(results.Results) == 0 {
		return "No matches found."
	}

	var sb strings.Builder

	// Group results by file
	fileResults := make(map[string][]Result)
	var fileOrder []string
	for _, r := range results.Results {
		if _, exists := fileResults[r.File]; !exists {
			fileOrder = append(fileOrder, r.File)
		}
		fileResults[r.File] = append(fileResults[r.File], r)
	}

	// Write preamble only when Verbose is requested.
	if opts.Verbose {
		totalMatches := len(results.Results)
		fileCount := len(fileResults)
		fmt.Fprintf(&sb, "Found %d matches in %d files", totalMatches, fileCount)
		if results.Truncated {
			fmt.Fprintf(&sb, " (truncated, total: %d)", results.Total)
		}
		sb.WriteString(":\n\n")
	} else if results.Truncated && opts.CursorLine == "" {
		// When a cursor footer is present it already reports the remaining count,
		// so the prose truncation line would be redundant.
		fmt.Fprintf(&sb, "(truncated, showing subset of %d total matches)\n\n", results.Total)
	}

	// Write results grouped by file
	for _, file := range fileOrder {
		// Make path relative to workspace root if possible
		relPath := file
		if rel, err := filepath.Rel(s.cfg.WorkspaceRoot, s.cfg.ResolvePath(file)); err == nil && !strings.HasPrefix(rel, "..") {
			relPath = rel
		}

		fmt.Fprintf(&sb, "**%s**\n", relPath)

		if opts.Cluster {
			writeClusteredResults(&sb, fileResults[file])
		} else {
			writeVerboseResults(&sb, fileResults[file])
		}
		sb.WriteString("\n")
	}

	if opts.CursorLine != "" {
		sb.WriteString(opts.CursorLine)
		sb.WriteString("\n")
	}

	return sb.String()
}

// writeVerboseResults writes results in the standard verbose format.
func writeVerboseResults(sb *strings.Builder, results []Result) {
	for _, r := range results {
		// Write context before
		for _, ctx := range r.Context.Before {
			fmt.Fprintf(sb, "   │ %s\n", truncateLine(ctx, 200))
		}
		// Write match line
		fmt.Fprintf(sb, "L%d│ %s\n", r.Line, truncateLine(r.MatchText, 200))
		// Write context after
		for _, ctx := range r.Context.After {
			fmt.Fprintf(sb, "   │ %s\n", truncateLine(ctx, 200))
		}
	}
}

// writeClusteredResults coalesces consecutive or adjacent match lines into
// a single "L12-14│ <first-match-text>" entry. Context lines are dropped
// in cluster mode to maximise information density.
func writeClusteredResults(sb *strings.Builder, results []Result) {
	if len(results) == 0 {
		return
	}

	type clusterEntry struct {
		startLine int
		endLine   int
		firstText string
	}

	var clusters []clusterEntry
	cur := clusterEntry{
		startLine: results[0].Line,
		endLine:   results[0].Line,
		firstText: results[0].MatchText,
	}

	for _, r := range results[1:] {
		// Merge if adjacent (within 1 line gap)
		if r.Line <= cur.endLine+1 {
			if r.Line > cur.endLine {
				cur.endLine = r.Line
			}
		} else {
			clusters = append(clusters, cur)
			cur = clusterEntry{startLine: r.Line, endLine: r.Line, firstText: r.MatchText}
		}
	}
	clusters = append(clusters, cur)

	for _, c := range clusters {
		text := truncateLine(c.firstText, 200)
		if c.startLine == c.endLine {
			fmt.Fprintf(sb, "L%d│ %s\n", c.startLine, text)
		} else {
			fmt.Fprintf(sb, "L%d-%d│ %s\n", c.startLine, c.endLine, text)
		}
	}
}

// truncateLine truncates a line if it exceeds maxLen bytes, backing off to a
// rune boundary so a multibyte character is never split into invalid UTF-8.
func truncateLine(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:util.RuneBoundary(s, maxLen-3)] + "..."
}
