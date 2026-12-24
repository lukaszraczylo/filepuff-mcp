// Package parser provides skeleton rendering for source files.
package parser

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/lukaszraczylo/mcp-filepuff/pkg/protocol"
	sitter "github.com/smacker/go-tree-sitter"
)

// SkeletonFile returns a skeleton representation of the file: top-level declarations
// with signatures and doc-comments intact, but function/method bodies replaced with
// a language-appropriate placeholder.
//
// Supported: go, typescript, javascript, python, rust.
// Other languages fall back to symbols_only (AST summary text).
// Returns (skeletonText, isFullSkeleton, error).
func SkeletonFile(ctx context.Context, reg *Registry, filename string, content []byte) (string, bool, error) {
	result, err := reg.Parse(ctx, filename, content)
	if err != nil {
		return "", false, err
	}
	lang := protocol.DetectLanguage(filename)

	switch lang {
	case protocol.LangGo:
		return skeletonGo(result.Tree, content), true, nil
	case protocol.LangTypeScript, protocol.LangJavaScript:
		return skeletonTS(result.Tree, content), true, nil
	case protocol.LangPython:
		return skeletonPython(result.Tree, content), true, nil
	case protocol.LangRust:
		return skeletonRust(result.Tree, content), true, nil
	default:
		// TODO: skeleton for c, cpp, elixir, html, vue — fall back to symbols_only
		syms := ExtractSymbols(result.Tree, content, lang, filename)
		return renderSymbolsOnly(syms, lang), false, nil
	}
}

// renderSymbolsOnly renders a compact symbol list (fallback for unsupported
// languages). It deliberately does not fabricate "<source line> { ... }" output:
// the raw start line plus a guessed brace is wrong for brace-less languages (e.g.
// Elixir's "def f do", HTML) and only wastes tokens. The output is not valid
// source, so it drops "// " comment framing and uses a dense "kind name :line"
// form to minimise tokens. The symbol list (kind, name, line, doc) is accurate.
func renderSymbolsOnly(syms []protocol.Symbol, lang protocol.Language) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "symbols only (no skeleton for %s):\n", lang)
	for _, s := range syms {
		fmt.Fprintf(&sb, "%s %s :%d\n", s.Kind, s.Name, s.Location.Line)
		if s.Doc != "" {
			fmt.Fprintf(&sb, "  doc: %s\n", s.Doc)
		}
	}
	return sb.String()
}

// elidedBody is the placeholder that replaces a function body.
const elidedBody = "{ ... }"

// skeleton renders source with bodies elided. It keeps the blank lines of the
// source between items, at most one at a time.
type skeleton struct {
	content []byte
}

func (k skeleton) text(n *sitter.Node) string {
	return strings.TrimRight(string(k.content[n.StartByte():n.EndByte()]), "\r\n")
}

// head returns the source from the start of n up to the start of body, without
// trailing whitespace.
func (k skeleton) head(n, body *sitter.Node) string {
	return strings.TrimRight(string(k.content[n.StartByte():body.StartByte()]), " \t\r\n")
}

// indent returns the leading whitespace of the line n starts on, or "" when
// code precedes n on that line.
func (k skeleton) indent(n *sitter.Node) string {
	start := int(n.StartByte())
	lineStart := start
	for lineStart > 0 && k.content[lineStart-1] != '\n' {
		lineStart--
	}
	prefix := string(k.content[lineStart:start])
	if strings.TrimLeft(prefix, " \t") != "" {
		return ""
	}
	return prefix
}

// items writes the named children of parent, each rendered by render.
func (k skeleton) items(sb *strings.Builder, parent *sitter.Node, render func(*sitter.Node) string) {
	var prev *sitter.Node
	for i := 0; i < int(parent.NamedChildCount()); i++ {
		child := parent.NamedChild(i)
		if child == nil {
			continue
		}
		if prev != nil {
			switch gap := int(child.StartPoint().Row) - k.endRow(prev); {
			case gap <= 0:
				sb.WriteString(" ")
			case gap > 1:
				sb.WriteString("\n\n")
			default:
				sb.WriteString("\n")
			}
		}
		if prev == nil || int(child.StartPoint().Row) > k.endRow(prev) {
			sb.WriteString(k.indent(child))
		}
		sb.WriteString(render(child))
		prev = child
	}
	if prev != nil {
		sb.WriteString("\n")
	}
}

// endRow returns the last row n occupies. A node that ends with a newline (Rust
// line comments) does not occupy the row after it.
func (k skeleton) endRow(n *sitter.Node) int {
	row := int(n.EndPoint().Row)
	if n.EndByte() > n.StartByte() && k.content[n.EndByte()-1] == '\n' {
		row--
	}
	return row
}

// block renders "header {", the rendered children of body, and a closing brace.
func (k skeleton) block(n, body *sitter.Node, render func(*sitter.Node) string) string {
	var sb strings.Builder
	sb.WriteString(k.head(n, body))
	if body.NamedChildCount() == 0 {
		return sb.String() + " {}"
	}
	sb.WriteString(" {\n")
	k.items(&sb, body, render)
	sb.WriteString(k.indent(n))
	sb.WriteString("}")
	return sb.String()
}

// fn renders a signature followed by the elided body.
func (k skeleton) fn(n, body *sitter.Node) string {
	return k.head(n, body) + " " + elidedBody
}

// replaceBodies renders n with each function body of the given node types
// replaced by the placeholder.
func (k skeleton) replaceBodies(n *sitter.Node, fnTypes ...string) string {
	var ranges [][2]uint32
	WalkTree(n, func(c *sitter.Node) bool {
		if slices.Contains(fnTypes, c.Type()) {
			if body := c.ChildByFieldName("body"); body != nil && body.Type() == "statement_block" {
				ranges = append(ranges, [2]uint32{body.StartByte(), body.EndByte()})
				return false
			}
		}
		return true
	})
	var sb strings.Builder
	pos := n.StartByte()
	for _, r := range ranges {
		sb.Write(k.content[pos:r[0]])
		sb.WriteString(elidedBody)
		pos = r[1]
	}
	sb.Write(k.content[pos:n.EndByte()])
	return sb.String()
}

func renderSkeleton(tree *sitter.Tree, content []byte, rootRender func(k skeleton, n *sitter.Node) string) string {
	if tree == nil {
		return string(content)
	}
	k := skeleton{content: content}
	var sb strings.Builder
	k.items(&sb, tree.RootNode(), func(n *sitter.Node) string { return rootRender(k, n) })
	return sb.String()
}

// ---- Go skeleton ----

func skeletonGo(tree *sitter.Tree, content []byte) string {
	return renderSkeleton(tree, content, func(k skeleton, n *sitter.Node) string {
		switch n.Type() {
		case "function_declaration", "method_declaration":
			if body := n.ChildByFieldName("body"); body != nil {
				return k.fn(n, body)
			}
		}
		return k.text(n)
	})
}

// ---- TypeScript / JavaScript skeleton ----

func skeletonTS(tree *sitter.Tree, content []byte) string {
	return renderSkeleton(tree, content, func(k skeleton, n *sitter.Node) string { return k.ts(n) })
}

func (k skeleton) ts(n *sitter.Node) string {
	switch n.Type() {
	case "export_statement":
		if decl := n.ChildByFieldName("declaration"); decl != nil {
			return string(k.content[n.StartByte():decl.StartByte()]) + k.ts(decl)
		}
		if val := n.ChildByFieldName("value"); val != nil {
			return string(k.content[n.StartByte():val.StartByte()]) + k.ts(val)
		}
	case "function_declaration", "generator_function_declaration", "function_expression", "arrow_function":
		if body := n.ChildByFieldName("body"); body != nil && body.Type() == "statement_block" {
			return k.fn(n, body)
		}
	case "class_declaration", "abstract_class_declaration", "class":
		if body := n.ChildByFieldName("body"); body != nil && body.Type() == "class_body" {
			return k.block(n, body, k.ts)
		}
	case "method_definition":
		if body := n.ChildByFieldName("body"); body != nil {
			return k.fn(n, body)
		}
	case "expression_statement":
		if n.NamedChildCount() == 1 {
			if c := n.NamedChild(0); c.Type() == "internal_module" || c.Type() == "module" {
				return k.ts(c)
			}
		}
	case "internal_module", "module":
		if body := n.ChildByFieldName("body"); body != nil {
			return k.block(n, body, k.ts)
		}
	case "lexical_declaration", "variable_declaration", "public_field_definition":
		return k.replaceBodies(n, "arrow_function", "function_expression", "function")
	}
	return k.text(n)
}

// ---- Python skeleton ----

const pythonBodyIndent = "    "

func skeletonPython(tree *sitter.Tree, content []byte) string {
	return renderSkeleton(tree, content, func(k skeleton, n *sitter.Node) string { return k.python(n) })
}

func (k skeleton) python(n *sitter.Node) string {
	switch n.Type() {
	case "decorated_definition":
		def := n.ChildByFieldName("definition")
		if def == nil {
			return k.text(n)
		}
		decorators := strings.TrimRight(string(k.content[n.StartByte():def.StartByte()]), " \t\r\n")
		return decorators + "\n" + k.indent(n) + k.python(def)
	case "function_definition":
		if body := n.ChildByFieldName("body"); body != nil {
			return k.head(n, body) + "\n" + k.pythonBodyIndent(n, body) + "..."
		}
	case "class_definition":
		body := n.ChildByFieldName("body")
		if body == nil {
			return k.text(n)
		}
		var sb strings.Builder
		sb.WriteString(k.head(n, body))
		sb.WriteString("\n")
		if body.StartPoint().Row == n.StartPoint().Row {
			sb.WriteString(k.indent(n) + pythonBodyIndent)
		}
		k.items(&sb, body, k.python)
		return strings.TrimRight(sb.String(), "\n")
	}
	return k.text(n)
}

func (k skeleton) pythonBodyIndent(n, body *sitter.Node) string {
	if body.StartPoint().Row != n.StartPoint().Row {
		if first := body.NamedChild(0); first != nil {
			if ind := k.indent(first); ind != "" {
				return ind
			}
		}
	}
	return k.indent(n) + pythonBodyIndent
}

// ---- Rust skeleton ----

func skeletonRust(tree *sitter.Tree, content []byte) string {
	return renderSkeleton(tree, content, func(k skeleton, n *sitter.Node) string { return k.rust(n) })
}

func (k skeleton) rust(n *sitter.Node) string {
	switch n.Type() {
	case "function_item":
		if body := n.ChildByFieldName("body"); body != nil {
			return k.fn(n, body)
		}
	case "impl_item", "trait_item", "mod_item":
		if body := n.ChildByFieldName("body"); body != nil && body.Type() == "declaration_list" {
			return k.block(n, body, k.rust)
		}
	}
	return k.text(n)
}
