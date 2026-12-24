// Package server implements the MCP server for file operations.
package server

import (
	"context"
	stderrors "errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/lukaszraczylo/mcp-filepuff/internal/lsp"
	"github.com/lukaszraczylo/mcp-filepuff/internal/parser"
	"github.com/lukaszraczylo/mcp-filepuff/pkg/errors"
	"github.com/lukaszraczylo/mcp-filepuff/pkg/protocol"
	"github.com/mark3labs/mcp-go/mcp"
)

// lspActions lists every valid lsp_query action.
var lspActions = []string{"hover", "definition", "references", "rename", "diagnostics"}

const lspActionList = "hover | definition | references | rename | diagnostics"

// maxRenameTextRunes bounds the replacement text shown per rename edit.
const maxRenameTextRunes = 80

// handleLSPQuery is the unified dispatcher for all LSP operations.
// action must be one of lspActions.
func (s *Server) handleLSPQuery(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	if s.lspManager == nil {
		return mcp.NewToolResultError("LSP is disabled (enable_lsp is false)"), nil
	}

	action, err := request.RequireString("action")
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("action is required (%s)", lspActionList)), nil
	}
	if !slices.Contains(lspActions, action) {
		return mcp.NewToolResultError(fmt.Sprintf("unknown action %q: must be %s", action, lspActionList)), nil
	}

	file, err := request.RequireString("file")
	if err != nil {
		return mcp.NewToolResultError("file is required"), nil
	}

	file = s.cfg.ResolvePath(file)
	if !s.cfg.IsPathAllowed(file) {
		return mcp.NewToolResultError("file is outside workspace root"), nil
	}

	args := request.GetArguments()
	for _, name := range []string{"include_declaration", "compact"} {
		if _, ok := args[name]; ok && action != "references" {
			return mcp.NewToolResultError(fmt.Sprintf("%s is only valid for action=references", name)), nil
		}
	}
	if _, ok := args["new_name"]; ok && action != "rename" {
		return mcp.NewToolResultError("new_name is only valid for action=rename"), nil
	}
	verbose := request.GetBool("verbose", false)

	if action == "diagnostics" {
		for _, name := range []string{"line", "column", "symbol_name", "symbol_kind"} {
			if _, ok := args[name]; ok {
				return mcp.NewToolResultError(fmt.Sprintf("%s is not valid for action=diagnostics", name)), nil
			}
		}
		return s.lspDiagnostics(ctx, file, verbose)
	}

	newName := request.GetString("new_name", "")
	if action == "rename" && newName == "" {
		return mcp.NewToolResultError("new_name is required for action=rename"), nil
	}

	// Position can be given directly (line+column) or resolved from a symbol name.
	var line, col int
	if symbolName := request.GetString("symbol_name", ""); symbolName != "" {
		if request.GetInt("line", 0) != 0 || request.GetInt("column", 0) != 0 {
			return mcp.NewToolResultError("symbol_name cannot be combined with line/column: pass one or the other"), nil
		}
		symbolKind := protocol.SymbolKind(request.GetString("symbol_kind", ""))
		resolvedLine, resolvedCol, errResult := s.resolveLSPSymbolPosition(ctx, file, symbolName, symbolKind)
		if errResult != nil {
			return errResult, nil
		}
		line, col = resolvedLine, resolvedCol
	} else {
		line = request.GetInt("line", 0)
		if line <= 0 {
			return mcp.NewToolResultError("line must be positive (or provide symbol_name)"), nil
		}
		col = request.GetInt("column", 0)
		if col <= 0 {
			return mcp.NewToolResultError("column must be positive (or provide symbol_name)"), nil
		}
	}

	switch action {
	case "hover":
		return s.lspHover(ctx, file, line, col, verbose)
	case "definition":
		return s.lspDefinition(ctx, file, line, col, verbose)
	case "rename":
		return s.lspRename(ctx, file, line, col, newName)
	default:
		includeDecl := request.GetBool("include_declaration", true)
		// compact: explicit call-time > session compact_refs pref > true.
		// Compact (one line per file) is the default — it preserves every
		// line:col pair while cutting ~one line per reference for the LLM consumer.
		var prefsCompact *bool
		if sp := s.sessionPrefs.Load(); sp != nil {
			prefsCompact = sp.CompactRefs
		}
		compact := effectiveBool(request, "compact", prefsCompact, true)
		return s.lspReferences(ctx, file, line, col, includeDecl, compact, verbose)
	}
}

// lspErrorResult names the cause of a failed LSP call, including timeouts.
func lspErrorResult(op string, err error) *mcp.CallToolResult {
	if stderrors.Is(err, context.DeadlineExceeded) {
		return mcp.NewToolResultError(fmt.Sprintf("%s timed out waiting for the language server: %s", op, errors.SanitizeError(err)))
	}
	return mcp.NewToolResultError(fmt.Sprintf("%s failed: %s", op, errors.SanitizeError(err)))
}

// fileLines holds file contents by path for column conversion.
type fileLines struct {
	s     *Server
	files map[string][]string
}

func (s *Server) newFileLines() *fileLines {
	return &fileLines{s: s, files: make(map[string][]string)}
}

// line returns the 1-indexed line of an allowed, readable file.
func (f *fileLines) line(file string, n int) (string, bool) {
	file = f.s.cfg.ResolvePath(file)
	lines, ok := f.files[file]
	if !ok {
		if f.s.cfg.IsPathAllowed(file) {
			if content, err := os.ReadFile(file); err == nil {
				lines = splitLines(string(content))
			}
		}
		f.files[file] = lines
	}
	if n < 1 || n > len(lines) {
		return "", false
	}
	return lines[n-1], true
}

// toUTF16 converts a 1-indexed byte column to the UTF-16 column LSP expects.
func (f *fileLines) toUTF16(file string, line, col int) int {
	if text, ok := f.line(file, line); ok {
		return lsp.ByteColToUTF16(text, col)
	}
	return col
}

// toByteCol converts a 0-indexed UTF-16 character offset to a 0-indexed byte offset.
func (f *fileLines) toByteCol(file string, line0, char0 int) int {
	if text, ok := f.line(file, line0+1); ok {
		return lsp.UTF16ToByteCol(text, char0+1) - 1
	}
	return char0
}

// byteColumns returns locations with start columns converted to byte offsets.
func (f *fileLines) byteColumns(locs []lsp.Location) []lsp.Location {
	if locs == nil {
		return nil
	}
	out := make([]lsp.Location, len(locs))
	for i, loc := range locs {
		path := lsp.URIToFile(loc.URI)
		loc.Range.Start.Character = f.toByteCol(path, loc.Range.Start.Line, loc.Range.Start.Character)
		loc.Range.End.Character = f.toByteCol(path, loc.Range.End.Line, loc.Range.End.Character)
		out[i] = loc
	}
	return out
}

// resolveLSPSymbolPosition resolves a symbol name to the 1-indexed line:column of
// its name identifier, for use as an LSP position. Returns an error result when the
// file can't be read/parsed, the symbol is not found (with a "did you mean" hint),
// or the name is ambiguous (listing candidates).
func (s *Server) resolveLSPSymbolPosition(ctx context.Context, file, symbolName string, symbolKind protocol.SymbolKind) (line, col int, errResult *mcp.CallToolResult) {
	content, err := os.ReadFile(file)
	if err != nil {
		return 0, 0, mcp.NewToolResultError(fmt.Sprintf("failed to read file: %s", errors.SanitizeError(err)))
	}
	result, err := s.parser.Parse(ctx, file, content)
	if err != nil {
		return 0, 0, mcp.NewToolResultError(fmt.Sprintf("failed to parse file: %s", errors.SanitizeError(err)))
	}
	candidates := parser.FindSymbolCandidates(result.Tree, content, file, symbolName, symbolKind)
	switch len(candidates) {
	case 0:
		return 0, 0, mcp.NewToolResultError(fmt.Sprintf("symbol %q not found in %s%s", symbolName, file, s.nearestSymbolSuggestion(ctx, file, content, symbolName)))
	case 1:
		return candidates[0].NameLine, candidates[0].NameColumn, nil
	default:
		return 0, 0, mcp.NewToolResultError(fmt.Sprintf("symbol %q is ambiguous in %s (%d matches): %s — disambiguate with symbol_kind, or pass line+column",
			symbolName, file, len(candidates), formatSymbolCandidates(candidates)))
	}
}

// lspHover performs hover (symbol info) for the given position.
func (s *Server) lspHover(ctx context.Context, file string, line, col int, verbose bool) (*mcp.CallToolResult, error) {
	hover, err := s.lspManager.Hover(ctx, file, line, s.newFileLines().toUTF16(file, line, col))
	if err != nil {
		// Only a missing server degrades to the AST view. A crash or timeout
		// must surface so the caller does not mistake a guess for LSP output.
		if errors.GetCode(err) == errors.ErrLSPServerNotFound {
			return s.handleSymbolAtFallback(ctx, file, line, col, verbose)
		}
		return lspErrorResult("hover", err), nil
	}

	if hover == nil {
		return mcp.NewToolResultText("No hover information: the language server returned no result at this position."), nil
	}
	if strings.TrimSpace(hover.Contents.Value) == "" {
		return mcp.NewToolResultText("The language server returned an empty hover at this position."), nil
	}

	var output strings.Builder
	if verbose {
		output.WriteString("**Symbol Information**\n\n")
	}
	output.WriteString(hover.Contents.Value)

	return mcp.NewToolResultText(output.String()), nil
}

// handleSymbolAtFallback provides AST-based symbol info when LSP is unavailable.
func (s *Server) handleSymbolAtFallback(ctx context.Context, file string, line, col int, verbose bool) (*mcp.CallToolResult, error) {
	content, err := os.ReadFile(file)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to read file: %s", errors.SanitizeError(err))), nil
	}

	result, err := s.parser.Parse(ctx, file, content)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("failed to parse file: %s", errors.SanitizeError(err))), nil
	}

	node := parser.FindNodeAtPosition(result.Tree, line, col)
	if node == nil {
		return mcp.NewToolResultText("No symbol at this position."), nil
	}

	var output strings.Builder
	if verbose {
		output.WriteString("**Symbol Information** (AST fallback — LSP unavailable)\n\n")
	} else {
		// Always signal the degraded result so the model knows this is an AST
		// guess, not real LSP type info, and can decide whether to retry.
		output.WriteString("[AST fallback — LSP unavailable]\n")
	}
	fmt.Fprintf(&output, "Node type: `%s`\n", node.Type())
	fmt.Fprintf(&output, "Text: `%s`\n", parser.GetNodeText(node, content))

	return mcp.NewToolResultText(output.String()), nil
}

// lspDefinition finds the definition of the symbol at the given position.
func (s *Server) lspDefinition(ctx context.Context, file string, line, col int, verbose bool) (*mcp.CallToolResult, error) {
	cols := s.newFileLines()
	locations, err := s.lspManager.Definition(ctx, file, line, cols.toUTF16(file, line, col))
	if err != nil {
		return lspErrorResult("definition lookup", err), nil
	}

	if locations == nil {
		return mcp.NewToolResultText("No definition found (the language server returned no result)."), nil
	}
	if len(locations) == 0 {
		return mcp.NewToolResultText("No definition found (the language server returned an empty list)."), nil
	}
	locations = cols.byteColumns(locations)

	var output strings.Builder
	if verbose {
		fmt.Fprintf(&output, "Found %d definition(s):\n\n", len(locations))
	}

	for _, loc := range locations {
		filePath := lsp.URIToFile(loc.URI)
		fmt.Fprintf(&output, "**%s:%d:%d**\n", s.relPath(filePath), loc.Range.Start.Line+1, loc.Range.Start.Character+1)

		preview := s.readFilePreview(filePath, loc.Range.Start.Line+1, 3)
		if preview != "" {
			output.WriteString("```\n")
			output.WriteString(preview)
			output.WriteString("```\n")
		}
		output.WriteString("\n")
	}

	return mcp.NewToolResultText(output.String()), nil
}

// lspReferences finds all references to the symbol at the given position.
func (s *Server) lspReferences(ctx context.Context, file string, line, col int, includeDecl, compact, verbose bool) (*mcp.CallToolResult, error) {
	cols := s.newFileLines()
	locations, err := s.lspManager.References(ctx, file, line, cols.toUTF16(file, line, col), includeDecl)
	if err != nil {
		return lspErrorResult("references lookup", err), nil
	}

	if locations == nil {
		return mcp.NewToolResultText("No references found (the language server returned no result)."), nil
	}
	if len(locations) == 0 {
		return mcp.NewToolResultText("No references found (the language server returned an empty list)."), nil
	}
	locations = cols.byteColumns(locations)

	// Group by file, preserving encounter order.
	fileGroups := make(map[string][]lsp.Location)
	fileOrder := make([]string, 0)
	for _, loc := range locations {
		// Relativize for display; references are not re-read so the absolute
		// path isn't needed downstream.
		filePath := s.relPath(lsp.URIToFile(loc.URI))
		if _, seen := fileGroups[filePath]; !seen {
			fileOrder = append(fileOrder, filePath)
		}
		fileGroups[filePath] = append(fileGroups[filePath], loc)
	}

	return mcp.NewToolResultText(formatReferences(fileGroups, fileOrder, len(locations), compact, verbose)), nil
}

// lspRename returns the edits a rename needs as a readable per-file list. It
// never applies them.
func (s *Server) lspRename(ctx context.Context, file string, line, col int, newName string) (*mcp.CallToolResult, error) {
	cols := s.newFileLines()
	edit, err := s.lspManager.Rename(ctx, file, line, cols.toUTF16(file, line, col), newName)
	if err != nil {
		return lspErrorResult("rename", err), nil
	}
	if edit == nil {
		return mcp.NewToolResultText("No rename edits: the language server returned no result (the position may not be a renameable symbol)."), nil
	}
	return mcp.NewToolResultText(s.formatWorkspaceEdit(edit, cols, newName)), nil
}

// formatWorkspaceEdit lists a rename's edits per file with byte-based columns.
func (s *Server) formatWorkspaceEdit(edit *lsp.WorkspaceEdit, cols *fileLines, newName string) string {
	byFile := make(map[string][]lsp.TextEdit)
	var ops []string
	for uri, edits := range edit.Changes {
		byFile[uri] = append(byFile[uri], edits...)
	}
	for _, dc := range edit.DocumentChanges {
		switch {
		case dc.TextDocument != nil:
			byFile[dc.TextDocument.URI] = append(byFile[dc.TextDocument.URI], dc.Edits...)
		case dc.Kind == "rename":
			ops = append(ops, fmt.Sprintf("rename file %s -> %s", s.relPath(lsp.URIToFile(dc.OldURI)), s.relPath(lsp.URIToFile(dc.NewURI))))
		case dc.Kind != "":
			ops = append(ops, fmt.Sprintf("%s file %s", dc.Kind, s.relPath(lsp.URIToFile(dc.URI))))
		}
	}

	uris := make([]string, 0, len(byFile))
	total := 0
	for uri, edits := range byFile {
		uris = append(uris, uri)
		total += len(edits)
	}
	sort.Strings(uris)

	var out strings.Builder
	fmt.Fprintf(&out, "Rename to %q: %d edit(s) in %d file(s). NOT applied; use edit_apply to change files.\n\n", newName, total, len(uris))
	for _, uri := range uris {
		path := lsp.URIToFile(uri)
		edits := byFile[uri]
		sort.SliceStable(edits, func(i, j int) bool {
			a, b := edits[i].Range.Start, edits[j].Range.Start
			return a.Line < b.Line || (a.Line == b.Line && a.Character < b.Character)
		})
		fmt.Fprintf(&out, "**%s** (%d)\n", s.relPath(path), len(edits))
		for _, e := range edits {
			r := e.Range
			fmt.Fprintf(&out, "  %d:%d-%d:%d -> %q\n",
				r.Start.Line+1, cols.toByteCol(path, r.Start.Line, r.Start.Character)+1,
				r.End.Line+1, cols.toByteCol(path, r.End.Line, r.End.Character)+1,
				truncateRunes(e.NewText, maxRenameTextRunes))
		}
		out.WriteString("\n")
	}
	for _, op := range ops {
		fmt.Fprintf(&out, "file operation: %s\n", op)
	}
	return out.String()
}

var diagnosticSeverity = map[int]string{1: "error", 2: "warning", 3: "info", 4: "hint"}

// lspDiagnostics returns the diagnostics the language server reports for a file.
func (s *Server) lspDiagnostics(ctx context.Context, file string, verbose bool) (*mcp.CallToolResult, error) {
	diags, fresh, err := s.lspManager.Diagnostics(ctx, file)
	if err != nil {
		return lspErrorResult("diagnostics", err), nil
	}
	rel := s.relPath(file)
	if len(diags) == 0 {
		if !fresh {
			return mcp.NewToolResultText(fmt.Sprintf("No diagnostics received for %s: the language server published none within %s (it may still be analysing; retry).", rel, lsp.DiagnosticsWait)), nil
		}
		return mcp.NewToolResultText(fmt.Sprintf("No diagnostics for %s.", rel)), nil
	}

	cols := s.newFileLines()
	var out strings.Builder
	if verbose {
		fmt.Fprintf(&out, "Found %d diagnostic(s):\n\n", len(diags))
	}
	fmt.Fprintf(&out, "**%s** (%d)\n", rel, len(diags))
	for _, d := range diags {
		sev := diagnosticSeverity[d.Severity]
		if sev == "" {
			sev = "unknown"
		}
		src := d.Source
		if code := strings.Trim(string(d.Code), `"`); code != "" && code != "null" {
			src = strings.TrimSpace(src + " " + code)
		}
		if src != "" {
			src = " [" + src + "]"
		}
		fmt.Fprintf(&out, "  %d:%d %s%s: %s\n", d.Range.Start.Line+1,
			cols.toByteCol(file, d.Range.Start.Line, d.Range.Start.Character)+1, sev, src, d.Message)
	}
	return mcp.NewToolResultText(out.String()), nil
}

// truncateRunes shortens text to at most n runes without splitting one.
func truncateRunes(text string, n int) string {
	if utf8.RuneCountInString(text) <= n {
		return text
	}
	return string([]rune(text)[:n]) + "..."
}

// formatReferences formats grouped reference locations as a string.
// compact=false: verbose multi-line format with L{line}:{col} per entry.
// compact=true:  one line per file — file:[line:col, ...]  (N), with same-line
// columns collapsed to line:{col1,col2,...}.
func formatReferences(fileGroups map[string][]lsp.Location, fileOrder []string, total int, compact bool, verbose bool) string {
	var output strings.Builder
	if verbose {
		fmt.Fprintf(&output, "Found %d reference(s):\n\n", total)
	}

	for _, filePath := range fileOrder {
		locs := fileGroups[filePath]
		if compact {
			output.WriteString(formatReferencesCompact(filePath, locs))
		} else {
			fmt.Fprintf(&output, "**%s** (%d)\n", filePath, len(locs))
			for _, loc := range locs {
				fmt.Fprintf(&output, "  L%d:%d\n", loc.Range.Start.Line+1, loc.Range.Start.Character+1)
			}
			output.WriteString("\n")
		}
	}

	return output.String()
}

// formatReferencesCompact formats one file's references as a single compact line.
// Same-line references are collapsed: 12:{5,8} instead of 12:5, 12:8.
func formatReferencesCompact(filePath string, locs []lsp.Location) string {
	// Build ordered line->col map preserving encounter order per line.
	type lineEntry struct {
		lineNum int
		cols    []int
	}
	lineMap := make(map[int]*lineEntry)
	lineOrder := make([]int, 0, len(locs))

	for _, loc := range locs {
		ln := loc.Range.Start.Line + 1
		col := loc.Range.Start.Character + 1
		if e, ok := lineMap[ln]; ok {
			e.cols = append(e.cols, col)
		} else {
			lineMap[ln] = &lineEntry{lineNum: ln, cols: []int{col}}
			lineOrder = append(lineOrder, ln)
		}
	}

	// Build the bracket contents.
	parts := make([]string, 0, len(lineOrder))
	for _, ln := range lineOrder {
		e := lineMap[ln]
		if len(e.cols) == 1 {
			parts = append(parts, fmt.Sprintf("%d:%d", ln, e.cols[0]))
		} else {
			colStrs := make([]string, len(e.cols))
			for i, c := range e.cols {
				colStrs[i] = fmt.Sprintf("%d", c)
			}
			parts = append(parts, fmt.Sprintf("%d:{%s}", ln, strings.Join(colStrs, ",")))
		}
	}

	return fmt.Sprintf("%s:[%s]  (%d)\n", filePath, strings.Join(parts, ", "), len(locs))
}

// readFilePreview reads a few lines from a file around the given line.
// It validates that the file path is within the allowed workspace before reading.
func (s *Server) readFilePreview(file string, line, contextLines int) string {
	file = s.cfg.ResolvePath(file)
	if !s.cfg.IsPathAllowed(file) {
		s.logger.Warn("readFilePreview: path not allowed", "path", file)
		return ""
	}

	content, err := os.ReadFile(file)
	if err != nil {
		return ""
	}

	lines := splitLines(string(content))
	startLine := max(1, line-contextLines)
	endLine := min(line+contextLines, len(lines))

	var preview strings.Builder
	for i := startLine - 1; i < endLine && i < len(lines); i++ {
		lineText := strings.TrimSuffix(lines[i], "\r")
		if len(lineText) > PreviewLineMaxLength {
			cut := PreviewLineMaxLength
			for cut > 0 && !utf8.RuneStart(lineText[cut]) {
				cut--
			}
			lineText = lineText[:cut] + "..."
		}
		prefix := "  "
		if i+1 == line {
			prefix = "> "
		}
		fmt.Fprintf(&preview, "%s%4d: %s\n", prefix, i+1, lineText)
	}

	return preview.String()
}
