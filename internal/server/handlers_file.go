// Package server implements the MCP server for file operations.
package server

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	xxhash "github.com/cespare/xxhash/v2"
	"github.com/lukaszraczylo/mcp-filepuff/internal/cursor"
	"github.com/lukaszraczylo/mcp-filepuff/internal/parser"
	"github.com/lukaszraczylo/mcp-filepuff/internal/search"
	"github.com/lukaszraczylo/mcp-filepuff/pkg/errors"
	"github.com/lukaszraczylo/mcp-filepuff/pkg/fuzzy"
	"github.com/lukaszraczylo/mcp-filepuff/pkg/protocol"
	"github.com/mark3labs/mcp-go/mcp"
)

// Symbol-suggestion tuning for not-found symbol_name reads.
const (
	// maxSymbolSuggestionDistance is the max fuzzy edit distance for a suggestion.
	maxSymbolSuggestionDistance = 3
	// maxSymbolSuggestions caps how many "did you mean" names are listed.
	maxSymbolSuggestions = 3
)

// File-read limits.
const (
	// binarySniffBytes is how much of a file is scanned for NUL bytes.
	binarySniffBytes = 8192
	// maxBatchPaths caps the number of paths in one batch read.
	maxBatchPaths = 100
	// maxBatchBytes caps the total rendered output of one batch read.
	maxBatchBytes = 4 * 1024 * 1024
	// minEtagPrefix is the shortest previous_etag accepted.
	minEtagPrefix = 8
	// etagLen is the length of the short etag shown to clients.
	etagLen = 8
	// readResourceScheme is the URI prefix of read resources.
	readResourceScheme = "filepuff://read/"
)

// validStripFlags lists every accepted strip flag.
var validStripFlags = []parser.StripFlag{parser.StripImports, parser.StripLicense, parser.StripBlockComments}

// handleFileSearch handles the file_search tool.
func (s *Server) handleFileSearch(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	start := time.Now()
	defer func() {
		s.logger.Debug("file_search completed",
			"duration_ms", time.Since(start).Milliseconds(),
		)
	}()

	if s.searcher == nil {
		return mcp.NewToolResultError("ripgrep (rg) is not available. Please install it: https://github.com/BurntSushi/ripgrep#installation"), nil
	}

	pattern, err := request.RequireString("pattern")
	if err != nil {
		return mcp.NewToolResultError("pattern is required"), nil
	}

	paths := request.GetStringSlice("paths", nil)
	fileTypes := request.GetStringSlice("file_types", nil)
	globs := request.GetStringSlice("globs", nil)
	ignoreCase := request.GetBool("ignore_case", false)
	regex := request.GetBool("regex", true)
	contextLines := request.GetInt("context_lines", 0)

	// Consult session prefs for max_results and cluster when not explicitly supplied.
	prefs := s.sessionPrefs.Load()
	var prefsMaxResults int
	var prefsCluster *bool
	if prefs != nil {
		prefsMaxResults = prefs.DefaultMaxResults
		prefsCluster = prefs.DefaultCluster
	}
	// Default to the configured cap (not 0/unbounded) so a broad pattern can't
	// flood memory and the context window; an explicit max_results still wins,
	// and the cursor footer lets the caller page through the rest.
	maxResults := effectiveInt(request, "max_results", prefsMaxResults, s.cfg.MaxSearchResults)
	cluster := effectiveBool(request, "cluster", prefsCluster, false)

	cursorStr := request.GetString("cursor", "")

	includeHidden := request.GetBool("include_hidden", false)

	// Compute query hash for cursor validation.
	queryHash := cursor.HashParams(map[string]string{
		"pattern":        pattern,
		"paths":          strings.Join(paths, "\x00"),
		"file_types":     strings.Join(fileTypes, "\x00"),
		"globs":          strings.Join(globs, "\x00"),
		"ignore_case":    strconv.FormatBool(ignoreCase),
		"regex":          strconv.FormatBool(regex),
		"context_lines":  strconv.Itoa(contextLines),
		"include_hidden": strconv.FormatBool(includeHidden),
		"max_results":    strconv.Itoa(maxResults),
		"cluster":        strconv.FormatBool(cluster),
	})

	// Resolve cursor offset.
	offset := 0
	if cursorStr != "" {
		off, hash, decErr := cursor.Decode(cursorStr)
		if decErr != nil {
			return mcp.NewToolResultError(fmt.Sprintf("invalid cursor: %s", decErr)), nil
		}
		if hash != queryHash {
			return mcp.NewToolResultError("cursor is for a different query, re-run without cursor"), nil
		}
		offset = off
	}

	// When paginating with a cursor, fetch all results (no rg-level cap) so we
	// can apply the offset in-process. Without a cursor, let rg cap at maxResults.
	rgMaxResults := maxResults
	if offset > 0 {
		rgMaxResults = 0 // fetch all, apply cap after skipping
	}

	req := &search.Request{
		Pattern:       pattern,
		Paths:         paths,
		FileTypes:     fileTypes,
		Globs:         globs,
		IgnoreCase:    ignoreCase,
		Regex:         regex,
		ContextLines:  contextLines,
		MaxResults:    rgMaxResults,
		IncludeHidden: includeHidden,
	}

	results, err := s.searcher.Search(ctx, req)
	if err != nil {
		s.logger.Warn("search error", "error", err)
		return mcp.NewToolResultError(fmt.Sprintf("search error: %s", errors.SanitizeError(err))), nil
	}

	// Apply cursor offset.
	if offset > 0 && offset < len(results.Results) {
		results.Results = results.Results[offset:]
		results.Truncated = false // will re-evaluate below
	} else if offset > 0 {
		return mcp.NewToolResultText(fmt.Sprintf("cursor past end (%d results)", len(results.Results))), nil
	}

	// Apply in-process max_results cap and compute cursor footer.
	var cursorLine string
	switch {
	case maxResults > 0 && len(results.Results) > maxResults:
		// Cursor pages (offset>0) fetch all results, so cap here and emit a cursor.
		remaining := len(results.Results) - maxResults
		results.Results = results.Results[:maxResults]
		results.Truncated = true
		nextOffset := offset + maxResults
		nextCursor := cursor.Encode(nextOffset, queryHash)
		cursorLine = fmt.Sprintf("[cursor: %s, remaining: %d]", nextCursor, remaining)
	case offset == 0 && maxResults > 0 && results.Truncated:
		// First page: ripgrep capped us at exactly maxResults in parseOutput, but
		// more matches exist. Emit a cursor so the caller can page instead of being
		// told "truncated" with no way to continue. remaining derives from rg's
		// total match count (a submatch count — an upper-bound proxy for rows).
		nextCursor := cursor.Encode(maxResults, queryHash)
		remaining := max(results.Total-maxResults, 1)
		cursorLine = fmt.Sprintf("[cursor: %s, remaining: %d]", nextCursor, remaining)
	}

	s.logger.Info("search completed",
		"pattern", pattern,
		"results_count", len(results.Results),
		"truncated", results.Truncated,
	)

	verbose := request.GetBool("verbose", false)
	opts := search.FormatOptions{
		Cluster:    cluster,
		CursorLine: cursorLine,
		Verbose:    verbose,
	}
	var out strings.Builder
	for _, w := range results.Warnings {
		fmt.Fprintf(&out, "[warning: %s]\n", w)
	}
	out.WriteString(s.searcher.FormatResultsWithOptions(results, opts))
	output := out.String()
	return mcp.NewToolResultText(output), nil
}

// effectiveInt returns the per-call value if the key is explicitly present in the
// request arguments, otherwise falls back to sessionDefault (if > 0), then builtIn.
func effectiveInt(request mcp.CallToolRequest, key string, sessionDefault, builtIn int) int {
	if _, explicit := request.GetArguments()[key]; explicit {
		return request.GetInt(key, builtIn)
	}
	if sessionDefault > 0 {
		return sessionDefault
	}
	return builtIn
}

// effectiveBool returns the per-call value if the key is explicitly present in the
// request arguments, otherwise falls back to sessionDefault (if non-nil), then builtIn.
func effectiveBool(request mcp.CallToolRequest, key string, sessionDefault *bool, builtIn bool) bool {
	if _, explicit := request.GetArguments()[key]; explicit {
		return request.GetBool(key, builtIn)
	}
	if sessionDefault != nil {
		return *sessionDefault
	}
	return builtIn
}

// handleFileRead handles the file_read tool.
func (s *Server) handleFileRead(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	select {
	case s.readSem <- struct{}{}:
		defer func() { <-s.readSem }()
	case <-ctx.Done():
		return mcp.NewToolResultError("request cancelled"), nil
	}

	// Batch mode: paths[] takes precedence over path.
	// Batch reads are always inlined: mixing dedup and resource links is too
	// complex and the savings are unclear for multi-file calls.
	if paths := request.GetStringSlice("paths", nil); len(paths) > 0 {
		if len(paths) > maxBatchPaths {
			return mcp.NewToolResultError(fmt.Sprintf("too many paths (%d, max %d)", len(paths), maxBatchPaths)), nil
		}
		var output strings.Builder
		seenHash := make(map[string]string) // full content hash -> first path
		for i, p := range paths {
			if output.Len() >= maxBatchBytes {
				fmt.Fprintf(&output, "\n[batch output limit reached (%d bytes): %d paths not read]\n", maxBatchBytes, len(paths)-i)
				break
			}
			if i > 0 {
				output.WriteString("\n")
			}
			result, hash, err := s.readOneFile(ctx, request, p)
			if err != nil {
				fmt.Fprintf(&output, "--- %s ---\n[error: %s]\n", p, errors.SanitizeError(err))
				continue
			}
			if firstPath, seen := seenHash[hash]; seen {
				fmt.Fprintf(&output, "--- %s ---\n[duplicate of %s, etag: %s]\n", p, firstPath, extractEtag(result))
				continue
			}
			seenHash[hash] = p
			fmt.Fprintf(&output, "--- %s ---\n%s", p, result)
		}
		return mcp.NewToolResultText(output.String()), nil
	}

	path := request.GetString("path", "")
	if path == "" {
		return mcp.NewToolResultError("path or paths is required"), nil
	}

	result, _, err := s.readOneFile(ctx, request, path)
	if err != nil {
		return mcp.NewToolResultError(errors.SanitizeError(err)), nil
	}

	// Resource-link threshold check: for single-file reads, if the result
	// exceeds the configured threshold, return a ResourceLink instead of
	// inlining the content. The client can fetch the resource on demand.
	// Bypassed when:
	//   - force_inline=true
	//   - max_inline_bytes is set and result fits within it
	//   - threshold is 0 (disabled)
	//   - result is already small (skeleton/symbols_only/line-range paths
	//     produce small output; threshold is on result bytes, not file bytes)
	// Determine resource-link threshold: session pref overrides cfg, per-call overrides session.
	threshold := s.cfg.ResourceLinkThresholdBytes
	if sp := s.sessionPrefs.Load(); sp != nil && sp.ResourceLinkThreshold > 0 {
		threshold = sp.ResourceLinkThreshold
	}
	forceInline := request.GetBool("force_inline", false)
	maxInlineBytes := request.GetInt("max_inline_bytes", 0)
	if maxInlineBytes > 0 {
		threshold = maxInlineBytes
	}

	if !forceInline && threshold > 0 && len(result) > threshold {
		etag := extractEtag(result)
		uri := buildReadResourceURI(path, etag)
		lineCount := strings.Count(result, "\n")
		desc := fmt.Sprintf("etag=%s, size=%d bytes, lines=%d", etag, len(result), lineCount)
		mimeType := detectMIMEType(path)
		link := mcp.NewResourceLink(uri, path, desc, mimeType)
		return &mcp.CallToolResult{
			Content: []mcp.Content{link},
		}, nil
	}

	return mcp.NewToolResultText(result), nil
}

// buildReadResourceURI constructs the filepuff://read URI for a file + etag pair.
func buildReadResourceURI(path, etag string) string {
	uri := readResourceScheme + (&url.URL{Path: path}).EscapedPath()
	if etag == "" {
		return uri
	}
	return uri + "?" + url.Values{"etag": {etag}}.Encode()
}

// detectMIMEType returns a best-effort MIME type for the given file path.
func detectMIMEType(path string) string {
	ext := strings.ToLower(path)
	switch {
	case strings.HasSuffix(ext, ".go"):
		return "text/x-go"
	case strings.HasSuffix(ext, ".ts"), strings.HasSuffix(ext, ".tsx"):
		return "text/typescript"
	case strings.HasSuffix(ext, ".js"), strings.HasSuffix(ext, ".jsx"):
		return "text/javascript"
	case strings.HasSuffix(ext, ".py"):
		return "text/x-python"
	case strings.HasSuffix(ext, ".rs"):
		return "text/x-rust"
	case strings.HasSuffix(ext, ".md"):
		return "text/markdown"
	case strings.HasSuffix(ext, ".json"):
		return "application/json"
	case strings.HasSuffix(ext, ".yaml"), strings.HasSuffix(ext, ".yml"):
		return "text/yaml"
	case strings.HasSuffix(ext, ".toml"):
		return "text/toml"
	case strings.HasSuffix(ext, ".html"), strings.HasSuffix(ext, ".htm"):
		return "text/html"
	case strings.HasSuffix(ext, ".css"):
		return "text/css"
	case strings.HasSuffix(ext, ".sh"):
		return "text/x-sh"
	case strings.HasSuffix(ext, ".c"), strings.HasSuffix(ext, ".h"):
		return "text/x-c"
	case strings.HasSuffix(ext, ".cpp"), strings.HasSuffix(ext, ".cc"), strings.HasSuffix(ext, ".cxx"):
		return "text/x-c++"
	default:
		return "text/plain"
	}
}

// lineNumberOpts holds resolved line-numbering preferences for readOneFile.
type lineNumberOpts struct {
	noLineNumbers   bool
	compactLineNums bool
	lineInterval    int
}

// resolveLineNumberOpts resolves per-call vs session-pref line-number options.
func (s *Server) resolveLineNumberOpts(request mcp.CallToolRequest) lineNumberOpts {
	opts := lineNumberOpts{
		noLineNumbers: request.GetBool("no_line_numbers", false),
		lineInterval:  request.GetInt("line_number_interval", 1),
		// Compact prefix ("12│content") is the default — it drops the 4-wide
		// padding and trailing space of the legacy "  12│ " form, saving ~3
		// chars/line with no information loss. Pass compact_line_numbers=false
		// (or mode/line_numbers="full") to restore the padded alignment.
		compactLineNums: request.GetBool("compact_line_numbers", true),
	}

	// Apply session line_numbers pref when no explicit per-call override was supplied.
	if sp := s.sessionPrefs.Load(); sp != nil && sp.LineNumbers != "" {
		_, hasNoLN := request.GetArguments()["no_line_numbers"]
		_, hasCompact := request.GetArguments()["compact_line_numbers"]
		_, hasInterval := request.GetArguments()["line_number_interval"]
		if !hasNoLN && !hasCompact && !hasInterval {
			switch sp.LineNumbers {
			case "none":
				opts.noLineNumbers = true
				opts.compactLineNums = false
			case "compact":
				opts.noLineNumbers = false
				opts.compactLineNums = true
			case "full":
				opts.noLineNumbers = false
				opts.compactLineNums = false
			}
		}
	}

	if opts.lineInterval == 0 {
		opts.noLineNumbers = true
	}
	return opts
}

// applyStrip applies strip flags to the selected line range. It returns the
// rewritten lines, a parallel slice of original line numbers, and a footer.
func applyStrip(lines []string, lineStart, lineEnd int, stripFlags []parser.StripFlag, path string) (newLines []string, nums []int, footer string) {
	if len(stripFlags) == 0 {
		return lines, nil, ""
	}
	orig := lines[lineStart-1 : lineEnd]
	lang := protocol.DetectLanguage(path)
	stripped := parser.StripContent(strings.Join(orig, "\n"), stripFlags, lang)
	if len(stripped.Stripped) > 0 {
		names := make([]string, len(stripped.Stripped))
		for i, f := range stripped.Stripped {
			names[i] = string(f)
		}
		footer = "[stripped: " + strings.Join(names, ", ") + "]\n"
	}
	newLines = splitContentLines(stripped.Content)
	return newLines, alignLineNumbers(orig, newLines, lineStart), footer
}

// alignLineNumbers maps each stripped line to its original line number by
// greedy in-order matching. A rewritten line takes the previous number plus one.
func alignLineNumbers(orig, stripped []string, firstLine int) []int {
	nums := make([]int, len(stripped))
	j := 0
	prev := firstLine - 1
	for i, line := range stripped {
		found := -1
		for k := j; k < len(orig); k++ {
			if orig[k] == line {
				found = k
				break
			}
		}
		if found >= 0 {
			prev = firstLine + found
			j = found + 1
		} else {
			prev++
		}
		nums[i] = prev
	}
	return nums
}

// parseStripFlags validates the strip request values against validStripFlags.
func parseStripFlags(raw []string) ([]parser.StripFlag, error) {
	var flags []parser.StripFlag
	for _, sf := range raw {
		flag := parser.StripFlag(sf)
		if !slices.Contains(validStripFlags, flag) {
			valid := make([]string, len(validStripFlags))
			for i, v := range validStripFlags {
				valid[i] = string(v)
			}
			return nil, fmt.Errorf("unknown strip flag %q (valid: %s)", sf, strings.Join(valid, ", "))
		}
		flags = append(flags, flag)
	}
	return flags, nil
}

// etagMatches reports whether prev identifies the content with the given full hash.
func etagMatches(prev, fullHash string) bool {
	return len(prev) >= minEtagPrefix && strings.HasPrefix(fullHash, prev)
}

// hasNUL reports whether the start of content holds a NUL byte.
func hasNUL(content []byte) bool {
	return bytes.IndexByte(content[:min(len(content), binarySniffBytes)], 0) >= 0
}

// loadFileForRead performs workspace, stat, size, and read checks for a path.
func (s *Server) loadFileForRead(path string, allowBinary bool) ([]byte, error) {
	path = s.cfg.ResolvePath(path)
	if !s.cfg.IsPathAllowed(path) {
		return nil, fmt.Errorf("path is outside workspace root")
	}

	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("file not found: %s", path)
		}
		if os.IsPermission(err) {
			return nil, fmt.Errorf("permission denied: %s", path)
		}
		s.logger.Warn("file stat error", "path", path, "error", err)
		return nil, fmt.Errorf("error accessing file")
	}
	if !info.Mode().IsRegular() {
		kind := "not a regular file"
		if info.IsDir() {
			kind = "is a directory"
		}
		return nil, fmt.Errorf("%s: %s", kind, path)
	}
	if info.Size() > s.cfg.MaxFileSize {
		return nil, fmt.Errorf("file too large (%d bytes, max %d)", info.Size(), s.cfg.MaxFileSize)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		if os.IsPermission(err) {
			return nil, fmt.Errorf("permission denied: %s", path)
		}
		s.logger.Warn("file read error", "path", path, "error", err)
		return nil, fmt.Errorf("error reading file")
	}
	if !allowBinary && hasNUL(content) {
		return nil, fmt.Errorf("binary file: %s (use force_inline=true to read anyway)", path)
	}
	return content, nil
}

// readOneFile reads a single file applying all formatting options from the request.
// The second result is the full content hash, used for batch dedup.
func (s *Server) readOneFile(ctx context.Context, request mcp.CallToolRequest, path string) (string, string, error) {
	content, err := s.loadFileForRead(path, request.GetBool("force_inline", false))
	if err != nil {
		return "", "", err
	}

	// Feature 3: short etag — 8 hex chars (32-bit).
	// Accept previous_etag by prefix match so old 16-char etags keep working.
	fullHash := fmt.Sprintf("%016x", xxhash.Sum64(content))
	etag := fullHash[:etagLen]

	// Accept the 8-char etag or the old 16-char form.
	if prev := request.GetString("previous_etag", ""); etagMatches(prev, fullHash) {
		return fmt.Sprintf("[unchanged, etag: %s]\n", etag), fullHash, nil
	}

	// Parse request options
	includeAST := request.GetBool("include_ast", false)
	symbolsOnly := request.GetBool("symbols_only", false)
	symbolName := request.GetString("symbol_name", "")
	collapseBlank := request.GetBool("collapse_blank_lines", false)
	maxLines := request.GetInt("max_lines", 0)

	lnOpts := s.resolveLineNumberOpts(request)

	// Feature 1: mode flag — "full" (default) | "skeleton" | "symbols_only".
	// symbols_only mode is an alias for include_ast+symbols_only.
	mode := request.GetString("mode", "full")
	if mode == "symbols_only" {
		symbolsOnly = true
		includeAST = true
	}

	// Feature 2: strip — remove selected content classes before line-numbering.
	stripFlags, err := parseStripFlags(request.GetStringSlice("strip", nil))
	if err != nil {
		return "", "", err
	}

	if symbolsOnly && !includeAST {
		return "", "", fmt.Errorf("symbols_only requires include_ast=true")
	}

	lines := splitContentLines(string(content))
	lineStart := request.GetInt("line_start", 1)
	lineEnd := request.GetInt("line_end", len(lines))
	args := request.GetArguments()
	if _, ok := args["line_start"]; ok && lineStart < 1 {
		return "", "", fmt.Errorf("line_start must be >= 1 (got %d)", lineStart)
	}
	if _, ok := args["line_end"]; ok && lineEnd < 1 {
		return "", "", fmt.Errorf("line_end must be >= 1 (got %d)", lineEnd)
	}

	// Symbol-based line range: find the symbol and use its exact bounds.
	if symbolName != "" {
		symbolKind := protocol.SymbolKind(request.GetString("symbol_kind", ""))
		candidates := s.resolveSymbolCandidates(ctx, path, content, symbolName, symbolKind)
		switch len(candidates) {
		case 0:
			return "", "", fmt.Errorf("symbol %q not found in %s%s", symbolName, path, s.nearestSymbolSuggestion(ctx, path, content, symbolName))
		case 1:
			lineStart = candidates[0].StartLine
			lineEnd = candidates[0].EndLine
		default:
			// Ambiguous: returning the first match risks reading the wrong
			// symbol. List candidates so the caller can disambiguate.
			return "", "", fmt.Errorf("symbol %q is ambiguous in %s (%d matches): %s — disambiguate with symbol_kind, or read a specific one with line_start/line_end",
				symbolName, path, len(candidates), formatSymbolCandidates(candidates))
		}
	}

	if len(lines) > 0 {
		if lineStart > len(lines) {
			return "", "", fmt.Errorf("line_start %d is beyond end of file (%d lines)", lineStart, len(lines))
		}
		if lineStart > lineEnd {
			return "", "", fmt.Errorf("line_start %d is after line_end %d", lineStart, lineEnd)
		}
	}
	lineEnd = min(lineEnd, len(lines))

	var output strings.Builder

	// Feature 1: skeleton mode — replace function bodies with { ... }.
	if mode == "skeleton" {
		skText, _, skErr := parser.SkeletonFile(ctx, s.parser, path, content)
		if skErr != nil {
			s.logger.Warn("skeleton mode failed, falling back to full", "path", path, "error", skErr)
			fmt.Fprintf(&output, "[notice: skeleton unavailable (%s), showing full content]\n", errors.SanitizeError(skErr))
		} else {
			output.WriteString(skText)
			fmt.Fprintf(&output, "[etag: %s]\n", etag)
			return output.String(), fullHash, nil
		}
	}

	if includeAST {
		if summary := s.generateASTSummary(ctx, path, content); summary != "" {
			output.WriteString(summary)
			if !symbolsOnly {
				output.WriteString("\n---\n\n")
			}
		}
	}

	if symbolsOnly {
		fmt.Fprintf(&output, "[etag: %s]\n", etag)
		return output.String(), fullHash, nil
	}

	// Feature 2: apply strip AFTER line-range selection, BEFORE line numbering.
	lines, nums, strippedFooter := applyStrip(lines, lineStart, lineEnd, stripFlags, path)
	if nums != nil {
		lineStart, lineEnd = 1, len(lines)
	}

	writeLines(&output, lines, nums, lineStart, lineEnd, maxLines, lnOpts.noLineNumbers, lnOpts.lineInterval, collapseBlank, lnOpts.compactLineNums)

	if strippedFooter != "" {
		output.WriteString(strippedFooter)
	}
	fmt.Fprintf(&output, "[etag: %s]\n", etag)
	return output.String(), fullHash, nil
}

// resolveSymbolCandidates parses the AST and returns every symbol matching the
// name (and optional kind). Zero results means not found; more than one means an
// ambiguous lookup. Returns nil on parse failure (treated as not found).
func (s *Server) resolveSymbolCandidates(ctx context.Context, path string, content []byte, symbolName string, symbolKind protocol.SymbolKind) []parser.SymbolCandidate {
	result, err := s.parser.Parse(ctx, path, content)
	if err != nil {
		return nil
	}
	return parser.FindSymbolCandidates(result.Tree, content, path, symbolName, symbolKind)
}

// nearestSymbolSuggestion returns a " — did you mean: a, b, c?" hint listing the
// closest symbol names in the file to name, or "" if none are reasonably close.
// The re-parse is cheap: the tree is served from the parser cache.
func (s *Server) nearestSymbolSuggestion(ctx context.Context, path string, content []byte, name string) string {
	result, err := s.parser.Parse(ctx, path, content)
	if err != nil {
		return ""
	}
	syms := parser.ExtractSymbols(result.Tree, content, result.Language, path)
	if len(syms) == 0 {
		return ""
	}
	names := make([]string, 0, len(syms))
	seen := make(map[string]bool, len(syms))
	for _, sym := range syms {
		if !seen[sym.Name] {
			seen[sym.Name] = true
			names = append(names, sym.Name)
		}
	}
	matches := fuzzy.New(maxSymbolSuggestionDistance).Match(name, names)
	if len(matches) == 0 {
		return ""
	}
	top := matches
	if len(top) > maxSymbolSuggestions {
		top = top[:maxSymbolSuggestions]
	}
	suggestions := make([]string, len(top))
	for i, m := range top {
		suggestions[i] = m.Text
	}
	return " — did you mean: " + strings.Join(suggestions, ", ") + "?"
}

// formatSymbolCandidates renders ambiguous symbol matches as a compact,
// comma-separated list, e.g. "method_declaration L10-24, method_declaration L42-58".
func formatSymbolCandidates(candidates []parser.SymbolCandidate) string {
	parts := make([]string, len(candidates))
	for i, c := range candidates {
		parts[i] = fmt.Sprintf("%s L%d-%d", c.NodeType, c.StartLine, c.EndLine)
	}
	return strings.Join(parts, ", ")
}

// writeLines writes the selected line range into output, applying all formatting options.
// nums, when non-nil, gives the displayed number of each line.
// compactLineNums=true emits "12│" instead of "  12│ " (no padding, no trailing space).
func writeLines(output *strings.Builder, lines []string, nums []int, lineStart, lineEnd, maxLines int, noLineNumbers bool, lineInterval int, collapseBlank bool, compactLineNums bool) {
	effectiveEnd := lineEnd
	truncatedCount := 0
	if maxLines > 0 && (lineEnd-lineStart+1) > maxLines {
		effectiveEnd = lineStart + maxLines - 1
		truncatedCount = lineEnd - effectiveEnd
	}

	prevBlank := false
	for i := lineStart - 1; i < effectiveEnd && i < len(lines); i++ {
		line := lines[i]
		isBlank := strings.TrimSpace(line) == ""
		if collapseBlank && isBlank && prevBlank {
			continue
		}
		prevBlank = isBlank

		lineNum := i + 1
		if nums != nil {
			lineNum = nums[i]
		}
		switch {
		case noLineNumbers:
			output.WriteString(line + "\n")
		case compactLineNums:
			// Feature 4: compact prefix — "12│content"
			if lineInterval <= 1 || lineNum%lineInterval == 0 || i == lineStart-1 || i == effectiveEnd-1 {
				fmt.Fprintf(output, "%d│%s\n", lineNum, line)
			} else {
				fmt.Fprintf(output, "│%s\n", line)
			}
		case lineInterval <= 1 || lineNum%lineInterval == 0 || i == lineStart-1 || i == effectiveEnd-1:
			fmt.Fprintf(output, "%4d│ %s\n", lineNum, line)
		default:
			fmt.Fprintf(output, "    │ %s\n", line)
		}
	}

	if truncatedCount > 0 {
		fmt.Fprintf(output, "\n[... %d more lines omitted. Use line_start/line_end or increase max_lines to see more]\n", truncatedCount)
	}
}

// extractEtag extracts the etag value from a readOneFile result string.
// Returns empty string if not found.
func extractEtag(result string) string {
	// Look for "[etag: XXXXXXXX]" at end of result.
	const prefix = "[etag: "
	idx := strings.LastIndex(result, prefix)
	if idx < 0 {
		return ""
	}
	rest := result[idx+len(prefix):]
	close := strings.Index(rest, "]")
	if close < 0 {
		return ""
	}
	return rest[:close]
}

// countLines returns the number of source lines in content. Unlike
// len(splitLines(...)), it does not over-count newline-terminated files
// (a trailing "\n" does not introduce a phantom final line) and avoids
// materializing the line slice.
func countLines(content []byte) int {
	if len(content) == 0 {
		return 0
	}
	n := bytes.Count(content, []byte{'\n'})
	if content[len(content)-1] != '\n' {
		n++
	}
	return n
}

// splitLines splits s on "\n". A trailing newline yields a final empty element.
func splitLines(s string) []string {
	return strings.Split(s, "\n")
}

// splitContentLines splits file content into display lines: no phantom line
// after a trailing newline, no empty line for empty content, and no "\r".
func splitContentLines(s string) []string {
	if s == "" {
		return nil
	}
	lines := splitLines(strings.TrimSuffix(s, "\n"))
	for i, l := range lines {
		lines[i] = strings.TrimSuffix(l, "\r")
	}
	return lines
}
