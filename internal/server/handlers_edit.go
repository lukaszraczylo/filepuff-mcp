// Package server implements the MCP server for file operations.
package server

import (
	"context"
	"fmt"
	"strings"

	"github.com/lukaszraczylo/mcp-filepuff/internal/edit"
	"github.com/lukaszraczylo/mcp-filepuff/pkg/errors"
	"github.com/mark3labs/mcp-go/mcp"
)

// handleEditApply handles the edit_apply tool.
func (s *Server) handleEditApply(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	return s.handleEdit(ctx, request)
}

// handleEdit performs an edit operation (always applies changes).
func (s *Server) handleEdit(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	file, err := request.RequireString("file")
	if err != nil {
		return mcp.NewToolResultError("file is required"), nil
	}

	operation, err := request.RequireString("operation")
	if err != nil {
		return mcp.NewToolResultError("operation is required"), nil
	}

	switch edit.EditOperation(operation) {
	case edit.EditReplace, edit.EditInsertBefore, edit.EditInsertAfter, edit.EditDelete, edit.EditCreate:
		// valid
	default:
		return mcp.NewToolResultError(fmt.Sprintf(
			"invalid operation %q: must be one of: replace, insert_before, insert_after, delete, create", operation,
		)), nil
	}

	file = s.cfg.ResolvePath(file)
	if !s.cfg.IsPathAllowed(file) {
		return mcp.NewToolResultError("file is outside workspace root"), nil
	}

	// new_content arrives already fully decoded by the JSON-RPC layer (mcp-go):
	// JSON escapes such as \n, \t, \\, \" have been resolved to their real bytes.
	// It must therefore be used verbatim — any further unescaping would corrupt
	// legitimate backslash sequences in source code (string literals, regexes,
	// Windows paths). See TestEditApplyPreservesBackslashSequences*.
	newContent := request.GetString("new_content", "")

	selectorName := request.GetString("selector_name", "")

	_, indexSet := request.GetArguments()["selector_index"]

	astEdit := &edit.ASTEdit{
		File:         file,
		Operation:    edit.EditOperation(operation),
		NewContent:   newContent,
		ExpectedHash: request.GetString("expected_hash", ""),
		MaxFileSize:  s.cfg.MaxFileSize,
		MaxEditSize:  s.cfg.MaxEditSize,
		NoFormat:     !request.GetBool("format", true),
		Selector: edit.ASTSelector{
			Kind:        request.GetString("selector_kind", ""),
			Name:        selectorName,
			AtLine:      request.GetInt("selector_line", 0),
			Index:       request.GetInt("selector_index", 0),
			IndexSet:    indexSet,
			LineEnd:     request.GetInt("selector_line_end", 0),
			Text:        request.GetString("selector_text", ""),
			TextPattern: request.GetString("selector_pattern", ""),
		},
	}

	result, err := s.editor.Apply(ctx, astEdit)
	if err != nil {
		return mcp.NewToolResultError(fmt.Sprintf("edit failed: %s", errors.SanitizeError(err))), nil
	}

	if !result.Success {
		return mcp.NewToolResultError(result.Error), nil
	}

	// Determine response mode.
	// compact_response is a deprecated alias for response="count".
	respMode := request.GetString("response", "count")
	if request.GetBool("compact_response", false) {
		// Deprecated: use response=count
		respMode = "count"
	}

	notes := formatNotes(result)
	switch respMode {
	case "none":
		return mcp.NewToolResultText(strings.TrimPrefix(notes, "\n")), nil

	case "count":
		// Compute +added/-removed line counts from the unified diff.
		added, removed := countDiffLines(result.Diff)
		return mcp.NewToolResultText(fmt.Sprintf("+%d -%d", added, removed) + notes), nil

	case "diff":
		return mcp.NewToolResultText(fencedDiff(result.Diff) + notes), nil

	default:
		// Fallback: treat unknown values as "diff" for safety.
		return mcp.NewToolResultText(fencedDiff(result.Diff) + notes), nil
	}
}

// formatNotes reports on its own lines that the formatter ran or why it did not.
func formatNotes(result *edit.EditResult) string {
	var notes string
	if result.Formatted {
		notes += "\nformatted: true"
	}
	if result.FormatWarning != "" {
		notes += "\nwarning: " + result.FormatWarning
	}
	return notes
}

// fencedDiff wraps a unified diff in a ```diff code fence. No "Diff:" label is
// added — the fence and the diff's own ---/+++ headers already identify it, so
// the label would only cost tokens.
func fencedDiff(diff string) string {
	return "```diff\n" + diff + "```\n"
}

// countDiffLines counts added (+) and removed (-) content lines in a unified diff.
// Only lines inside hunks are counted (everything after the first "@@" header), so the
// "---"/"+++" file headers are skipped structurally — and content whose own text starts
// with + or - is counted correctly rather than mistaken for a header. The git-style
// "\ No newline at end of file" marker is ignored.
func countDiffLines(diff string) (added, removed int) {
	inHunk := false
	for _, line := range strings.Split(diff, "\n") {
		if strings.HasPrefix(line, "@@") {
			inHunk = true
			continue
		}
		if !inHunk || line == "" {
			continue
		}
		switch line[0] {
		case '+':
			added++
		case '-':
			removed++
		}
	}
	return
}
