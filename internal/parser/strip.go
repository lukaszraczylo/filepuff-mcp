package parser

import (
	"context"
	"slices"
	"sort"
	"strings"

	"github.com/lukaszraczylo/mcp-filepuff/pkg/protocol"
	sitter "github.com/smacker/go-tree-sitter"
)

// StripFlag names the categories of content to remove.
type StripFlag string

const (
	StripImports       StripFlag = "imports"
	StripLicense       StripFlag = "license"
	StripBlockComments StripFlag = "block_comments"
)

// StripResult holds the stripped content and which flags actually removed content.
type StripResult struct {
	Content  string
	Stripped []StripFlag
}

// StripContent applies requested strip operations to content, in order:
// license → imports → block_comments.
// lang is used to pick language-specific heuristics.
func StripContent(content string, flags []StripFlag, lang protocol.Language) StripResult {
	flagSet := make(map[StripFlag]bool, len(flags))
	for _, f := range flags {
		flagSet[f] = true
	}

	var stripped []StripFlag

	if flagSet[StripLicense] {
		next, removed := stripLicense(content)
		if removed {
			content = next
			stripped = append(stripped, StripLicense)
		}
	}

	if flagSet[StripImports] {
		next, removed := stripImports(content, lang)
		if removed {
			content = next
			stripped = append(stripped, StripImports)
		}
	}

	if flagSet[StripBlockComments] {
		next, removed := stripBlockComments(content, lang)
		if removed {
			content = next
			stripped = append(stripped, StripBlockComments)
		}
	}

	return StripResult{Content: content, Stripped: stripped}
}

// containsLicenseKeyword reports whether lowercased text looks like a license
// header: a copyright notice, an SPDX identifier or "licensed under". A bare
// "license" is not enough because package docs mention it.
func containsLicenseKeyword(lower string) bool {
	return strings.Contains(lower, "copyright") ||
		strings.Contains(lower, "licensed under") ||
		strings.Contains(lower, "spdx-license-identifier")
}

// isPackageDoc reports whether comment is a Go package doc: it starts with
// "Package" and sits directly above the package clause in rest. A copyright
// header in that position is still a license header.
func isPackageDoc(comment, rest string) bool {
	rest = strings.TrimLeft(rest, " \t")
	if !strings.HasPrefix(rest, "package ") && !strings.HasPrefix(rest, "package\t") {
		return false
	}
	text := strings.TrimLeft(comment, "/* \t\r\n")
	return strings.HasPrefix(text, "Package ")
}

// peelLicensePrefix splits off a leading run of lines that must be preserved
// above a license header: a shebang (#!) on the first line and/or Go
// build-constraint lines (//go:build, // +build). Returns the preserved prefix
// (with terminators) and the remaining content. With no such lines, prefix is "".
func peelLicensePrefix(content string) (prefix, rest string) {
	lines := strings.SplitAfter(content, "\n")
	n := 0
	for n < len(lines) {
		t := strings.TrimSpace(lines[n])
		isShebang := n == 0 && strings.HasPrefix(t, "#!")
		isBuild := strings.HasPrefix(t, "//go:build") || strings.HasPrefix(t, "// +build")
		if !isShebang && !isBuild {
			break
		}
		n++
	}
	if n == 0 {
		return "", content
	}
	return strings.Join(lines[:n], ""), strings.Join(lines[n:], "")
}

// stripLicense removes a leading license header comment. A comment qualifies if
// it contains a license keyword (see containsLicenseKeyword). A leading shebang
// or Go build-constraint block is preserved above the license rather than
// consumed or blocking detection.
func stripLicense(content string) (string, bool) {
	prefix, rest := peelLicensePrefix(content)
	next, removed := stripLeadingLicenseComment(rest)
	if !removed {
		return content, false
	}
	return prefix + next, true
}

// stripLeadingLicenseComment removes a license header at the top of s, handling
// C-style /* */ blocks, contiguous // line comments, and contiguous # comments.
func stripLeadingLicenseComment(s string) (string, bool) {
	trimmed := strings.TrimLeft(s, " \t\n\r")

	// C-style block comment at top
	if strings.HasPrefix(trimmed, "/*") {
		end := strings.Index(trimmed, "*/")
		if end >= 0 {
			candidate := trimmed[:end+2]
			if containsLicenseKeyword(strings.ToLower(candidate)) && !isPackageDoc(candidate, trimmed[skipLineTail(trimmed, end+2):]) {
				rest := trimmed[end+2:]
				// Consume trailing newline(s)
				rest = strings.TrimLeft(rest, "\r\n")
				return rest, true
			}
		}
	}

	// "//" line-comment header (Go/C/TS). Only contiguous "//" lines belong to
	// the header; a non-comment line ends it and is preserved.
	if strings.HasPrefix(trimmed, "//") {
		lines := strings.Split(trimmed, "\n")
		var commentLines, rest []string
		for i, l := range lines {
			if strings.HasPrefix(strings.TrimSpace(l), "//") {
				commentLines = append(commentLines, l)
				continue
			}
			rest = lines[i:]
			break
		}
		if containsLicenseKeyword(strings.ToLower(strings.Join(commentLines, "\n"))) && !isPackageDoc(strings.Join(commentLines, "\n"), strings.Join(rest, "\n")) {
			return strings.Join(rest, "\n"), true
		}
	}

	// Python/hash-style leading comment block. Only contiguous "#" lines belong to the
	// header; a blank line ends it and is preserved as a separator (rather than being
	// greedily swallowed and collapsed away).
	if strings.HasPrefix(trimmed, "#") {
		lines := strings.Split(trimmed, "\n")
		var commentLines, rest []string
		for i, l := range lines {
			if strings.HasPrefix(l, "#") {
				commentLines = append(commentLines, l)
				continue
			}
			rest = lines[i:]
			break
		}
		if containsLicenseKeyword(strings.ToLower(strings.Join(commentLines, "\n"))) && !isPackageDoc(strings.Join(commentLines, "\n"), strings.Join(rest, "\n")) {
			return strings.Join(rest, "\n"), true
		}
	}

	return s, false
}

// span is a byte range to delete. eatBlank also removes one blank line after it.
type span struct {
	start, end int
	eatBlank   bool
}

// parseTree parses content with the grammar for lang. It returns nil when the
// language has no grammar or parsing fails.
func parseTree(content string, lang protocol.Language) *sitter.Tree {
	grammar, err := getLanguage(lang)
	if err != nil {
		return nil
	}
	p := sitter.NewParser()
	defer p.Close()
	p.SetLanguage(grammar)
	tree, err := p.ParseCtx(context.Background(), nil, []byte(content))
	if err != nil {
		return nil
	}
	return tree
}

// stripImports removes module-scope import declarations, found through the syntax tree.
func stripImports(content string, lang protocol.Language) (string, bool) {
	var isImport func(n *sitter.Node, src []byte) (match, eatBlank bool)
	switch lang {
	case protocol.LangGo:
		isImport = func(n *sitter.Node, _ []byte) (bool, bool) {
			return n.Type() == "import_declaration", n.NamedChildCount() > 0 && n.NamedChild(0).Type() == "import_spec_list"
		}
	case protocol.LangTypeScript, protocol.LangJavaScript:
		isImport = func(n *sitter.Node, src []byte) (bool, bool) {
			return n.Type() == "import_statement" || isDestructuredRequire(n, src), false
		}
	case protocol.LangPython:
		isImport = func(n *sitter.Node, _ []byte) (bool, bool) {
			switch n.Type() {
			case "import_statement", "import_from_statement", "future_import_statement":
				return true, false
			}
			return false, false
		}
	case protocol.LangRust:
		isImport = func(n *sitter.Node, _ []byte) (bool, bool) { return n.Type() == "use_declaration", false }
	default:
		return content, false
	}

	tree := parseTree(content, lang)
	if tree == nil {
		return content, false
	}
	defer tree.Close()
	src := []byte(content)
	root := tree.RootNode()
	var spans []span
	for i := 0; i < int(root.NamedChildCount()); i++ {
		n := root.NamedChild(i)
		if match, eat := isImport(n, src); match {
			spans = append(spans, span{int(n.StartByte()), int(n.EndByte()), eat})
		}
	}
	return removeSpans(content, spans)
}

// isDestructuredRequire reports whether n is "const { a } = require('x')".
func isDestructuredRequire(n *sitter.Node, src []byte) bool {
	if n.Type() != "lexical_declaration" && n.Type() != "variable_declaration" {
		return false
	}
	for i := 0; i < int(n.NamedChildCount()); i++ {
		d := n.NamedChild(i)
		if d.Type() != "variable_declarator" {
			continue
		}
		name, val := d.ChildByFieldName("name"), d.ChildByFieldName("value")
		if name == nil || val == nil || name.Type() != "object_pattern" || val.Type() != "call_expression" {
			continue
		}
		if fn := val.ChildByFieldName("function"); fn != nil && GetNodeText(fn, src) == "require" {
			return true
		}
	}
	return false
}

// cStyleCommentTypes maps a language to the tree-sitter comment node types.
var cStyleCommentTypes = map[protocol.Language][]string{
	protocol.LangGo:         {"comment"},
	protocol.LangTypeScript: {"comment"},
	protocol.LangJavaScript: {"comment"},
	protocol.LangC:          {"comment"},
	protocol.LangCpp:        {"comment"},
	protocol.LangRust:       {"block_comment"},
}

// stripBlockComments removes /* ... */ block comments (Go/TS/C/Rust)
// and Python docstrings.
func stripBlockComments(content string, lang protocol.Language) (string, bool) {
	if lang == protocol.LangPython {
		return stripPythonDocstrings(content)
	}
	types, ok := cStyleCommentTypes[lang]
	if !ok {
		return stripScannedBlockComments(content)
	}
	tree := parseTree(content, lang)
	if tree == nil {
		return content, false
	}
	defer tree.Close()
	var spans []span
	WalkTree(tree.RootNode(), func(n *sitter.Node) bool {
		if slices.Contains(types, n.Type()) && strings.HasPrefix(content[n.StartByte():], "/*") {
			spans = append(spans, span{int(n.StartByte()), int(n.EndByte()), false})
			return false
		}
		return true
	})
	return removeSpans(content, spans)
}

// trimTrailingLineWhitespace drops trailing spaces/tabs from out (back to, but not past,
// the previous newline). Used when a standalone comment line is removed so its leading
// indentation does not linger as a whitespace-only line.
func trimTrailingLineWhitespace(out []byte) []byte {
	for len(out) > 0 && (out[len(out)-1] == ' ' || out[len(out)-1] == '\t') {
		out = out[:len(out)-1]
	}
	return out
}

// skipLineTail advances i over trailing spaces/tabs and a CR, then a single LF — i.e. the
// remainder of a line after a standalone comment's closer, including its \n or \r\n
// terminator. Returns the new index.
func skipLineTail(content string, i int) int {
	for i < len(content) && (content[i] == ' ' || content[i] == '\t' || content[i] == '\r') {
		i++
	}
	if i < len(content) && content[i] == '\n' {
		i++
	}
	return i
}

// removeSpans deletes the sorted, non-overlapping spans. A span that occupies a whole
// line (only whitespace before it) is removed together with that line's indentation and
// terminator; an inline span (code precedes it) is removed in place, leaving the
// surrounding line — and crucially its terminator — intact so lines are never merged.
func removeSpans(content string, spans []span) (string, bool) {
	if len(spans) == 0 {
		return content, false
	}
	out := make([]byte, 0, len(content))
	pos := 0
	for _, sp := range spans {
		out = append(out, content[pos:sp.start]...)
		end := sp.end
		if lineIsBlank(out) {
			out = trimTrailingLineWhitespace(out)
			end = skipLineTail(content, end)
			if next := skipLineTail(content, end); sp.eatBlank && next > end && strings.TrimSpace(content[end:next]) == "" {
				end = next
			}
		}
		pos = end
	}
	out = append(out, content[pos:]...)
	return string(out), true
}

// lineIsBlank reports whether out has only spaces, tabs or CR since its last newline.
func lineIsBlank(out []byte) bool {
	for i := len(out) - 1; i >= 0 && out[i] != '\n'; i-- {
		if out[i] != ' ' && out[i] != '\t' && out[i] != '\r' {
			return false
		}
	}
	return true
}

// stripScannedBlockComments removes /* ... */ comments in languages without a
// grammar here. It cannot see string literals, so it is only a fallback.
func stripScannedBlockComments(content string) (string, bool) {
	var spans []span
	for i := 0; i+1 < len(content); {
		if content[i] == '/' && content[i+1] == '*' {
			if end := strings.Index(content[i+2:], "*/"); end >= 0 {
				spans = append(spans, span{i, i + 2 + end + 2, false})
				i += 2 + end + 2
				continue
			}
		}
		i++
	}
	return removeSpans(content, spans)
}

// stripPythonDocstrings removes real docstrings: the first statement of a
// module, class or function body when it is a string literal. A docstring that is
// the only statement stays, because removing it would leave an empty body.
func stripPythonDocstrings(content string) (string, bool) {
	tree := parseTree(content, protocol.LangPython)
	if tree == nil {
		return content, false
	}
	defer tree.Close()
	var spans []span
	WalkTree(tree.RootNode(), func(n *sitter.Node) bool {
		var body *sitter.Node
		switch n.Type() {
		case "module":
			body = n
		case "class_definition", "function_definition":
			body = n.ChildByFieldName("body")
		default:
			return true
		}
		if sp, ok := docstringSpan(body); ok {
			spans = append(spans, sp)
		}
		return true
	})
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	return removeSpans(content, spans)
}

func docstringSpan(body *sitter.Node) (span, bool) {
	if body == nil || body.NamedChildCount() < 2 {
		return span{}, false
	}
	var first *sitter.Node
	count := 0
	for i := 0; i < int(body.NamedChildCount()); i++ {
		c := body.NamedChild(i)
		if c.Type() == "comment" {
			continue
		}
		if first == nil {
			first = c
		}
		count++
	}
	if first == nil || count < 2 || first.Type() != "expression_statement" || first.NamedChildCount() != 1 {
		return span{}, false
	}
	if str := first.NamedChild(0); str.Type() == "string" {
		return span{int(str.StartByte()), int(str.EndByte()), false}, true
	}
	return span{}, false
}
