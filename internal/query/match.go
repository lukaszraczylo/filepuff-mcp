package query

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/lukaszraczylo/mcp-filepuff/internal/parser"
	"github.com/lukaszraczylo/mcp-filepuff/internal/util"
	"github.com/lukaszraczylo/mcp-filepuff/pkg/protocol"
	sitter "github.com/smacker/go-tree-sitter"
)

// Validate checks the query without matching. Handlers call it before walking files.
func (q *ASTQuery) Validate() error {
	if q.Pattern == "" {
		return fmt.Errorf("query pattern is required")
	}
	lang := protocol.ParseLanguage(q.Language)
	if lang == "" || lang == protocol.LangUnknown {
		return fmt.Errorf("valid language is required")
	}
	_, err := q.Filters.compile()
	return err
}

type compiledFilters struct {
	nameRe *regexp.Regexp
	QueryFilters
}

func (f QueryFilters) compile() (*compiledFilters, error) {
	cf := &compiledFilters{QueryFilters: f}
	if f.NameMatches != "" {
		re, err := util.CompileRegex(f.NameMatches)
		if err != nil {
			return nil, fmt.Errorf("invalid name_matches regex %q: %w", f.NameMatches, err)
		}
		cf.nameRe = re
	}
	for _, g := range []struct{ field, glob string }{{"in_file", f.InFile}, {"not_in_file", f.NotInFile}} {
		if _, err := path.Match(g.glob, ""); err != nil {
			return nil, fmt.Errorf("invalid %s glob %q: %w", g.field, g.glob, err)
		}
	}
	return cf, nil
}

// fileAllowed applies in_file and not_in_file globs to the slash path and the base name.
func (f *compiledFilters) fileAllowed(filename string) bool {
	if f.InFile != "" && !globMatches(f.InFile, filename) {
		return false
	}
	return f.NotInFile == "" || !globMatches(f.NotInFile, filename)
}

func globMatches(glob, filename string) bool {
	slash := filepath.ToSlash(filename)
	if ok, _ := path.Match(glob, slash); ok {
		return true
	}
	ok, _ := path.Match(glob, path.Base(slash))
	return ok
}

// structuralPattern returns the cached structural form of the query pattern, or nil.
func (m *Matcher) structuralPattern(ctx context.Context, lang protocol.Language, pattern string) *structPattern {
	key := string(lang) + "\x00" + pattern
	m.mu.Lock()
	sp, ok := m.patterns[key]
	m.mu.Unlock()
	if ok {
		return sp
	}
	sp = compileStructural(ctx, m.registry, lang, pattern)
	m.mu.Lock()
	if len(m.patterns) >= maxPatternCache {
		m.patterns = make(map[string]*structPattern)
	}
	m.patterns[key] = sp
	m.mu.Unlock()
	return sp
}

// PatternNotice returns a user-facing notice when the pattern cannot be matched structurally, else "".
func (m *Matcher) PatternNotice(ctx context.Context, query *ASTQuery) string {
	lang := protocol.ParseLanguage(query.Language)
	if query.Pattern == "" || lang == protocol.LangUnknown {
		return ""
	}
	if m.structuralPattern(ctx, lang, query.Pattern) == nil {
		return HeuristicNotice
	}
	return ""
}

// Match executes a query against a parsed tree.
func (m *Matcher) Match(ctx context.Context, query *ASTQuery, tree *sitter.Tree, content []byte, filename string) ([]MatchResult, error) {
	if err := query.Validate(); err != nil {
		return nil, err
	}
	filters, err := query.Filters.compile()
	if err != nil {
		return nil, err
	}
	if !filters.fileAllowed(filename) {
		return nil, nil
	}
	lang := protocol.ParseLanguage(query.Language)

	parsed, err := ParsePattern(query.Pattern)
	if err != nil {
		return nil, fmt.Errorf("invalid pattern: %w", err)
	}
	sp := m.structuralPattern(ctx, lang, query.Pattern)

	var results []MatchResult

	root := tree.RootNode()
	if root == nil {
		return results, nil
	}

	var sm *structMatcher
	var rootType string
	if sp != nil {
		sm = &structMatcher{pat: sp.src, content: content}
		rootType = canonType(sp.root.Type())
		if _, _, isMeta := sm.metaOf(sp.root); isMeta {
			rootType = ""
		}
	}

	parser.WalkTree(root, func(n *sitter.Node) bool {
		select {
		case <-ctx.Done():
			return false
		default:
		}

		var captures map[string]CapturedNode
		var matched bool
		if sm != nil {
			if rootType != "" && canonType(n.Type()) != rootType {
				return true
			}
			b := make(bindings)
			if matched = sm.match(sp.root, n, b); matched {
				captures = b
			}
		} else {
			matched, captures = matchNode(n, parsed, content)
		}
		if !matched || !passesFilters(n, filters, content) {
			return true
		}

		startPoint := n.StartPoint()
		results = append(results, MatchResult{
			Node:     n,
			Captures: captures,
			File:     filename,
			Location: protocol.Location{
				Line:   int(startPoint.Row) + 1,
				Column: int(startPoint.Column) + 1,
			},
			Text:      parser.GetNodeText(n, content),
			Heuristic: sm == nil,
		})
		return true
	})

	return results, nil
}

// matchNode attempts to match a node against a parsed pattern using the keyword heuristic.
func matchNode(node *sitter.Node, pattern *ParsedPattern, content []byte) (bool, map[string]CapturedNode) {
	if node == nil {
		return false, nil
	}

	captures := make(map[string]CapturedNode)
	matched := matchPatternHeuristic(node, pattern, content, captures)

	return matched, captures
}

// matchPatternHeuristic matches on node type from pattern keywords. It is the fallback
// for patterns that do not parse as code.
func matchPatternHeuristic(node *sitter.Node, pattern *ParsedPattern, content []byte, captures map[string]CapturedNode) bool {
	patternLower := strings.ToLower(pattern.Original)
	nodeType := node.Type()

	if strings.Contains(patternLower, "func ") || strings.Contains(patternLower, "function ") {
		if nodeType != "function_declaration" && nodeType != "method_declaration" && nodeType != "function_definition" {
			return false
		}
		extractFunctionCaptures(node, pattern.Captures, content, captures)
		return true
	}

	if strings.Contains(patternLower, "class ") {
		if nodeType != "class_declaration" && nodeType != "class_definition" {
			return false
		}
		extractClassCaptures(node, pattern.Captures, content, captures)
		return true
	}

	if (strings.Contains(patternLower, "struct ") || strings.Contains(patternLower, "type ")) && strings.Contains(patternLower, "struct") {
		if nodeType != "type_declaration" && nodeType != "struct_specifier" {
			return false
		}
		extractStructCaptures(node, pattern.Captures, content, captures)
		return true
	}

	if strings.Contains(patternLower, "interface ") {
		if nodeType != "interface_declaration" && nodeType != "type_declaration" {
			return false
		}
		extractInterfaceCaptures(node, pattern.Captures, content, captures)
		return true
	}

	return false
}

// nodeNameNode returns the identifier node naming n, looking through Go's type_declaration to its type_spec.
func nodeNameNode(n *sitter.Node) *sitter.Node {
	if name := n.ChildByFieldName("name"); name != nil {
		return name
	}
	if n.Type() == "type_declaration" {
		for i := 0; i < int(n.NamedChildCount()); i++ {
			if child := n.NamedChild(i); child != nil && child.Type() == "type_spec" {
				return child.ChildByFieldName("name")
			}
		}
	}
	return nil
}

// nodeName returns the declared name of n, or "" when it has none.
func nodeName(n *sitter.Node, content []byte) string {
	if name := nodeNameNode(n); name != nil {
		return parser.GetNodeText(name, content)
	}
	return ""
}

// passesFilters checks if a node passes the name and kind filters.
func passesFilters(node *sitter.Node, filters *compiledFilters, content []byte) bool {
	if filters.nameRe != nil || filters.NameExact != "" {
		name := nodeName(node, content)
		if name == "" {
			return false
		}
		if filters.nameRe != nil && !filters.nameRe.MatchString(name) {
			return false
		}
		if filters.NameExact != "" && name != filters.NameExact {
			return false
		}
	}

	if len(filters.KindIn) > 0 {
		found := false
		for _, kind := range filters.KindIn {
			if node.Type() == kind {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}

	return true
}
