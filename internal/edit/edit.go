// Package edit provides AST-aware file editing capabilities.
package edit

import (
	"bytes"
	"context"
	stderrors "errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/lukaszraczylo/mcp-filepuff/internal/parser"
	"github.com/lukaszraczylo/mcp-filepuff/internal/util"
	"github.com/lukaszraczylo/mcp-filepuff/pkg/errors"
	"github.com/lukaszraczylo/mcp-filepuff/pkg/protocol"
	"github.com/sergi/go-diff/diffmatchpatch"
	sitter "github.com/smacker/go-tree-sitter"
)

// EditOperation defines the type of edit operation.
type EditOperation string

const (
	EditReplace      EditOperation = "replace"
	EditInsertBefore EditOperation = "insert_before"
	EditInsertAfter  EditOperation = "insert_after"
	EditDelete       EditOperation = "delete"
	// EditCreate writes a new file; it fails when the path already exists.
	EditCreate EditOperation = "create"
)

// maxAmbiguityLines caps the match lines listed in an ambiguity error.
const maxAmbiguityLines = 10

// ASTEdit represents an AST-aware edit request.
type ASTEdit struct {
	File       string        `json:"file"`
	Operation  EditOperation `json:"operation"`
	NewContent string        `json:"new_content,omitempty"`
	// ExpectedHash is the etag from file_read; the edit aborts when the file differs.
	ExpectedHash string      `json:"expected_hash,omitempty"`
	Selector     ASTSelector `json:"selector"`
	// MaxFileSize caps the size of the file being edited; 0 disables the cap.
	MaxFileSize int64 `json:"-"`
	// MaxEditSize caps len(NewContent); 0 disables the cap.
	MaxEditSize int64 `json:"-"`
	// NoFormat skips the configured formatter.
	NoFormat bool `json:"-"`
}

// ASTSelector specifies how to find the target node.
type ASTSelector struct {
	Kind        string `json:"kind,omitempty"`
	Name        string `json:"name,omitempty"`
	Pattern     string `json:"pattern,omitempty"`
	Text        string `json:"text,omitempty"`
	TextPattern string `json:"text_pattern,omitempty"`
	AtLine      int    `json:"at_line,omitempty"`
	Index       int    `json:"index,omitempty"`
	LineEnd     int    `json:"line_end,omitempty"`
	// IndexSet marks Index as chosen by the caller (also true when Index != 0).
	// Without it, several matches are an ambiguity error.
	IndexSet bool `json:"index_set,omitempty"`
}

func (s ASTSelector) indexChosen() bool { return s.IndexSet || s.Index != 0 }

// EditResult contains the result of an edit operation.
type EditResult struct {
	Diff            string `json:"diff,omitempty"`
	OriginalContent string `json:"original_content,omitempty"`
	NewContent      string `json:"new_content,omitempty"`
	Error           string `json:"error,omitempty"`
	Success         bool   `json:"success"`
	FormatWarning   string `json:"format_warning,omitempty"`
	Applied         bool   `json:"applied"`
	Formatted       bool   `json:"formatted,omitempty"`
}

// Formatter rewrites content for file. ran reports that it produced out. On failure it
// returns the input and a warning.
type Formatter interface {
	Format(ctx context.Context, file string, content []byte) (out []byte, ran bool, warning string)
}

// Engine performs AST-aware edits.
type Engine struct {
	registry *parser.Registry
	dmp      *diffmatchpatch.DiffMatchPatch
	locks    map[string]*fileLock
	// pathAllowed re-checks that a target path is admissible (within the
	// workspace root) immediately before a write. Injected to avoid coupling
	// edit to config; nil disables the check (used in unit tests).
	pathAllowed func(string) bool
	formatter   Formatter
	locksMu     sync.Mutex
}

// SetFormatter sets the formatter run on new content. Call it before the engine serves edits.
func (e *Engine) SetFormatter(f Formatter) { e.formatter = f }

// format runs the formatter unless the edit or the engine disables it.
func (e *Engine) format(ctx context.Context, edit *ASTEdit, content []byte) (out []byte, ran bool, warning string) {
	if e.formatter == nil || edit.NoFormat {
		return content, false, ""
	}
	return e.formatter.Format(ctx, edit.File, content)
}

// NewEngine creates a new edit engine with no write-time path validation.
func NewEngine(registry *parser.Registry) *Engine {
	return NewEngineWithValidator(registry, nil)
}

// NewEngineWithValidator creates an edit engine that re-validates each target
// path with pathAllowed immediately before writing it, closing most of the
// time-of-check/time-of-use window between the handler's admission check and the
// actual write (a symlink swapped in afterward is rejected).
func NewEngineWithValidator(registry *parser.Registry, pathAllowed func(string) bool) *Engine {
	return &Engine{
		registry:    registry,
		dmp:         diffmatchpatch.New(),
		locks:       make(map[string]*fileLock),
		pathAllowed: pathAllowed,
	}
}

func failResult(err error) *EditResult {
	var se *errors.StructuredError
	if !stderrors.As(err, &se) {
		err = errors.NewEditFailed(err)
	}
	return &EditResult{Success: false, Error: err.Error()}
}

// Preview generates a preview of an edit without applying it.
func (e *Engine) Preview(ctx context.Context, edit *ASTEdit) (*EditResult, error) {
	return e.performEdit(ctx, edit, false)
}

// Apply performs an edit and writes the result to disk.
// Locks are taken on the resolved path and on the file identity, always in that order.
func (e *Engine) Apply(ctx context.Context, edit *ASTEdit) (*EditResult, error) {
	target, err := resolveTarget(edit.File)
	if err != nil {
		return failResult(errors.NewFileNotReadableError(edit.File, err)), nil
	}
	if target != "" {
		defer e.lockFile(target)()
		// The inode key joins aliases and hard links. The path key stays because the
		// atomic rename gives the file a new inode.
		if id := lockKey(target); id != target {
			defer e.lockFile(id)()
		}
	}
	return e.performEdit(ctx, edit, true)
}

// performEdit executes an edit operation.
func (e *Engine) performEdit(ctx context.Context, edit *ASTEdit, apply bool) (*EditResult, error) {
	useTextMode := e.shouldUseTextMode(edit)
	if err := e.validateEdit(edit, useTextMode); err != nil {
		return failResult(err), nil
	}
	target, err := resolveTarget(edit.File)
	if err != nil {
		return failResult(errors.NewFileNotReadableError(edit.File, err)), nil
	}
	if isProtectedPath(edit.File) || isProtectedPath(target) {
		return failResult(errors.New(errors.ErrPathNotAllowed, "writes to .git and .mcp-filepuff.json are not allowed")), nil
	}
	if edit.Operation == EditCreate {
		return e.performCreate(ctx, edit, target, apply)
	}

	content, info, err := readForEdit(edit.File, target, edit.MaxFileSize)
	if err != nil {
		return failResult(err), nil
	}
	if err := checkExpectedHash(edit.ExpectedHash, content); err != nil {
		return failResult(err), nil
	}

	hasLang := protocol.DetectLanguage(edit.File) != protocol.LangUnknown
	var origErrs int
	validate := false
	var newContent []byte

	if useTextMode {
		if hasLang {
			if pr, perr := e.registry.Parse(ctx, edit.File, content); perr == nil {
				origErrs, validate = len(pr.Errors), true
			}
		}
		start, end, err := e.resolveTextSelector(edit.Selector, content)
		if err != nil {
			return failResult(err), nil
		}
		newContent, err = e.applyTextEditOperation(edit.Operation, content, start, end, edit.NewContent)
		if err != nil {
			return failResult(err), nil
		}
	} else {
		pr, err := e.registry.Parse(ctx, edit.File, content)
		if err != nil {
			return failResult(err), nil
		}
		origErrs, validate = len(pr.Errors), true
		node, err := e.resolveSelector(edit.Selector, pr.Tree, content)
		if err != nil {
			return failResult(err), nil
		}
		newContent, err = e.applyEdit(edit, node, content)
		if err != nil {
			return failResult(err), nil
		}
	}

	if bytes.Equal(content, newContent) {
		return &EditResult{Success: true, Applied: false}, nil
	}

	newContent, formatted, fmtWarn := e.format(ctx, edit, newContent)
	if bytes.Equal(content, newContent) {
		return &EditResult{Success: true, Applied: false, Formatted: formatted, FormatWarning: fmtWarn}, nil
	}

	if validate {
		if err := e.validateSyntax(ctx, edit.File, newContent, origErrs); err != nil {
			return failResult(err), nil
		}
	}

	result := &EditResult{
		Success: true, Diff: e.generateDiff(string(content), string(newContent), edit.File),
		Formatted: formatted, FormatWarning: fmtWarn,
	}
	if apply {
		if err := e.writeAtomic(edit.File, target, newContent, info); err != nil {
			return failResult(writeFailure(edit.File, err)), nil
		}
		result.Applied = true
	}
	return result, nil
}

// writeFailure keeps structured errors as they are and wraps raw I/O errors.
func writeFailure(file string, err error) error {
	var se *errors.StructuredError
	if stderrors.As(err, &se) {
		return se
	}
	return errors.NewFileNotWritableError(file, err)
}

// validateSyntax rejects content that has more syntax errors than the original.
func (e *Engine) validateSyntax(ctx context.Context, file string, content []byte, allowed int) error {
	pr, err := e.registry.Parse(ctx, file, content)
	if err != nil {
		return errors.NewEditValidationError(file, err)
	}
	if len(pr.Errors) > allowed {
		first := pr.Errors[0]
		return errors.NewEditValidationError(file, fmt.Errorf(
			"edit introduces syntax errors (%d, file had %d); first at line %d:%d: %s",
			len(pr.Errors), allowed, first.Location.Line, first.Location.Column, first.Message))
	}
	return nil
}

// performCreate writes a new file. It fails when the path already exists.
func (e *Engine) performCreate(ctx context.Context, edit *ASTEdit, target string, apply bool) (*EditResult, error) {
	if _, err := os.Lstat(target); err == nil {
		return failResult(errors.NewInvalidEditError("create: file already exists (use replace or delete to change it)")), nil
	} else if !stderrors.Is(err, fs.ErrNotExist) {
		return failResult(errors.NewFileNotReadableError(edit.File, err)), nil
	}
	content := []byte(edit.NewContent)
	if looksBinary(content) {
		return failResult(errors.NewInvalidEditError("new_content contains NUL bytes")), nil
	}
	content, formatted, fmtWarn := e.format(ctx, edit, content)
	if protocol.DetectLanguage(edit.File) != protocol.LangUnknown {
		if err := e.validateSyntax(ctx, edit.File, content, 0); err != nil {
			return failResult(err), nil
		}
	}
	result := &EditResult{
		Success: true, Diff: e.generateDiff("", string(content), edit.File),
		Formatted: formatted, FormatWarning: fmtWarn,
	}
	if apply {
		if err := e.createNew(edit.File, target, content); err != nil {
			return failResult(writeFailure(edit.File, err)), nil
		}
		result.Applied = true
	}
	return result, nil
}

// shouldUseTextMode determines if text-based editing should be used.
func (e *Engine) shouldUseTextMode(edit *ASTEdit) bool {
	// Use text mode if text-specific selectors are provided
	if edit.Selector.Text != "" || edit.Selector.TextPattern != "" {
		return true
	}

	// Use text mode if line range is specified without AST selectors
	if edit.Selector.AtLine > 0 && edit.Selector.LineEnd > 0 &&
		edit.Selector.Kind == "" && edit.Selector.Name == "" && edit.Selector.Pattern == "" {
		return true
	}

	// Use text mode if language is not supported for AST
	lang := protocol.DetectLanguage(edit.File)
	return lang == protocol.LangUnknown
}

// validateEdit checks the request shape for the mode that will run.
func (e *Engine) validateEdit(edit *ASTEdit, textMode bool) error {
	if err := e.validateBaseEdit(edit); err != nil {
		return err
	}
	if edit.MaxEditSize > 0 && int64(len(edit.NewContent)) > edit.MaxEditSize {
		return errors.NewInvalidEditError(fmt.Sprintf(
			"new_content is %d bytes, above the %d byte limit", len(edit.NewContent), edit.MaxEditSize))
	}
	if edit.Operation == EditCreate {
		return nil
	}
	if err := validateSelectorCombination(edit.Selector); err != nil {
		return err
	}
	if textMode {
		return e.validateTextEdit(edit)
	}
	return e.validateASTEdit(edit)
}

// validateSelectorCombination rejects selectors whose parts would be silently ignored.
func validateSelectorCombination(sel ASTSelector) error {
	hasAST := sel.Kind != "" || sel.Name != "" || sel.Pattern != ""
	hasText := sel.Text != "" || sel.TextPattern != ""
	switch {
	case sel.Text != "" && sel.TextPattern != "":
		return errors.NewInvalidEditError("selector_text and selector_pattern are mutually exclusive")
	case hasText && sel.AtLine > 0:
		return errors.NewInvalidEditError("selector_text and selector_pattern cannot be combined with selector_line")
	case hasText && hasAST:
		return errors.NewInvalidEditError("selector_text and selector_pattern cannot be combined with selector_kind or selector_name")
	case sel.LineEnd > 0 && sel.AtLine == 0:
		return errors.NewInvalidEditError("selector_line_end requires selector_line")
	case sel.LineEnd > 0 && hasAST:
		return errors.NewInvalidEditError("selector_line_end cannot be combined with selector_kind or selector_name")
	case sel.Index < 0:
		return errors.NewInvalidEditError(fmt.Sprintf("selector_index must be >= 0, got %d", sel.Index))
	}
	return nil
}

// validateBaseEdit checks common edit request fields.
func (e *Engine) validateBaseEdit(edit *ASTEdit) error {
	if edit.File == "" {
		return errors.NewInvalidEditError("file is required")
	}

	if edit.Operation == "" {
		return errors.NewInvalidEditError("operation is required")
	}

	// Validate operation type
	switch edit.Operation {
	case EditReplace, EditInsertBefore, EditInsertAfter:
		if edit.NewContent == "" {
			msg := fmt.Sprintf("new_content is required for %s operation", edit.Operation)
			if edit.Operation == EditReplace {
				msg += " (to remove content instead, use operation=delete)"
			}
			return errors.NewInvalidEditError(msg)
		}
	case EditDelete, EditCreate:
		// new_content not required
	default:
		return errors.NewInvalidEditError(fmt.Sprintf("unknown operation: %s", edit.Operation))
	}

	return nil
}

// validateASTEdit checks if an AST edit request is valid.
func (e *Engine) validateASTEdit(edit *ASTEdit) error {
	if err := e.validateBaseEdit(edit); err != nil {
		return err
	}
	if edit.Selector.Kind == "" && edit.Selector.Name == "" && edit.Selector.Pattern == "" && edit.Selector.AtLine == 0 {
		return errors.NewInvalidEditError("AST selector must specify at least one of: kind, name, pattern, or at_line")
	}

	return nil
}

// validateTextEdit checks if a text edit request is valid.
func (e *Engine) validateTextEdit(edit *ASTEdit) error {
	if err := e.validateBaseEdit(edit); err != nil {
		return err
	}
	// Validate text selector - need at least one text selection method
	hasTextSelector := edit.Selector.Text != "" ||
		edit.Selector.TextPattern != "" ||
		edit.Selector.AtLine > 0

	if !hasTextSelector {
		return errors.NewInvalidEditError("text selector must specify at least one of: text, text_pattern, or at_line")
	}

	// Validate regex pattern if provided (uses cached compilation)
	if edit.Selector.TextPattern != "" {
		if _, err := util.CompileRegex(edit.Selector.TextPattern); err != nil {
			return errors.Wrap(errors.ErrInvalidEdit, "invalid text_pattern regex", err)
		}
	}

	return nil
}

// resolveSelector finds the target node based on the selector.
func (e *Engine) resolveSelector(sel ASTSelector, tree *sitter.Tree, content []byte) (*sitter.Node, error) {
	if tree == nil {
		return nil, errors.NewNodeNotFoundError("no AST tree available")
	}

	root := tree.RootNode()
	if root == nil {
		return nil, errors.NewNodeNotFoundError("empty AST tree")
	}

	var matches []*sitter.Node

	parser.WalkTree(root, func(n *sitter.Node) bool {
		if e.matchesSelector(sel, n, content) {
			matches = append(matches, n)
		}
		return true
	})

	if len(matches) == 0 {
		selectorDesc := fmt.Sprintf("kind=%s name=%s pattern=%s line=%d", sel.Kind, sel.Name, sel.Pattern, sel.AtLine)
		return nil, errors.NewNodeNotFoundError(selectorDesc)
	}

	// When using AtLine without a specific Kind, prefer the smallest (most specific) node.
	// This prevents matching large parent nodes like source_file when we want a specific declaration.
	if sel.AtLine > 0 && sel.Kind == "" {
		matches = sortBySpecificity(matches)
	}

	if !sel.indexChosen() && sel.AtLine == 0 && len(matches) > 1 {
		lines := make([]int, len(matches))
		for i, m := range matches {
			lines[i] = int(m.StartPoint().Row) + 1
		}
		return nil, ambiguityError(lines)
	}

	// Use index to select specific match
	index := sel.Index
	if index < 0 || index >= len(matches) {
		return nil, errors.NewInvalidSelectionError(fmt.Sprintf("selector matched %d nodes, but index %d is out of range", len(matches), index))
	}

	return matches[index], nil
}

// sortBySpecificity sorts nodes so that the most useful nodes come first.
// Prefers: 1) Named nodes (declarations/statements) over anonymous tokens
// 2) Smaller nodes over larger ones (more specific)
func sortBySpecificity(nodes []*sitter.Node) []*sitter.Node {
	if len(nodes) <= 1 {
		return nodes
	}

	result := make([]*sitter.Node, len(nodes))
	copy(result, nodes)

	slices.SortFunc(result, func(a, b *sitter.Node) int {
		if shouldPrefer(a, b) {
			return -1
		}
		if shouldPrefer(b, a) {
			return 1
		}
		return 0
	})

	return result
}

// shouldPrefer returns true if node a should come before node b.
func shouldPrefer(a, b *sitter.Node) bool {
	// Prefer named nodes over anonymous tokens
	aIsNamed := a.IsNamed()
	bIsNamed := b.IsNamed()
	if aIsNamed && !bIsNamed {
		return true
	}
	if !aIsNamed && bIsNamed {
		return false
	}

	// Both named or both anonymous: prefer smaller meaningful nodes
	// But filter out very small nodes (likely just identifiers/literals)
	aSize := a.EndByte() - a.StartByte()
	bSize := b.EndByte() - b.StartByte()

	// If both are named, prefer "declaration" or "statement" types
	aIsDecl := isDeclarationLike(a.Type())
	bIsDecl := isDeclarationLike(b.Type())
	if aIsDecl && !bIsDecl {
		return true
	}
	if !aIsDecl && bIsDecl {
		return false
	}

	// Same category: prefer smaller
	return aSize < bSize
}

// declarationWords are the whole kind words that mark a node as a declaration or statement.
var declarationWords = map[string]bool{
	"declaration": true, "definition": true, "statement": true, "spec": true, "clause": true,
	"function": true, "method": true, "class": true, "struct": true, "interface": true, "type": true,
	"import": true, "package": true, "module": true, "const": true, "var": true, "let": true,
}

// isDeclarationLike returns true for node types that represent declarations or statements.
// It matches whole "_"-separated words, and never a leaf identifier such as type_identifier.
func isDeclarationLike(nodeType string) bool {
	words := strings.Split(nodeType, "_")
	if words[len(words)-1] == "identifier" {
		return false
	}
	for _, w := range words {
		if declarationWords[w] {
			return true
		}
	}
	return false
}

// matchesSelector checks if a node matches the selector criteria.
func (e *Engine) matchesSelector(sel ASTSelector, n *sitter.Node, content []byte) bool {
	// Check kind
	if sel.Kind != "" && n.Type() != sel.Kind {
		return false
	}

	// Only nodes with a "name" field match; this avoids hits on unrelated identifiers.
	if sel.Name != "" {
		nameNode := n.ChildByFieldName("name")
		if nameNode == nil || parser.GetNodeText(nameNode, content) != sel.Name {
			return false
		}
	}

	// Check line
	if sel.AtLine > 0 {
		startLine := int(n.StartPoint().Row) + 1
		endLine := int(n.EndPoint().Row) + 1
		if sel.AtLine < startLine || sel.AtLine > endLine {
			return false
		}
	}

	// Pattern matching is handled separately (simplified here)
	if sel.Pattern != "" {
		nodeText := parser.GetNodeText(n, content)
		if !strings.Contains(nodeText, sel.Pattern) {
			return false
		}
	}

	return true
}

// applyEdit applies an AST-mode edit. new_content is inserted verbatim — the caller
// controls indentation — and only line endings are normalized to the file's convention.
func (e *Engine) applyEdit(edit *ASTEdit, node *sitter.Node, content []byte) ([]byte, error) {
	eol := detectLineEnding(content)
	newContent := normalizeLineEndings(edit.NewContent, eol)
	start, end := int(node.StartByte()), int(node.EndByte())
	switch edit.Operation {
	case EditDelete:
		start, end = wholeLineRange(content, start, end)
	case EditInsertBefore:
		if ls, ok := indentOnlyLineStart(content, start); ok {
			start = ls
		}
	}
	return spliceContent(edit.Operation, content, start, end, newContent, eol)
}

// indentOnlyLineStart returns the start of the line holding pos when only spaces or tabs precede pos.
func indentOnlyLineStart(content []byte, pos int) (int, bool) {
	ls := pos
	for ls > 0 && (content[ls-1] == ' ' || content[ls-1] == '\t') {
		ls--
	}
	if ls == 0 || content[ls-1] == '\n' {
		return ls, true
	}
	return pos, false
}

// wholeLineRange widens [start, end) to full lines when nothing but blanks shares them.
func wholeLineRange(content []byte, start, end int) (int, int) {
	ls, ok := indentOnlyLineStart(content, start)
	if !ok {
		return start, end
	}
	le := end
	for le < len(content) && (content[le] == ' ' || content[le] == '\t' || content[le] == '\r') {
		le++
	}
	switch {
	case le == len(content):
		return ls, le
	case content[le] == '\n':
		return ls, le + 1
	}
	return start, end
}

// detectLineEnding reports the file's dominant line-ending convention: "\r\n" when any
// CRLF terminator is present, otherwise "\n".
func detectLineEnding(content []byte) string {
	if bytes.Contains(content, []byte("\r\n")) {
		return "\r\n"
	}
	return "\n"
}

// normalizeLineEndings rewrites every line ending in s to eol. It first collapses CRLF to
// LF, then expands to the target, so mixed input becomes uniform and new_content can never
// introduce a line ending foreign to the file being edited.
func normalizeLineEndings(s, eol string) string {
	if s == "" {
		return s
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if eol != "\n" {
		s = strings.ReplaceAll(s, "\n", eol)
	}
	return s
}

func endsWithNewline(s string) bool { return strings.HasSuffix(s, "\n") }

func startsWithNewline(s string) bool {
	return s != "" && (s[0] == '\n' || s[0] == '\r')
}

// spliceContent applies an edit operation by splicing newContent into content over the
// byte range [start, end). It is shared by AST and text modes — once auto-indentation is
// removed the two are identical. Restored terminators and separators use eol so the
// file's line-ending convention is preserved.
func spliceContent(op EditOperation, content []byte, start, end int, newContent, eol string) ([]byte, error) {
	// A line-based selection on a CRLF file can land `end` between the \r (treated as
	// line content) and the \n of a terminator. Pull it back so the full \r\n stays
	// intact in the tail and is never split into a bare LF.
	if end > start && end < len(content) && content[end-1] == '\r' && content[end] == '\n' {
		end--
	}

	var result []byte
	switch op {
	case EditReplace:
		result = append(result, content[:start]...)
		result = append(result, newContent...)
		// Restore a line terminator if the replaced range ended with one but the
		// replacement does not, to prevent merging with the following line.
		if end > start && content[end-1] == '\n' && !endsWithNewline(newContent) {
			result = append(result, eol...)
		}
		result = append(result, content[end:]...)

	case EditInsertBefore:
		insertion := newContent
		if !endsWithNewline(insertion) {
			insertion += eol
		}
		result = append(result, content[:start]...)
		result = append(result, insertion...)
		result = append(result, content[start:]...)

	case EditInsertAfter:
		insertion := newContent
		// Separate from preceding content.
		if end > 0 && content[end-1] != '\n' && !startsWithNewline(insertion) {
			insertion = eol + insertion
		}
		// Separate from following content.
		if !endsWithNewline(insertion) && end < len(content) && content[end] != '\n' {
			insertion += eol
		}
		result = append(result, content[:end]...)
		result = append(result, insertion...)
		result = append(result, content[end:]...)

	case EditDelete:
		result = append(result, content[:start]...)
		result = append(result, content[end:]...)

	default:
		return nil, errors.NewInvalidEditError(fmt.Sprintf("unknown operation: %s", op))
	}

	return result, nil
}

// noNewlineMarker is the git-style annotation emitted after a diff line whose source
// version has no trailing newline.
const noNewlineMarker = "\\ No newline at end of file\n"

// diffLine represents a single line in the diff with its type and content.
type diffLine struct {
	op   diffmatchpatch.Operation
	text string // line content without trailing newline
	oldN int    // 1-based line number in original (0 if insert)
	newN int    // 1-based line number in modified (0 if delete)
}

// indexRange is an inclusive [start, end] range of diffLine indices forming one hunk.
type indexRange struct{ start, end int }

// generateDiff creates a unified diff between original and modified content.
// Uses a line-level Myers diff and outputs a unified diff with 3 lines of context
// before/after each change, merging close hunks.
func (e *Engine) generateDiff(original, modified, filename string) string {
	dmp := e.dmp

	// Line-level diffing: encode each line as a single rune, diff the encoded strings,
	// then decode back to real lines.
	chars1, chars2, lineArray := dmp.DiffLinesToChars(original, modified)
	diffs := dmp.DiffCharsToLines(dmp.DiffMain(chars1, chars2, false), lineArray)
	diffs = dmp.DiffCleanupSemantic(diffs)

	// Track whether each version lacks a final newline, so the diff is annotated
	// git-style ("\ No newline at end of file") instead of implying a phantom one.
	origNoEOL := len(original) > 0 && !strings.HasSuffix(original, "\n")
	modNoEOL := len(modified) > 0 && !strings.HasSuffix(modified, "\n")

	lines, maxOldN, maxNewN := flattenDiffLines(diffs)

	ranges := diffHunkRanges(lines)
	if len(ranges) == 0 {
		return "" // no changes
	}

	var buf bytes.Buffer
	fmt.Fprintf(&buf, "--- %s\n", filename)
	fmt.Fprintf(&buf, "+++ %s\n", filename)
	for _, r := range ranges {
		oldStart, oldCount, newStart, newCount := hunkBounds(lines, r.start, r.end)
		fmt.Fprintf(&buf, "@@ -%d,%d +%d,%d @@\n", oldStart, oldCount, newStart, newCount)
		writeDiffBody(&buf, lines, r.start, r.end, origNoEOL, modNoEOL, maxOldN, maxNewN)
	}
	return buf.String()
}

// flattenDiffLines expands diff segments into per-line records with 1-based line numbers,
// returning the lines plus the final line number of each version (for no-newline marking).
func flattenDiffLines(diffs []diffmatchpatch.Diff) (lines []diffLine, maxOldN, maxNewN int) {
	oldLine, newLine := 1, 1
	for _, d := range diffs {
		for _, raw := range strings.SplitAfter(d.Text, "\n") {
			if raw == "" {
				continue
			}
			// Strip the terminator for display; also drop a trailing CR so CRLF files
			// do not leak raw carriage returns into the rendered diff.
			text := strings.TrimSuffix(strings.TrimSuffix(raw, "\n"), "\r")
			// Record both running line numbers on every line (not just the active
			// side): the opposite-side counter is the position the change sits at,
			// which hunkBounds needs to compute correct @@ header start lines.
			switch d.Type {
			case diffmatchpatch.DiffEqual:
				lines = append(lines, diffLine{op: d.Type, text: text, oldN: oldLine, newN: newLine})
				oldLine++
				newLine++
			case diffmatchpatch.DiffDelete:
				lines = append(lines, diffLine{op: d.Type, text: text, oldN: oldLine, newN: newLine})
				oldLine++
			case diffmatchpatch.DiffInsert:
				lines = append(lines, diffLine{op: d.Type, text: text, oldN: oldLine, newN: newLine})
				newLine++
			}
		}
	}
	return lines, oldLine - 1, newLine - 1
}

// diffHunkRanges returns the inclusive index ranges to emit: each changed line padded by
// 3 lines of context, with overlapping/adjacent ranges merged.
func diffHunkRanges(lines []diffLine) []indexRange {
	const contextSize = 3
	var ranges []indexRange
	for i, l := range lines {
		if l.op == diffmatchpatch.DiffEqual {
			continue
		}
		rStart := max(i-contextSize, 0)
		rEnd := min(i+contextSize, len(lines)-1)
		if len(ranges) > 0 && rStart <= ranges[len(ranges)-1].end+1 {
			ranges[len(ranges)-1].end = rEnd // merge with previous
		} else {
			ranges = append(ranges, indexRange{rStart, rEnd})
		}
	}
	return ranges
}

// hunkBounds computes the unified-diff hunk header line numbers and counts for
// lines[start:end+1]. Each line carries both running line numbers (see
// flattenDiffLines), so the hunk start is simply the first line's numbers. When a
// side has zero lines in the hunk (pure insertion or deletion), the header start
// for that side follows GNU's convention: the line number *before* the change,
// clamped to 0 at the start of the file (e.g. "@@ -0,0 +1,N @@").
func hunkBounds(lines []diffLine, start, end int) (oldStart, oldCount, newStart, newCount int) {
	oldStart = lines[start].oldN
	newStart = lines[start].newN
	for i := start; i <= end; i++ {
		switch lines[i].op {
		case diffmatchpatch.DiffEqual:
			oldCount++
			newCount++
		case diffmatchpatch.DiffDelete:
			oldCount++
		case diffmatchpatch.DiffInsert:
			newCount++
		}
	}
	if oldCount == 0 {
		oldStart = max(0, oldStart-1)
	}
	if newCount == 0 {
		newStart = max(0, newStart-1)
	}
	return
}

// writeDiffBody writes the space/-/+ body lines for one hunk, appending the git-style
// no-newline marker after the final line of any version that lacks a trailing newline.
func writeDiffBody(buf *bytes.Buffer, lines []diffLine, start, end int, origNoEOL, modNoEOL bool, maxOldN, maxNewN int) {
	for i := start; i <= end; i++ {
		l := lines[i]
		switch l.op {
		case diffmatchpatch.DiffEqual:
			fmt.Fprintf(buf, " %s\n", l.text)
			if (origNoEOL && l.oldN == maxOldN) || (modNoEOL && l.newN == maxNewN) {
				buf.WriteString(noNewlineMarker)
			}
		case diffmatchpatch.DiffDelete:
			fmt.Fprintf(buf, "-%s\n", l.text)
			if origNoEOL && l.oldN == maxOldN {
				buf.WriteString(noNewlineMarker)
			}
		case diffmatchpatch.DiffInsert:
			fmt.Fprintf(buf, "+%s\n", l.text)
			if modNoEOL && l.newN == maxNewN {
				buf.WriteString(noNewlineMarker)
			}
		}
	}
}

// resolveTextSelector finds the byte range for a text-based selection.
func (e *Engine) resolveTextSelector(sel ASTSelector, content []byte) (start, end int, err error) {
	eol := detectLineEnding(content)
	switch {
	case sel.Text != "":
		return selectMatch(exactMatches(content, normalizeLineEndings(sel.Text, eol)), sel.Index, sel.indexChosen(), content, "text", sel.Text)
	case sel.TextPattern != "":
		matches, err := regexMatches(content, sel.TextPattern, eol)
		if err != nil {
			return 0, 0, err
		}
		return selectMatch(matches, sel.Index, sel.indexChosen(), content, "pattern", sel.TextPattern)
	case sel.AtLine > 0:
		return e.findLineRange(content, sel.AtLine, sel.LineEnd)
	}
	return 0, 0, errors.NewInvalidEditError("text selector requires text, text_pattern, or at_line")
}

type byteSpan [2]int

// exactMatches returns the non-overlapping occurrences of text in content.
func exactMatches(content []byte, text string) []byteSpan {
	textBytes := []byte(text)
	var matches []byteSpan
	offset := 0
	for {
		idx := bytes.Index(content[offset:], textBytes)
		if idx == -1 {
			return matches
		}
		matches = append(matches, byteSpan{offset + idx, offset + idx + len(textBytes)})
		offset += idx + len(textBytes)
	}
}

// regexMatches returns the matches of pattern. On CRLF files a newline in the pattern also matches CRLF.
func regexMatches(content []byte, pattern, eol string) ([]byteSpan, error) {
	if eol == "\r\n" {
		pattern = crlfPattern(pattern)
	}
	re, err := util.CompileRegex(pattern)
	if err != nil {
		return nil, errors.Wrap(errors.ErrInvalidEdit, "invalid regex pattern", err)
	}
	all := re.FindAllIndex(content, -1)
	matches := make([]byteSpan, len(all))
	for i, m := range all {
		matches[i] = byteSpan{m[0], m[1]}
	}
	return matches, nil
}

// crlfPattern rewrites unescaped \n and literal newlines in a regex to \r?\n.
func crlfPattern(p string) string {
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		switch {
		case p[i] == '\\' && i+1 < len(p):
			if p[i+1] == 'n' {
				b.WriteString(`\r?\n`)
			} else {
				b.WriteByte(p[i])
				b.WriteByte(p[i+1])
			}
			i++
		case p[i] == '\n':
			b.WriteString(`\r?\n`)
		default:
			b.WriteByte(p[i])
		}
	}
	return b.String()
}

// selectMatch picks one match. Several matches without a caller-chosen index are ambiguous.
func selectMatch(matches []byteSpan, index int, indexSet bool, content []byte, what, needle string) (int, int, error) {
	if len(matches) == 0 {
		return 0, 0, errors.NewInvalidSelectionError(fmt.Sprintf("%s not found: %q", what, truncateString(needle, 50)))
	}
	if index < 0 || index >= len(matches) {
		return 0, 0, errors.NewInvalidSelectionError(fmt.Sprintf("selector_index %d out of range (found %d matches)", index, len(matches)))
	}
	if !indexSet && len(matches) > 1 {
		lines := make([]int, len(matches))
		for i, m := range matches {
			lines[i] = bytes.Count(content[:m[0]], []byte("\n")) + 1
		}
		return 0, 0, ambiguityError(lines)
	}
	return matches[index][0], matches[index][1], nil
}

// ambiguityError reports several matches and where they start.
func ambiguityError(lines []int) error {
	shown := lines
	suffix := ""
	if len(shown) > maxAmbiguityLines {
		shown = shown[:maxAmbiguityLines]
		suffix = ", ..."
	}
	parts := make([]string, len(shown))
	for i, l := range shown {
		parts[i] = strconv.Itoa(l)
	}
	return errors.NewInvalidSelectionError(fmt.Sprintf(
		"selector matched %d places (lines %s%s); set selector_index (0-based) to choose one or narrow the selector",
		len(lines), strings.Join(parts, ", "), suffix))
}

// findExactText finds an exact text match in content.
func (e *Engine) findExactText(content []byte, text string, index int) (start, end int, err error) {
	if text == "" {
		return 0, 0, errors.NewInvalidEditError("text selector cannot be empty")
	}
	return selectMatch(exactMatches(content, text), index, true, content, "text", text)
}

// findRegexPattern finds a regex pattern match in content.
func (e *Engine) findRegexPattern(content []byte, pattern string, index int) (start, end int, err error) {
	matches, err := regexMatches(content, pattern, detectLineEnding(content))
	if err != nil {
		return 0, 0, err
	}
	return selectMatch(matches, index, true, content, "pattern", pattern)
}

// findLineRange finds the byte range for a line range selection.
func (e *Engine) findLineRange(content []byte, lineStart, lineEnd int) (start, end int, err error) {
	if lineEnd == 0 {
		lineEnd = lineStart
	}

	if lineStart < 1 {
		return 0, 0, errors.NewInvalidEditError(fmt.Sprintf("line number must be >= 1, got %d", lineStart))
	}

	if lineEnd < lineStart {
		return 0, 0, errors.NewInvalidEditError(fmt.Sprintf("line_end (%d) must be >= line (%d)", lineEnd, lineStart))
	}

	lines := bytes.Split(content, []byte("\n"))
	// Trim phantom empty element from trailing newline
	if len(lines) > 0 && len(lines[len(lines)-1]) == 0 {
		lines = lines[:len(lines)-1]
	}
	totalLines := len(lines)

	// Convert to 0-indexed
	startIdx := lineStart - 1
	endIdx := lineEnd - 1

	if startIdx >= totalLines {
		return 0, 0, errors.NewInvalidSelectionError(fmt.Sprintf("line %d out of range (file has %d lines)", lineStart, totalLines))
	}
	if endIdx >= totalLines {
		return 0, 0, errors.NewInvalidSelectionError(fmt.Sprintf("line_end %d out of range (file has %d lines)", lineEnd, totalLines))
	}

	// Calculate byte positions
	start = 0
	for i := range startIdx {
		start += len(lines[i]) + 1 // +1 for newline
	}

	end = start
	for i := startIdx; i <= endIdx; i++ {
		end += len(lines[i])
		if end < len(content) {
			end++ // newline; also on the last line so delete leaves no blank line
		}
	}

	return start, end, nil
}

// applyTextEditOperation applies a text-mode edit. Like AST mode, new_content is inserted
// verbatim (no auto-indentation) with its line endings normalized to the file's convention.
func (e *Engine) applyTextEditOperation(op EditOperation, content []byte, start, end int, newContent string) ([]byte, error) {
	eol := detectLineEnding(content)
	return spliceContent(op, content, start, end, normalizeLineEndings(newContent, eol), eol)
}

// truncateString truncates a string to maxLen with ellipsis.
func truncateString(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:util.RuneBoundary(s, maxLen-3)] + "..."
}
