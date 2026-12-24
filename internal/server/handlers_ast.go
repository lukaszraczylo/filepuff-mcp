// Package server implements the MCP server for file operations.
package server

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	json "github.com/goccy/go-json"

	"github.com/lukaszraczylo/mcp-filepuff/internal/cursor"
	"github.com/lukaszraczylo/mcp-filepuff/internal/parser"
	"github.com/lukaszraczylo/mcp-filepuff/internal/query"
	mcperrors "github.com/lukaszraczylo/mcp-filepuff/pkg/errors"
	"github.com/lukaszraczylo/mcp-filepuff/pkg/protocol"
	"github.com/mark3labs/mcp-go/mcp"
)

const (
	defaultASTMaxResults = 50
	maxASTMaxResults     = 1000
	// astCountCap bounds the match count kept while walking; larger totals print as "N+".
	astCountCap = 10000
)

// astQueryParams holds resolved parameters for an AST query invocation.
type astQueryParams struct {
	inFile      string
	cursorFP    string
	pattern     string
	language    string
	nameMatches string
	nameExact   string
	notInFile   string
	format      string
	queryHash   string
	kindIn      []string
	paths       []string
	maxResults  int
	offset      int
	hasCursor   bool
	verbose     bool
}

// astCandidate is a file selected for parsing.
type astCandidate struct {
	path  string
	stamp string
}

// astWalkResult is the outcome of an AST query walk.
type astWalkResult struct {
	fingerprint string
	warnings    []string
	window      []query.MatchResult
	total       int
	scanned     int
	failed      int
	capped      bool
}

// astQuery builds the engine query from the request parameters.
func (p *astQueryParams) astQuery() *query.ASTQuery {
	return &query.ASTQuery{
		Pattern:  p.pattern,
		Language: p.language,
		Filters: query.QueryFilters{
			NameMatches: p.nameMatches,
			NameExact:   p.nameExact,
			KindIn:      p.kindIn,
			InFile:      p.inFile,
			NotInFile:   p.notInFile,
		},
	}
}

// resolveASTQueryParams parses the request and resolves session-pref defaults.
// When the returned error result is non-nil, the caller should return it directly.
func (s *Server) resolveASTQueryParams(request mcp.CallToolRequest) (*astQueryParams, *mcp.CallToolResult) {
	pattern, err := request.RequireString("pattern")
	if err != nil {
		return nil, errorResult(mcperrors.NewInvalidQuery("pattern is required"))
	}
	language, err := request.RequireString("language")
	if err != nil {
		return nil, errorResult(mcperrors.NewInvalidQuery("language is required"))
	}

	p := &astQueryParams{
		pattern:     pattern,
		language:    language,
		nameMatches: request.GetString("name_matches", ""),
		nameExact:   request.GetString("name_exact", ""),
		inFile:      request.GetString("in_file", ""),
		notInFile:   request.GetString("not_in_file", ""),
		kindIn:      request.GetStringSlice("kind_in", nil),
		paths:       request.GetStringSlice("paths", nil),
		verbose:     request.GetBool("verbose", false),
	}

	sp := s.sessionPrefs.Load()
	var prefsMaxResults int
	var prefsFormat string
	if sp != nil {
		prefsMaxResults = sp.DefaultMaxResults
		prefsFormat = sp.ASTQueryFormat
	}
	p.maxResults = effectiveInt(request, "max_results", prefsMaxResults, defaultASTMaxResults)
	if p.maxResults < 1 {
		return nil, errorResult(mcperrors.NewInvalidQuery(fmt.Sprintf("max_results must be at least 1, got %d", p.maxResults)))
	}
	if p.maxResults > maxASTMaxResults {
		p.maxResults = maxASTMaxResults
	}

	p.format = request.GetString("format", "")
	if p.format == "" {
		if prefsFormat != "" {
			p.format = prefsFormat
		} else {
			// Default to compact (one line per match): far fewer tokens than
			// verbose (full code + captures) on multi-match queries. Callers can
			// opt into verbose per-call or via the default_format session pref.
			p.format = "compact"
		}
	}

	p.queryHash = astQueryHash(p)

	if cursorStr := request.GetString("cursor", ""); cursorStr != "" {
		off, hash, fp, decErr := cursor.DecodeWithFingerprint(cursorStr)
		if decErr != nil {
			return nil, mcp.NewToolResultError(fmt.Sprintf("invalid cursor: %s", decErr))
		}
		if hash != p.queryHash {
			return nil, mcp.NewToolResultError("cursor is for a different query, re-run without cursor")
		}
		p.offset = off
		p.cursorFP = fp
		p.hasCursor = true
	}

	return p, nil
}

// astQueryHash hashes every parameter that changes which matches a query returns.
func astQueryHash(p *astQueryParams) string {
	// Marshalling strings and string slices cannot fail.
	b, _ := json.Marshal(struct {
		Pattern     string   `json:"pattern"`
		Language    string   `json:"language"`
		NameMatches string   `json:"name_matches"`
		NameExact   string   `json:"name_exact"`
		InFile      string   `json:"in_file"`
		NotInFile   string   `json:"not_in_file"`
		KindIn      []string `json:"kind_in"`
		Paths       []string `json:"paths"`
	}{p.pattern, p.language, p.nameMatches, p.nameExact, p.inFile, p.notInFile, p.kindIn, p.paths})
	return cursor.HashParams(map[string]string{"params": string(b)})
}

// collectASTCandidates lists the files to parse in deterministic path order.
// Unusable search paths become warnings. It returns an error when no path is usable.
func (s *Server) collectASTCandidates(ctx context.Context, p *astQueryParams, exts []string) ([]astCandidate, []string, int, error) {
	var (
		files    []astCandidate
		warnings []string
		failed   int
		usable   int
	)
	for _, rawPath := range p.paths {
		searchPath := s.cfg.ResolvePath(rawPath)
		if !s.cfg.IsPathAllowed(searchPath) {
			warnings = append(warnings, fmt.Sprintf("path outside workspace root: %s", rawPath))
			continue
		}
		if _, err := os.Stat(searchPath); err != nil {
			warnings = append(warnings, fmt.Sprintf("path not found: %s", rawPath))
			continue
		}
		usable++

		walkErr := filepath.Walk(searchPath, func(path string, info os.FileInfo, err error) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
			}
			if err != nil {
				failed++
				return nil
			}
			if info.IsDir() {
				// Skip hidden and dependency dirs (third-party code that would
				// flood results), but never the walk root itself: the caller
				// explicitly targeted it, e.g. paths:["vendor/foo"].
				if path != searchPath && (strings.HasPrefix(info.Name(), ".") || isDependencyDir(info.Name())) {
					return filepath.SkipDir
				}
				return nil
			}
			if !hasAnySuffix(path, exts) {
				return nil
			}
			if info.Mode()&os.ModeSymlink != 0 {
				if !s.cfg.FollowSymlinks {
					return nil
				}
				// Walk reports the link itself; size and mtime come from the target.
				target, statErr := os.Stat(path)
				if statErr != nil || target.IsDir() {
					return nil
				}
				info = target
			}
			// Opening a FIFO or device for reading can block forever.
			if !info.Mode().IsRegular() {
				return nil
			}
			// IsPathAllowed resolves symlinks, so a link leaving the workspace is skipped.
			if !s.cfg.IsPathAllowed(path) {
				return nil
			}
			if info.Size() > s.cfg.MaxFileSize {
				return nil
			}
			files = append(files, astCandidate{
				path:  path,
				stamp: path + "|" + strconv.FormatInt(info.Size(), 10) + "|" + strconv.FormatInt(info.ModTime().UnixNano(), 10),
			})
			return nil
		})
		if walkErr != nil {
			if ctx.Err() != nil {
				return nil, nil, 0, ctx.Err()
			}
			s.logger.Warn("error walking path", "path", searchPath, "error", walkErr)
		}
	}
	if usable == 0 {
		return nil, nil, 0, fmt.Errorf("no searchable path: %s", strings.Join(warnings, "; "))
	}
	return files, warnings, failed, nil
}

// runASTQueryWalk walks the configured paths and returns the requested result
// window plus the total match count. Only the [offset, offset+max) window is
// kept in memory, and counting stops at astCountCap.
func (s *Server) runASTQueryWalk(ctx context.Context, p *astQueryParams, exts []string) (*astWalkResult, error) {
	astQuery := p.astQuery()

	files, warnings, failed, err := s.collectASTCandidates(ctx, p, exts)
	if err != nil {
		return nil, err
	}
	stamps := make([]string, len(files))
	for i, f := range files {
		stamps[i] = f.stamp
	}
	res := &astWalkResult{
		warnings:    warnings,
		failed:      failed,
		fingerprint: cursor.Fingerprint(stamps),
	}
	if p.hasCursor && p.cursorFP != res.fingerprint {
		return res, errResultsChanged
	}

	// A full walk is required on every page so the cursor's "remaining" count is
	// accurate. Parse results are LRU-cached, so re-walking is mostly file I/O.
	windowEnd := p.offset + p.maxResults
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		res.scanned++
		content, readErr := os.ReadFile(f.path)
		if readErr != nil {
			res.failed++
			continue
		}
		parsed, parseErr := s.parser.Parse(ctx, f.path, content)
		if parseErr != nil || parsed == nil || parsed.Tree == nil {
			res.failed++
			continue
		}
		// Matching on the display path keeps result paths and in_file globs relative to the workspace root.
		matches, matchErr := s.matcher.Match(ctx, astQuery, parsed.Tree, content, s.relPath(f.path))
		if matchErr != nil {
			// Validate ran before the walk, so a Match error is not specific to one file.
			return nil, fmt.Errorf("matching %s: %w", s.relPath(f.path), matchErr)
		}
		for _, m := range matches {
			if res.total >= p.offset && res.total < windowEnd {
				res.window = append(res.window, m)
			}
			res.total++
		}
		if res.total >= astCountCap {
			res.total = astCountCap
			res.capped = true
			break
		}
	}
	return res, nil
}

// errResultsChanged reports that the files behind a cursor differ from the first page.
var errResultsChanged = errors.New("results changed since the cursor was issued, re-run without cursor")

// isDependencyDir reports whether name is a well-known third-party dependency
// directory that ast_query skips by default. These hold vendored/installed code,
// not the caller's source, and parsing them wastes time and floods results with
// irrelevant matches. Target one explicitly via paths to query inside it.
func isDependencyDir(name string) bool {
	switch name {
	case "node_modules", "vendor", "bower_components":
		return true
	default:
		return false
	}
}

// hasAnySuffix reports whether path ends with any of the given suffixes.
func hasAnySuffix(path string, suffixes []string) bool {
	for _, ext := range suffixes {
		if strings.HasSuffix(path, ext) {
			return true
		}
	}
	return false
}

// buildASTCursorFooter computes the cursor footer line for truncated results.
// capped marks total as a lower bound.
func buildASTCursorFooter(total, offset, maxResults int, queryHash, fingerprint string, capped bool) string {
	if maxResults <= 0 || offset >= total || total-offset <= maxResults {
		return ""
	}
	remaining := strconv.Itoa(total - offset - maxResults)
	if capped {
		remaining += "+"
	}
	nextCursor := cursor.EncodeWithFingerprint(offset+maxResults, queryHash, fingerprint)
	return fmt.Sprintf("[cursor: %s, remaining: %s]", nextCursor, remaining)
}

// errorResult renders a structured error as an MCP error result with its code.
func errorResult(err *mcperrors.StructuredError) *mcp.CallToolResult {
	return mcp.NewToolResultError(err.UserMessage())
}

// astWalkErrorResult maps a failed walk to a timeout, a cancellation or the raw error.
func astWalkErrorResult(ctx context.Context, err error) *mcp.CallToolResult {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errorResult(mcperrors.NewQueryTimeout(ctx.Err()))
	}
	if ctx.Err() != nil {
		return mcp.NewToolResultError("request cancelled")
	}
	return mcp.NewToolResultError(err.Error())
}

// handleASTQuery handles the ast_query tool.
func (s *Server) handleASTQuery(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	// Acquire semaphore to limit concurrent queries (prevents CPU exhaustion)
	select {
	case s.querySem <- struct{}{}:
		defer func() { <-s.querySem }()
	case <-ctx.Done():
		return mcp.NewToolResultError("request cancelled"), nil
	}

	p, errResult := s.resolveASTQueryParams(request)
	if errResult != nil {
		return errResult, nil
	}

	if len(p.paths) == 0 {
		p.paths = []string{s.cfg.WorkspaceRoot}
	}

	lang := protocol.ParseLanguage(p.language)
	exts := languageToExtensions(p.language)
	// JSON and YAML parse without a tree-sitter tree, so there is nothing to match against.
	if len(exts) == 0 || lang == protocol.LangJSON || lang == protocol.LangYAML {
		return errorResult(mcperrors.NewParserNotFound(p.language)), nil
	}
	if _, err := query.ParsePattern(p.pattern); err != nil {
		return errorResult(mcperrors.NewQueryCompile(p.pattern, err)), nil
	}
	p.language = string(lang)

	astQuery := p.astQuery()
	if err := astQuery.Validate(); err != nil {
		return errorResult(mcperrors.NewInvalidQuery(fmt.Sprintf("invalid query: %s", err))), nil
	}

	res, err := s.runASTQueryWalk(ctx, p, exts)
	if err != nil {
		return astWalkErrorResult(ctx, err), nil
	}

	cursorFooter := buildASTCursorFooter(res.total, p.offset, p.maxResults, p.queryHash, res.fingerprint, res.capped)

	var sb strings.Builder
	for _, w := range res.warnings {
		fmt.Fprintf(&sb, "[warning: %s]\n", w)
	}
	if len(res.window) == 0 {
		// The formatter prints the notice itself when there are matches.
		if notice := s.matcher.PatternNotice(ctx, astQuery); notice != "" {
			sb.WriteString(notice)
			sb.WriteByte('\n')
		}
		fmt.Fprintf(&sb, "No matches found. [scanned %d files]\n", res.scanned)
	} else {
		sb.WriteString(query.FormatResultsWithCursor(res.window, p.maxResults, p.format, 0, p.verbose, ""))
		if cursorFooter != "" {
			sb.WriteString(cursorFooter)
			sb.WriteByte('\n')
		}
	}
	if res.failed > 0 {
		fmt.Fprintf(&sb, "[%d files failed]\n", res.failed)
	}
	return mcp.NewToolResultText(sb.String()), nil
}

// generateASTSummary generates a summary of symbols in the file.
func (s *Server) generateASTSummary(ctx context.Context, path string, content []byte) string {
	// Parse the file
	result, err := s.parser.Parse(ctx, path, content)
	if err != nil {
		return "" // Silently skip AST if parsing fails
	}

	// Extract symbols
	lang := protocol.DetectLanguage(path)
	symbols := parser.ExtractSymbols(result.Tree, content, lang, path)
	if len(symbols) == 0 {
		return ""
	}

	var sb strings.Builder

	fmt.Fprintf(&sb, "**%s** (%d lines, %s)\n\n", s.relPath(path), countLines(content), lang)
	sb.WriteString("Symbols:\n")

	for _, sym := range symbols {
		kindStr := symbolKindIcon(sym.Kind)
		fmt.Fprintf(&sb, "  %s %s  L%d\n", kindStr, sym.Name, sym.Location.Line)
	}

	return sb.String()
}

// relPath renders path relative to the workspace root for display, saving the
// tokens an absolute path would cost. Falls back to the original path when it
// can't be relativized (outside the root, or on error).
func (s *Server) relPath(path string) string {
	if absPath, err := filepath.Abs(path); err == nil {
		if rel, err := filepath.Rel(s.cfg.WorkspaceRoot, absPath); err == nil && !strings.HasPrefix(rel, "..") {
			return rel
		}
	}
	return path
}

// symbolKindIcon returns an icon/prefix for a symbol kind.
func symbolKindIcon(kind protocol.SymbolKind) string {
	switch kind {
	case protocol.SymbolFunction:
		return "func"
	case protocol.SymbolMethod:
		return "meth"
	case protocol.SymbolClass:
		return "class"
	case protocol.SymbolStruct:
		return "struct"
	case protocol.SymbolInterface:
		return "iface"
	case protocol.SymbolVariable:
		return "var"
	case protocol.SymbolConstant:
		return "const"
	case protocol.SymbolType:
		return "type"
	case protocol.SymbolField:
		return "field"
	case protocol.SymbolProperty:
		return "prop"
	case protocol.SymbolModule:
		return "mod"
	case protocol.SymbolPackage:
		return "pkg"
	case protocol.SymbolEnum:
		return "enum"
	case protocol.SymbolTrait:
		return "trait"
	default:
		return "sym"
	}
}

// languageToExtensions maps language names to file extensions.
func languageToExtensions(language string) []string {
	return protocol.LanguageExtensions(protocol.ParseLanguage(language))
}
