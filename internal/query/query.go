// Package query implements a hybrid AST query language with pattern matching.
package query

import (
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/lukaszraczylo/mcp-filepuff/internal/parser"
	"github.com/lukaszraczylo/mcp-filepuff/internal/util"
	"github.com/lukaszraczylo/mcp-filepuff/pkg/protocol"
	sitter "github.com/smacker/go-tree-sitter"
)

// ASTQuery defines a query for matching AST patterns.
type ASTQuery struct {
	Pattern  string       `json:"pattern"`  // code pattern with $VAR placeholders
	Language string       `json:"language"` // required
	Filters  QueryFilters `json:"filters,omitempty"`
}

// QueryFilters provide additional filtering criteria.
type QueryFilters struct {
	NameMatches string   `json:"name_matches,omitempty"`
	NameExact   string   `json:"name_exact,omitempty"`
	InFile      string   `json:"in_file,omitempty"`
	NotInFile   string   `json:"not_in_file,omitempty"`
	KindIn      []string `json:"kind_in,omitempty"`
}

// MatchResult represents a single match from a query.
type MatchResult struct {
	Node     *sitter.Node
	Captures map[string]CapturedNode
	File     string
	Text     string
	Location protocol.Location
	// Heuristic is true when the keyword fallback matched instead of structural matching.
	Heuristic bool
}

// CapturedNode represents a captured node or nodes.
type CapturedNode struct {
	Text  string
	Nodes []*sitter.Node
}

// CaptureType indicates the type of capture.
type CaptureType int

const (
	CaptureSingle   CaptureType = iota // $NAME - single node
	CaptureMultiple                    // $$$NAME - multiple nodes
	CaptureWildcard                    // $_ - wildcard (don't capture)
)

// Capture represents a placeholder in a pattern.
type Capture struct {
	Name     string
	Type     CaptureType
	Position int // position in the pattern
}

// ParsedPattern represents a parsed code pattern.
type ParsedPattern struct {
	Original string
	Template string
	Captures []Capture
}

var (
	patternMultiRe    = regexp.MustCompile(`\$\$\$([A-Za-z_][A-Za-z0-9_]*)`)
	patternWildcardRe = regexp.MustCompile(`\$_`)
	patternSingleRe   = regexp.MustCompile(`\$([A-Za-z_][A-Za-z0-9_]*)`)
)

// Matcher performs AST pattern matching.
type Matcher struct {
	registry *parser.Registry
	patterns map[string]*structPattern
	mu       sync.Mutex
}

// NewMatcher creates a new pattern matcher.
func NewMatcher(registry *parser.Registry) *Matcher {
	return &Matcher{registry: registry, patterns: make(map[string]*structPattern)}
}

// ParsePattern parses a pattern string and extracts captures.
func ParsePattern(pattern string) (*ParsedPattern, error) {
	if pattern == "" {
		return nil, fmt.Errorf("empty pattern")
	}

	var captures []Capture
	template := pattern
	captureID := 0

	// Find all captures: $$$ (multi), $_ (wildcard), $NAME (single)
	// Order matters: check $$$ first

	// Extract multi-node captures ($$$NAME)
	for _, match := range patternMultiRe.FindAllStringSubmatchIndex(pattern, -1) {
		name := pattern[match[2]:match[3]]
		captures = append(captures, Capture{
			Name:     name,
			Type:     CaptureMultiple,
			Position: match[0],
		})
	}

	// Replace multi-captures with placeholder identifiers
	template = patternMultiRe.ReplaceAllStringFunc(template, func(s string) string {
		captureID++
		return fmt.Sprintf("__multi_%d__", captureID)
	})

	// Extract wildcards ($_)
	for _, match := range patternWildcardRe.FindAllStringIndex(pattern, -1) {
		captures = append(captures, Capture{
			Name:     "_",
			Type:     CaptureWildcard,
			Position: match[0],
		})
	}

	// Replace wildcards with placeholder identifiers
	template = patternWildcardRe.ReplaceAllStringFunc(template, func(s string) string {
		captureID++
		return fmt.Sprintf("__wild_%d__", captureID)
	})

	// Extract single-node captures ($NAME) - exclude those that are part of $$$NAME
	// Check which $NAME patterns are not preceded by $$
	remaining := template
	for _, match := range patternSingleRe.FindAllStringSubmatchIndex(remaining, -1) {
		name := remaining[match[2]:match[3]]
		// Skip if this looks like our placeholder
		if strings.HasPrefix(name, "_multi_") || strings.HasPrefix(name, "_wild_") {
			continue
		}
		captures = append(captures, Capture{
			Name:     name,
			Type:     CaptureSingle,
			Position: match[0],
		})
	}

	// Replace single captures with placeholder identifiers
	template = patternSingleRe.ReplaceAllStringFunc(template, func(s string) string {
		name := strings.TrimPrefix(s, "$")
		if strings.HasPrefix(name, "_multi_") || strings.HasPrefix(name, "_wild_") {
			return s // keep our placeholders as is
		}
		captureID++
		return fmt.Sprintf("__single_%d__", captureID)
	})

	return &ParsedPattern{
		Original: pattern,
		Captures: captures,
		Template: template,
	}, nil
}

// extractFunctionCaptures extracts captures from a function node.
func extractFunctionCaptures(node *sitter.Node, capturesDef []Capture, content []byte, captures map[string]CapturedNode) {
	for _, cap := range capturesDef {
		switch cap.Name {
		case "NAME", "name":
			if nameNode := node.ChildByFieldName("name"); nameNode != nil {
				captures[cap.Name] = CapturedNode{
					Nodes: []*sitter.Node{nameNode},
					Text:  parser.GetNodeText(nameNode, content),
				}
			}
		case "ARGS", "args", "PARAMS", "params":
			if paramsNode := node.ChildByFieldName("parameters"); paramsNode != nil {
				var paramNodes []*sitter.Node
				for i := 0; i < int(paramsNode.NamedChildCount()); i++ {
					paramNodes = append(paramNodes, paramsNode.NamedChild(i))
				}
				captures[cap.Name] = CapturedNode{
					Nodes: paramNodes,
					Text:  parser.GetNodeText(paramsNode, content),
				}
			}
		case "BODY", "body":
			if bodyNode := node.ChildByFieldName("body"); bodyNode != nil {
				captures[cap.Name] = CapturedNode{
					Nodes: []*sitter.Node{bodyNode},
					Text:  parser.GetNodeText(bodyNode, content),
				}
			}
		case "RETURN", "return", "RESULT", "result":
			if resultNode := node.ChildByFieldName("result"); resultNode != nil {
				captures[cap.Name] = CapturedNode{
					Nodes: []*sitter.Node{resultNode},
					Text:  parser.GetNodeText(resultNode, content),
				}
			}
		}
	}
}

// extractClassCaptures extracts captures from a class node.
func extractClassCaptures(node *sitter.Node, capturesDef []Capture, content []byte, captures map[string]CapturedNode) {
	for _, cap := range capturesDef {
		switch cap.Name {
		case "NAME", "name":
			if nameNode := node.ChildByFieldName("name"); nameNode != nil {
				captures[cap.Name] = CapturedNode{
					Nodes: []*sitter.Node{nameNode},
					Text:  parser.GetNodeText(nameNode, content),
				}
			}
		case "BODY", "body":
			if bodyNode := node.ChildByFieldName("body"); bodyNode != nil {
				captures[cap.Name] = CapturedNode{
					Nodes: []*sitter.Node{bodyNode},
					Text:  parser.GetNodeText(bodyNode, content),
				}
			}
		case "EXTENDS", "extends", "SUPERCLASS", "superclass":
			if extendsNode := node.ChildByFieldName("superclass"); extendsNode != nil {
				captures[cap.Name] = CapturedNode{
					Nodes: []*sitter.Node{extendsNode},
					Text:  parser.GetNodeText(extendsNode, content),
				}
			}
		}
	}
}

// extractStructCaptures extracts captures from a struct node.
func extractStructCaptures(node *sitter.Node, capturesDef []Capture, content []byte, captures map[string]CapturedNode) {
	for _, cap := range capturesDef {
		switch cap.Name {
		case "NAME", "name":
			if nameNode := nodeNameNode(node); nameNode != nil {
				captures[cap.Name] = CapturedNode{
					Nodes: []*sitter.Node{nameNode},
					Text:  parser.GetNodeText(nameNode, content),
				}
			}
		case "FIELDS", "fields", "BODY", "body":
			if bodyNode := node.ChildByFieldName("body"); bodyNode != nil {
				captures[cap.Name] = CapturedNode{
					Nodes: []*sitter.Node{bodyNode},
					Text:  parser.GetNodeText(bodyNode, content),
				}
			}
		}
	}
}

// extractInterfaceCaptures extracts captures from an interface node.
func extractInterfaceCaptures(node *sitter.Node, capturesDef []Capture, content []byte, captures map[string]CapturedNode) {
	for _, cap := range capturesDef {
		switch cap.Name {
		case "NAME", "name":
			if nameNode := node.ChildByFieldName("name"); nameNode != nil {
				captures[cap.Name] = CapturedNode{
					Nodes: []*sitter.Node{nameNode},
					Text:  parser.GetNodeText(nameNode, content),
				}
			}
		case "BODY", "body", "METHODS", "methods":
			if bodyNode := node.ChildByFieldName("body"); bodyNode != nil {
				captures[cap.Name] = CapturedNode{
					Nodes: []*sitter.Node{bodyNode},
					Text:  parser.GetNodeText(bodyNode, content),
				}
			}
		}
	}
}

// FormatResults formats match results for display (backward-compat wrapper, verbose mode).
func FormatResults(results []MatchResult, maxResults int) string {
	return FormatResultsWithOptions(results, maxResults, "verbose", 0)
}

// FormatResultsWithOptions formats match results with configurable output format.
// format: "verbose" (default) | "compact" | "location"
// offset: skip this many results before rendering (used for cursor pagination).
// verbose: opt-in variadic — pass true to restore "Found N match(es):" preamble (v1 behaviour).
// When results are truncated it emits a bare "[remaining: N]" hint; callers that
// have a pagination cursor should use FormatResultsWithCursor to emit the full line.
func FormatResultsWithOptions(results []MatchResult, maxResults int, format string, offset int, verbose ...bool) string {
	return formatResults(results, maxResults, format, offset, len(verbose) > 0 && verbose[0], "")
}

// FormatResultsWithCursor is like FormatResultsWithOptions but, when results are
// truncated, appends cursorLine verbatim instead of the bare "[remaining: N]"
// hint. This lets the caller pass a fully-formed "[cursor: ..., remaining: N]"
// footer without string-replacing a placeholder. If cursorLine is empty it
// behaves like FormatResultsWithOptions.
func FormatResultsWithCursor(results []MatchResult, maxResults int, format string, offset int, verbose bool, cursorLine string) string {
	return formatResults(results, maxResults, format, offset, verbose, cursorLine)
}

// formatResults is the shared implementation. cursorLine, when non-empty, is
// emitted in place of the "[remaining: N]" hint on truncation.
func formatResults(results []MatchResult, maxResults int, format string, offset int, verbose bool, cursorLine string) string {
	if len(results) == 0 {
		return "No matches found."
	}

	// Apply offset (pagination skip).
	if offset > 0 {
		if offset >= len(results) {
			return fmt.Sprintf("No matches at offset %d: only %d match(es) in total.", offset, len(results))
		}
		results = results[offset:]
	}

	// Determine how many to render and whether more remain.
	renderCount := len(results)
	remaining := 0
	if maxResults > 0 && renderCount > maxResults {
		remaining = renderCount - maxResults
		renderCount = maxResults
	}

	var sb strings.Builder

	// Emit preamble only when verbose=true is explicitly passed (opt-in, default off).
	if verbose {
		fmt.Fprintf(&sb, "Found %d match(es):\n", renderCount)
	}

	switch format {
	case "compact":
		for i := 0; i < renderCount; i++ {
			r := results[i]
			firstLine := firstLineOf(r.Text, 80)
			if !verbose {
				fmt.Fprintf(&sb, "%s:%d %s\n", r.File, r.Location.Line, firstLine)
				continue
			}
			nodeType := "unknown"
			if r.Node != nil {
				nodeType = r.Node.Type()
			}
			fmt.Fprintf(&sb, "%s:%d (%s) %s\n", r.File, r.Location.Line, nodeType, firstLine)
		}

	case "location":
		for i := 0; i < renderCount; i++ {
			r := results[i]
			fmt.Fprintf(&sb, "%s:%d\n", r.File, r.Location.Line)
		}

	default: // "verbose"
		for i := 0; i < renderCount; i++ {
			r := results[i]
			nodeType := "unknown"
			if r.Node != nil {
				nodeType = r.Node.Type()
			}
			fmt.Fprintf(&sb, "**%s:%d** (%s)\n", r.File, r.Location.Line, nodeType)

			// Truncate very long text
			text := r.Text
			if len(text) > 500 {
				text = text[:util.RuneBoundary(text, 500)] + "..."
			}
			sb.WriteString("```\n")
			sb.WriteString(text)
			sb.WriteString("\n```\n")

			// Show captures
			if len(r.Captures) > 0 {
				sb.WriteString("Captures: ")
				for i, name := range capturesInOrder(r.Captures) {
					if i > 0 {
						sb.WriteString(", ")
					}
					capText := r.Captures[name].Text
					if len(capText) > 50 {
						capText = capText[:util.RuneBoundary(capText, 50)] + "..."
					}
					fmt.Fprintf(&sb, "$%s=%s", name, capText)
				}
				sb.WriteString("\n")
			}
			sb.WriteString("\n")
		}
	}

	if remaining > 0 {
		if cursorLine != "" {
			// Caller supplied a fully-formed "[cursor: ..., remaining: N]" footer.
			sb.WriteString(strings.TrimRight(cursorLine, "\n"))
			sb.WriteByte('\n')
		} else {
			fmt.Fprintf(&sb, "[remaining: %d]\n", remaining)
		}
	}

	for _, r := range results {
		if r.Heuristic {
			sb.WriteString(HeuristicNotice + "\n")
			break
		}
	}

	return sb.String()
}

// firstLineOf returns the first non-empty line of s, trimmed and capped at maxLen chars.
func firstLineOf(s string, maxLen int) string {
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if len(line) > maxLen {
			return line[:util.RuneBoundary(line, maxLen-1)] + "…"
		}
		return line
	}
	return ""
}
