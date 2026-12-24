package query

import (
	"context"
	"regexp"
	"sort"
	"strings"

	"github.com/lukaszraczylo/mcp-filepuff/internal/parser"
	"github.com/lukaszraczylo/mcp-filepuff/pkg/protocol"
	sitter "github.com/smacker/go-tree-sitter"
)

const (
	singlePlaceholder = "__mvs_"
	multiPlaceholder  = "__mvm_"
	wildcardName      = "_"
	patternFilePrefix = "pattern"
	maxPatternCache   = 64

	// HeuristicNotice is appended to formatted output when a pattern fell back to keyword matching.
	HeuristicNotice = "[notice: pattern could not be parsed as code, so the keyword heuristic was used instead of structural matching]"
)

var (
	metavarRe     = regexp.MustCompile(`\$\$\$([A-Za-z_][A-Za-z0-9_]*)?|\$([A-Za-z_][A-Za-z0-9_]*)`)
	placeholderRe = regexp.MustCompile(`^(__mv[sm]_)([A-Za-z0-9_]*)$`)

	// optionalFields may be absent from a pattern while present in the candidate.
	optionalFields = map[string]bool{
		"result": true, "receiver": true, "return_type": true,
		"type_parameters": true, "body": true,
	}

	// emptyContainers match any container of the same type when the pattern holds none.
	emptyContainers = map[string]bool{
		"block": true, "statement_block": true, "declaration_list": true,
		"field_declaration_list": true, "compound_statement": true,
		"class_body": true,
	}

	rootTypes = map[string]bool{
		"source_file": true, "module": true, "program": true, "translation_unit": true,
	}

	typeAliases = map[string]string{"method_declaration": "function_declaration"}
)

type wrapper struct{ prefix, suffix string }

func wrappersFor(lang protocol.Language) []wrapper {
	switch lang {
	case protocol.LangGo:
		return []wrapper{{"package p\n", ""}, {"package p\nfunc _() {\n", "\n}"}}
	case protocol.LangC, protocol.LangCpp:
		return []wrapper{{}, {"void _(void) {\n", "\n}"}}
	case protocol.LangRust:
		return []wrapper{{}, {"fn _() {\n", "\n}"}}
	default:
		return []wrapper{{}}
	}
}

// structPattern is a pattern parsed with the target language's grammar.
type structPattern struct {
	tree *sitter.Tree
	root *sitter.Node
	src  []byte
}

// compileStructural parses pattern with the grammar of lang. It returns nil when no wrapping parses cleanly.
func compileStructural(ctx context.Context, reg *parser.Registry, lang protocol.Language, pattern string) *structPattern {
	if reg == nil {
		return nil
	}
	exts := protocol.LanguageExtensions(lang)
	if len(exts) == 0 {
		return nil
	}
	sub := metavarRe.ReplaceAllStringFunc(pattern, func(s string) string {
		m := metavarRe.FindStringSubmatch(s)
		if strings.HasPrefix(s, "$$$") {
			return multiPlaceholder + m[1]
		}
		return singlePlaceholder + m[2]
	})
	trimmed := strings.TrimSpace(sub)
	if trimmed == "" {
		return nil
	}
	lead := len(sub) - len(strings.TrimLeft(sub, " \t\r\n"))

	for _, w := range wrappersFor(lang) {
		src := []byte(w.prefix + sub + w.suffix)
		res, err := reg.Parse(ctx, patternFilePrefix+exts[0], src)
		if err != nil || res.Tree == nil {
			continue
		}
		root := res.Tree.RootNode()
		if root == nil || root.HasError() {
			continue
		}
		start := uint32(len(w.prefix) + lead)
		node := findExact(root, start, start+uint32(len(trimmed)))
		if node == nil || rootTypes[node.Type()] {
			continue
		}
		return &structPattern{tree: res.Tree, root: node, src: src}
	}
	return nil
}

// findExact returns the innermost node spanning exactly [s, e).
func findExact(root *sitter.Node, s, e uint32) *sitter.Node {
	var found *sitter.Node
	for n := root; n != nil; {
		if n.StartByte() == s && n.EndByte() == e {
			found = n
		}
		var next *sitter.Node
		for i := 0; i < int(n.ChildCount()); i++ {
			if c := n.Child(i); c.StartByte() <= s && c.EndByte() >= e {
				next = c
				break
			}
		}
		n = next
	}
	return found
}

type bindings map[string]CapturedNode

func (b bindings) restore(snap bindings) {
	for k := range b {
		delete(b, k)
	}
	for k, v := range snap {
		b[k] = v
	}
}

func (b bindings) clone() bindings {
	out := make(bindings, len(b))
	for k, v := range b {
		out[k] = v
	}
	return out
}

type structMatcher struct {
	pat     []byte
	content []byte
}

type childRef struct {
	node  *sitter.Node
	field string
}

func canonType(t string) string {
	if a, ok := typeAliases[t]; ok {
		return a
	}
	return t
}

// metaOf reports whether p is a metavariable placeholder and which kind.
func (sm *structMatcher) metaOf(p *sitter.Node) (name string, multi, ok bool) {
	m := placeholderRe.FindStringSubmatch(parser.GetNodeText(p, sm.pat))
	if m == nil {
		return "", false, false
	}
	return m[2], m[1] == multiPlaceholder, true
}

func (sm *structMatcher) text(n *sitter.Node) string { return parser.GetNodeText(n, sm.content) }

func (sm *structMatcher) bind(b bindings, name string, nodes []*sitter.Node) bool {
	if name == "" || name == wildcardName {
		return true
	}
	text := ""
	if len(nodes) > 0 {
		text = string(sm.content[nodes[0].StartByte():nodes[len(nodes)-1].EndByte()])
	}
	if prev, ok := b[name]; ok {
		return prev.Text == text
	}
	b[name] = CapturedNode{Text: text, Nodes: nodes}
	return true
}

func (sm *structMatcher) match(p, c *sitter.Node, b bindings) bool {
	if name, multi, ok := sm.metaOf(p); ok {
		if multi {
			return sm.bind(b, name, []*sitter.Node{c})
		}
		return c.IsNamed() && sm.bind(b, name, []*sitter.Node{c})
	}
	if canonType(p.Type()) != canonType(c.Type()) {
		return false
	}
	if p.ChildCount() == 0 {
		return sm.text(c) == parser.GetNodeText(p, sm.pat)
	}
	if p.NamedChildCount() == 0 && emptyContainers[p.Type()] {
		return true
	}
	pc := sm.children(p, nil)
	present := make(map[string]bool, len(pc))
	for _, ch := range pc {
		if ch.field != "" {
			present[ch.field] = true
		}
	}
	cc := sm.children(c, func(ch childRef) bool {
		return optionalFields[ch.field] && !present[ch.field]
	})
	return sm.matchSeq(pc, cc, 0, 0, b)
}

// children lists n's children without comments and without those drop selects.
func (sm *structMatcher) children(n *sitter.Node, drop func(childRef) bool) []childRef {
	out := make([]childRef, 0, n.ChildCount())
	for i := 0; i < int(n.ChildCount()); i++ {
		ch := childRef{node: n.Child(i), field: n.FieldNameForChild(i)}
		if ch.node.Type() == "comment" || (drop != nil && drop(ch)) {
			continue
		}
		out = append(out, ch)
	}
	return out
}

func (sm *structMatcher) matchSeq(pc, cc []childRef, i, j int, b bindings) bool {
	if i == len(pc) {
		return j == len(cc)
	}
	snap := b.clone()
	if name, multi, ok := sm.metaOf(pc[i].node); ok && multi {
		for k := j; k <= len(cc); k++ {
			nodes := make([]*sitter.Node, 0, k-j)
			for _, ch := range cc[j:k] {
				nodes = append(nodes, ch.node)
			}
			if sm.bind(b, name, nodes) && sm.matchSeq(pc, cc, i+1, k, b) {
				return true
			}
			b.restore(snap)
		}
		return false
	}
	if j == len(cc) {
		return false
	}
	if sm.match(pc[i].node, cc[j].node, b) && sm.matchSeq(pc, cc, i+1, j+1, b) {
		return true
	}
	b.restore(snap)
	return false
}

// capturesInOrder returns capture names sorted by source position, then name.
func capturesInOrder(caps map[string]CapturedNode) []string {
	names := make([]string, 0, len(caps))
	for n := range caps {
		names = append(names, n)
	}
	pos := func(n string) uint32 {
		if nodes := caps[n].Nodes; len(nodes) > 0 {
			return nodes[0].StartByte()
		}
		return ^uint32(0)
	}
	sort.Slice(names, func(a, c int) bool {
		pa, pc := pos(names[a]), pos(names[c])
		if pa != pc {
			return pa < pc
		}
		return names[a] < names[c]
	})
	return names
}
