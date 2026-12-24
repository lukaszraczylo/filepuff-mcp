// Package parser provides Tree-sitter based parsing for multiple languages.
package parser

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cespare/xxhash/v2"
	lru "github.com/hashicorp/golang-lru/v2"
	sitter "github.com/smacker/go-tree-sitter"
	"github.com/smacker/go-tree-sitter/c"
	"github.com/smacker/go-tree-sitter/cpp"
	"github.com/smacker/go-tree-sitter/elixir"
	"github.com/smacker/go-tree-sitter/golang"
	"github.com/smacker/go-tree-sitter/html"
	"github.com/smacker/go-tree-sitter/javascript"
	"github.com/smacker/go-tree-sitter/python"
	"github.com/smacker/go-tree-sitter/rust"
	"github.com/smacker/go-tree-sitter/typescript/tsx"
	"github.com/smacker/go-tree-sitter/typescript/typescript"

	"github.com/lukaszraczylo/mcp-filepuff/pkg/errors"
	"github.com/lukaszraczylo/mcp-filepuff/pkg/protocol"
)

// maxFileSize is the default maximum file size we'll parse (10MB).
const maxFileSize = 10 * 1024 * 1024

// langTSX is an internal grammar key: TSX files report LangTypeScript but need
// the TSX grammar, which accepts JSX.
const langTSX protocol.Language = "tsx"

// Registry manages Tree-sitter parsers for different languages.
type Registry struct {
	parsers      map[protocol.Language]*sitter.Parser
	cache        *lru.Cache[string, *CachedTree]
	maxParseSize int64
	mu           sync.RWMutex
	parserMu     sync.Map // per-language mutexes for parse serialization
	closed       bool     // Indicates if the registry has been closed

	// Cache metrics (atomic for thread-safety)
	cacheHits   atomic.Int64
	cacheMisses atomic.Int64

	// Parse duration tracking
	totalParseTime    atomic.Int64 // nanoseconds
	parseCount        atomic.Int64
	lastParseDuration atomic.Int64 // nanoseconds
}

// CachedTree stores a parsed tree with its metadata.
// Content is not stored to reduce memory usage. Syntax errors are a pure
// function of the tree (extractErrors ignores content), so they are cached
// alongside it to avoid re-walking the whole tree on every cache hit.
type CachedTree struct {
	Tree     *sitter.Tree
	Language protocol.Language
	Errors   []SyntaxError
	Size     int
}

// ParseResult contains the result of parsing a file.
type ParseResult struct {
	Tree     *sitter.Tree
	Language protocol.Language
	Errors   []SyntaxError
	Content  []byte
}

// SyntaxError represents a syntax error found during parsing.
type SyntaxError struct {
	Message  string
	NodeType string
	Location protocol.Location
}

// NewRegistry creates a new parser registry with the default max parse size.
// For custom max parse size, use NewRegistryWithSize.
func NewRegistry() *Registry {
	return NewRegistryWithSize(0)
}

// NewRegistryWithSize creates a new parser registry with the specified max parse size.
// If maxParseSize is 0 or negative, uses the default MaxFileSize constant.
func NewRegistryWithSize(maxParseSize int64) *Registry {
	// Create LRU cache with capacity of 100 trees
	cache, err := lru.New[string, *CachedTree](100)
	if err != nil {
		// LRU.New only errors if size <= 0, which won't happen here
		panic(fmt.Sprintf("failed to create LRU cache: %v", err))
	}

	if maxParseSize <= 0 {
		maxParseSize = maxFileSize
	}

	return &Registry{
		parsers:      make(map[protocol.Language]*sitter.Parser),
		cache:        cache,
		maxParseSize: maxParseSize,
	}
}

// getLanguage returns the Tree-sitter language for a given language.
func getLanguage(lang protocol.Language) (*sitter.Language, error) {
	switch lang {
	case protocol.LangGo:
		return golang.GetLanguage(), nil
	case protocol.LangTypeScript:
		return typescript.GetLanguage(), nil
	case langTSX:
		return tsx.GetLanguage(), nil
	case protocol.LangJavaScript:
		return javascript.GetLanguage(), nil
	case protocol.LangPython:
		return python.GetLanguage(), nil
	case protocol.LangC:
		return c.GetLanguage(), nil
	case protocol.LangCpp:
		return cpp.GetLanguage(), nil
	case protocol.LangHTML:
		return html.GetLanguage(), nil
	case protocol.LangVue:
		// Vue SFC files use HTML-like template syntax, so we use the HTML parser
		return html.GetLanguage(), nil
	case protocol.LangElixir:
		return elixir.GetLanguage(), nil
	case protocol.LangRust:
		return rust.GetLanguage(), nil
	default:
		return nil, errors.New(errors.ErrInvalidLanguage, fmt.Sprintf("language %s is not supported", lang)).
			WithContext("language", string(lang)).
			WithRemediation("Supported languages: Go, TypeScript, JavaScript, Python, C, C++, HTML, Vue, Elixir, Rust")
	}
}

// grammarKey returns the parser/cache key for a file: its language, except that
// .tsx files use the TSX grammar.
func grammarKey(lang protocol.Language, filename string) protocol.Language {
	if lang == protocol.LangTypeScript && strings.EqualFold(filepath.Ext(filename), ".tsx") {
		return langTSX
	}
	return lang
}

func (r *Registry) isClosed() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.closed
}

// GetParser returns a parser for the given language.
// Returns an error if the registry has been closed.
func (r *Registry) GetParser(lang protocol.Language) (*sitter.Parser, error) {
	r.mu.RLock()
	if r.closed {
		r.mu.RUnlock()
		return nil, errors.New(errors.ErrInternal, "parser registry is closed")
	}
	if p, ok := r.parsers[lang]; ok {
		r.mu.RUnlock()
		return p, nil
	}
	r.mu.RUnlock()

	// Create new parser
	r.mu.Lock()
	defer r.mu.Unlock()

	// Check closed again after acquiring write lock
	if r.closed {
		return nil, errors.New(errors.ErrInternal, "parser registry is closed")
	}

	// Double-check after acquiring write lock
	if p, ok := r.parsers[lang]; ok {
		return p, nil
	}

	sitterLang, err := getLanguage(lang)
	if err != nil {
		return nil, err
	}

	parser := sitter.NewParser()
	parser.SetLanguage(sitterLang)
	r.parsers[lang] = parser

	return parser, nil
}

// Parse parses the given content for the specified language.
func (r *Registry) Parse(ctx context.Context, filename string, content []byte) (*ParseResult, error) {
	// Check file size against configured limit
	if int64(len(content)) > r.maxParseSize {
		return nil, errors.NewFileTooLarge(filename, int64(len(content)), r.maxParseSize)
	}

	// Detect binary files
	if isBinary(content) {
		return nil, errors.New(errors.ErrParseFailed, "binary file detected").
			WithContext("file", filename).
			WithRemediation("This appears to be a binary file and cannot be parsed as source code")
	}

	// Detect language
	lang := protocol.DetectLanguage(filename)
	if lang == protocol.LangUnknown {
		return nil, errors.New(errors.ErrInvalidLanguage, "could not detect language from filename").
			WithContext("file", filename).
			WithRemediation("Ensure file has a recognized extension (e.g., .go, .ts, .py, .c, .cpp, .html, .vue, .json, .yaml)")
	}

	// Handle YAML and JSON separately (they don't use tree-sitter)
	switch lang {
	case protocol.LangYAML:
		return r.ParseYAML(ctx, filename, content)
	case protocol.LangJSON:
		return r.ParseJSON(ctx, filename, content)
	}

	// Check cache (LRU cache is thread-safe)
	// The key holds grammar, length and hash; the length is re-checked on a hit to
	// reject 64-bit hash collisions cheaply.
	grammar := grammarKey(lang, filename)
	hash := fmt.Sprintf("%s:%d:%016x", string(grammar), len(content), xxhash.Sum64(content))
	if cached, ok := r.cache.Get(hash); ok && cached.Language == lang && cached.Size == len(content) {
		r.cacheHits.Add(1)
		return &ParseResult{
			Tree:     cached.Tree,
			Language: lang,
			Errors:   cached.Errors,
			Content:  content,
		}, nil
	}
	r.cacheMisses.Add(1)

	// Get parser
	parser, err := r.GetParser(grammar)
	if err != nil {
		return nil, err
	}

	// Parse content - tree-sitter parsers are not thread-safe per instance,
	// but parsers for different languages are independent.
	// Use per-language locks to allow concurrent parsing of different languages.
	muVal, _ := r.parserMu.LoadOrStore(grammar, &sync.Mutex{})
	langMu := muVal.(*sync.Mutex)

	start := time.Now()
	langMu.Lock()
	// Close frees parsers under this lock, so a closed registry must not parse.
	if r.isClosed() {
		langMu.Unlock()
		return nil, errors.New(errors.ErrInternal, "parser registry is closed")
	}
	tree, err := parser.ParseCtx(ctx, nil, content)
	langMu.Unlock()
	duration := time.Since(start)

	// Update duration metrics
	r.totalParseTime.Add(duration.Nanoseconds())
	r.parseCount.Add(1)
	r.lastParseDuration.Store(duration.Nanoseconds())

	if err != nil {
		return nil, errors.NewParseError(string(lang), filename, err)
	}

	// Extract syntax errors
	errors := extractErrors(tree.RootNode(), content)

	// Cache result (LRU cache handles eviction automatically).
	// Errors are cached so cache hits skip a full tree walk.
	r.cache.Add(hash, &CachedTree{
		Tree:     tree,
		Language: lang,
		Errors:   errors,
		Size:     len(content),
	})

	return &ParseResult{
		Tree:     tree,
		Language: lang,
		Errors:   errors,
		Content:  content,
	}, nil
}

// extractErrors finds all error nodes in the tree.
func extractErrors(node *sitter.Node, _ []byte) []SyntaxError {
	var errors []SyntaxError

	var walk func(n *sitter.Node)
	walk = func(n *sitter.Node) {
		if n == nil {
			return
		}

		if n.IsError() || n.IsMissing() {
			startPoint := n.StartPoint()
			nodeType := "ERROR"
			if n.IsMissing() {
				nodeType = "MISSING"
			}

			errors = append(errors, SyntaxError{
				Location: protocol.Location{
					Line:   int(startPoint.Row) + 1,
					Column: int(startPoint.Column) + 1,
				},
				Message:  fmt.Sprintf("syntax error: unexpected %s", n.Type()),
				NodeType: nodeType,
			})
		}

		for i := 0; i < int(n.ChildCount()); i++ {
			walk(n.Child(i))
		}
	}

	walk(node)
	return errors
}

// isBinary checks if content appears to be binary.
func isBinary(content []byte) bool {
	// Check first 8000 bytes for null bytes
	checkLen := min(8000, len(content))

	for i := range checkLen {
		if content[i] == 0 {
			return true
		}
	}
	return false
}

// Close closes all parsers and clears the cache.
// After Close is called, the registry cannot be used for parsing.
func (r *Registry) Close() {
	r.mu.Lock()
	// Mark as closed first to prevent new parse operations
	r.closed = true
	parsers := r.parsers
	r.parsers = make(map[protocol.Language]*sitter.Parser)
	r.mu.Unlock()

	// Wait for any in-flight Parse (it holds the grammar lock) before freeing.
	for key, p := range parsers {
		muVal, _ := r.parserMu.LoadOrStore(key, &sync.Mutex{})
		mu := muVal.(*sync.Mutex)
		mu.Lock()
		p.Close()
		mu.Unlock()
	}

	// Cached trees stay valid for callers that still hold them; the GC frees them.
	r.cache.Purge()
}
