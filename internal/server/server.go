// Package server implements the MCP server for file operations.
package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/lukaszraczylo/mcp-filepuff/internal/config"
	"github.com/lukaszraczylo/mcp-filepuff/internal/edit"
	"github.com/lukaszraczylo/mcp-filepuff/internal/format"
	"github.com/lukaszraczylo/mcp-filepuff/internal/lsp"
	"github.com/lukaszraczylo/mcp-filepuff/internal/parser"
	"github.com/lukaszraczylo/mcp-filepuff/internal/query"
	"github.com/lukaszraczylo/mcp-filepuff/internal/search"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// MaxConcurrentReads limits concurrent file read operations to prevent memory exhaustion.
const MaxConcurrentReads = 10

// MaxConcurrentQueries limits concurrent AST query operations to prevent CPU exhaustion.
const MaxConcurrentQueries = 5

// ServerShutdownTimeout is the timeout for graceful server shutdown.
const ServerShutdownTimeout = 10 * time.Second

const helpResourceURIPrefix = "filepuff://help/"

// symbolKinds lists the kinds symbol_kind accepts.
func symbolKinds() []string {
	return []string{"function", "method", "struct", "class", "interface", "type", "enum", "trait", "constant", "module"}
}

// PreviewLineMaxLength is the maximum length for preview lines before truncation.
const PreviewLineMaxLength = 100

// Server represents the MCP file operations server.
type Server struct {
	cfg          *config.Config
	logger       *slog.Logger
	mcp          *server.MCPServer
	searcher     *search.Searcher
	parser       *parser.Registry
	matcher      *query.Matcher
	lspManager   *lsp.Manager
	editor       *edit.Engine
	readSem      chan struct{}   // Semaphore for limiting concurrent file reads
	querySem     chan struct{}   // Semaphore for limiting concurrent AST queries
	sessionPrefs sessionPrefsPtr // Atomic pointer; populated by OnAfterInitialize hook
	inflight     sync.WaitGroup  // Tool calls currently executing
}

// defaultVersion is reported to clients when the caller sets no version.
const defaultVersion = "dev"

// Option configures a Server.
type Option func(*options)

type options struct {
	version string
}

// WithVersion sets the version the server reports to MCP clients.
func WithVersion(v string) Option {
	return func(o *options) {
		if v != "" {
			o.version = v
		}
	}
}

// New creates a new MCP server instance.
func New(cfg *config.Config, logger *slog.Logger, opts ...Option) (*Server, error) {
	o := options{version: defaultVersion}
	for _, opt := range opts {
		opt(&o)
	}
	parserRegistry := parser.NewRegistryWithSize(cfg.MaxParseSize)
	s := &Server{
		cfg:      cfg,
		logger:   logger,
		parser:   parserRegistry,
		matcher:  query.NewMatcher(parserRegistry),
		editor:   edit.NewEngineWithValidator(parserRegistry, cfg.IsPathAllowed),
		readSem:  make(chan struct{}, MaxConcurrentReads),
		querySem: make(chan struct{}, MaxConcurrentQueries),
	}

	if len(cfg.Formatters) > 0 {
		timeout := cfg.FormatterTimeout
		if timeout <= 0 {
			timeout = config.DefaultFormatterTimeout
		}
		s.editor.SetFormatter(format.New(cfg.Formatters, cfg.WorkspaceRoot, timeout, cfg.MaxEditSize))
	}

	// Initialize searcher
	searcher, err := search.New(cfg, logger)
	if err != nil {
		logger.Warn("ripgrep not available, search functionality disabled", "error", err)
	}
	s.searcher = searcher

	// Initialize LSP manager if enabled
	if cfg.EnableLSP {
		s.lspManager = lsp.NewManager(cfg.WorkspaceRoot, logger)
		s.lspManager.SetTimeout(cfg.LSPTimeout)
	}

	// OnAfterInitialize parses client capability prefs.
	hooks := &server.Hooks{}
	hooks.AddAfterInitialize(func(_ context.Context, _ any, msg *mcp.InitializeRequest, _ *mcp.InitializeResult) {
		if msg == nil {
			return
		}
		raw, _ := msg.Params.Capabilities.Experimental["filepuff"].(map[string]any)
		prefs := ParseSessionPrefs(raw)
		s.sessionPrefs.Store(&prefs)
	})

	// Create MCP server
	mcpServer := server.NewMCPServer(
		"mcp-filepuff",
		o.version,
		server.WithLogging(),
		server.WithHooks(hooks),
		server.WithRecovery(),
		server.WithResourceRecovery(),
		server.WithToolHandlerMiddleware(s.trackInflight),
	)
	s.mcp = mcpServer

	// Register tools
	s.registerTools()

	// Register help resources (filepuff://help/<tool>)
	s.registerResources()
	s.pruneHelpResources()
	s.pruneHelpResources()

	// Register filepuff://read/{+path} resource template for large-file access.
	s.registerReadResource()

	return s, nil
}

// registerTools registers all available tools with the MCP server.
func (s *Server) registerTools() {
	// Register file_search tool
	if s.searcher != nil {
		s.mcp.AddTool(
			mcp.NewTool("file_search",
				mcp.WithDescription("Search for text patterns in files using ripgrep. Supports regex patterns, file type filtering, and context lines. "+
					"See resource filepuff://help/file_search for flags and examples."),
				readOnlyAnnotations(),
				mcp.WithString("pattern",
					mcp.Required(),
					mcp.Description("The search pattern (regex by default)"),
				),
				mcp.WithArray("paths",
					mcp.Description("Paths to search in (defaults to workspace root)"),
					mcp.WithStringItems(),
				),
				mcp.WithArray("file_types",
					mcp.Description("File types to search (e.g., ['go', 'ts', 'py'])"),
					mcp.WithStringItems(),
				),
				mcp.WithArray("globs",
					mcp.Description("ripgrep --glob filters (e.g., ['*.go', '!*_test.go']). A leading '!' excludes. Absolute paths and '..' are rejected."),
					mcp.WithStringItems(),
				),
				mcp.WithBoolean("ignore_case",
					mcp.Description("Case insensitive search"),
				),
				mcp.WithBoolean("include_hidden",
					mcp.Description("Search hidden files and directories (dotfiles like .github/). Default: false."),
				),
				mcp.WithBoolean("regex",
					mcp.Description("Treat pattern as regex (default: true)"),
				),
				mcp.WithNumber("context_lines",
					mcp.Description("Number of context lines around matches (default: 0)"),
				),
				mcp.WithNumber("max_results",
					mcp.Description("Maximum number of results to return (page size for pagination)"),
				),
				mcp.WithBoolean("cluster",
					mcp.Description("Coalesce consecutive match lines into ranges (L12-14│ text). Drops context lines. Default: false."),
				),
				mcp.WithString("cursor",
					mcp.Description("Pagination cursor from a previous truncated response. Pass back to fetch the next page."),
				),
				mcp.WithBoolean("verbose",
					mcp.Description("Emit \"Found N matches in M files:\" preamble. Default: false (v2 default)."),
				),
			),
			s.handleFileSearch,
		)
	}

	// Register file_read tool
	s.mcp.AddTool(
		mcp.NewTool("file_read",
			mcp.WithDescription("Read a file's contents with optional line range and AST symbol summary. "+
				"See resource filepuff://help/file_read for flags and examples."),
			readOnlyAnnotations(),
			mcp.WithString("path",
				mcp.Description("Path to the file to read (required unless paths is provided)"),
			),
			mcp.WithArray("paths",
				mcp.Description("Read multiple files in one call. Each file gets a '--- path ---' header. Overrides path if both provided."),
				mcp.WithStringItems(),
			),
			mcp.WithString("previous_etag",
				mcp.Description("Etag from a previous read of this file. If the file is unchanged, returns '[unchanged, etag: ...]' with no content — saving all content tokens."),
			),
			mcp.WithString("symbol_name",
				mcp.Description("Read only the named symbol (function, struct, class, etc.) instead of the whole file. Resolves line range via AST — eliminates an ast_query round-trip."),
			),
			mcp.WithString("symbol_kind",
				mcp.Enum(symbolKinds()...),
				mcp.Description("Disambiguate symbol_name by kind when multiple symbols share the same name. Accepted values: function, method, struct, class, interface, type, enum, trait, constant, module."),
			),
			mcp.WithNumber("line_start",
				mcp.Description("Starting line number (1-indexed)"),
			),
			mcp.WithNumber("line_end",
				mcp.Description("Ending line number (inclusive)"),
			),
			mcp.WithBoolean("include_ast",
				mcp.Description("Include AST symbol summary (functions, classes, types, etc.)"),
			),
			mcp.WithBoolean("symbols_only",
				mcp.Description("Return only symbol summary without file content (token-efficient mode). Requires include_ast=true. Alias: mode='symbols_only'."),
			),
			mcp.WithString("mode",
				mcp.Enum("full", "skeleton", "symbols_only"),
				mcp.Description("Output mode: 'full' (default, full file), 'skeleton' (signatures + { ... } stubs, bodies elided), 'symbols_only' (symbol list only, alias for symbols_only=true)."),
			),
			mcp.WithArray("strip",
				mcp.Description("Strip content classes from the output. Valid values: imports (remove module-level import blocks), license (remove a leading copyright or SPDX header), block_comments (remove /* */ comments and Python docstrings). Emits [stripped: ...] footer. Line numbers keep the file's original numbering, so they still match edit_apply selector_line."),
				mcp.WithStringItems(),
			),
			mcp.WithNumber("max_lines",
				mcp.Description("Maximum number of lines to return (for token efficiency). Applied after line_start/line_end."),
			),
			mcp.WithBoolean("no_line_numbers",
				mcp.Description("Omit the '  12\u2502 ' line number prefix entirely. Saves ~10% tokens. line_number_interval=0 has the same effect."),
			),
			mcp.WithNumber("line_number_interval",
				mcp.Description("Print line numbers only every N lines (default: 1 = every line). E.g. 10 = anchor every 10th line plus first/last. 0 = no line numbers."),
			),
			mcp.WithBoolean("compact_line_numbers",
				mcp.Description("Use compact line prefix '12\u2502' instead of padded '  12\u2502 ' (no padding, no trailing space). Works with line_number_interval. Default true; set false to restore padded alignment."),
			),
			mcp.WithBoolean("collapse_blank_lines",
				mcp.Description("Collapse runs of consecutive blank lines to a single blank line. Useful for token savings on heavily-spaced code."),
			),
			mcp.WithBoolean("force_inline",
				mcp.Description("Always return file content inline, bypassing the resource-link threshold and the binary-file check. Default: false."),
			),
			mcp.WithNumber("max_inline_bytes",
				mcp.Description("Per-call inline threshold override in bytes. If set, overrides server resource_link_threshold_bytes for this call only. 0 = use server default."),
			),
		),
		s.handleFileRead,
	)

	// Register ast_query tool
	s.mcp.AddTool(
		mcp.NewTool("ast_query",
			mcp.WithDescription("Search for AST patterns in code files. Use code patterns with $VAR placeholders to match and capture code structures like functions, classes, and types. "+
				"Matching is keyword/kind-based, not fully structural: argument and return-type constraints in the pattern are not enforced — use name_exact/name_matches/kind_in to filter precisely. "+
				"Hidden dirs and dependency dirs (node_modules, vendor, bower_components) are skipped unless targeted explicitly via paths. "+
				"See resource filepuff://help/ast_query for flags and examples."),
			readOnlyAnnotations(),
			mcp.WithString("pattern",
				mcp.Required(),
				mcp.Description("Code pattern with placeholders: $NAME (single), $$$ARGS (multiple), $_ (wildcard). Examples: 'func $NAME($$$ARGS) error', 'class $NAME { $$$BODY }'"),
			),
			mcp.WithString("language",
				mcp.Required(),
				mcp.Description("Target language: go, typescript, javascript, python, c, cpp, html, vue, elixir, rust"),
			),
			mcp.WithArray("paths",
				mcp.Description("Paths to search in (defaults to workspace root)"),
				mcp.WithStringItems(),
			),
			mcp.WithString("name_matches",
				mcp.Description("Regex pattern to filter by name"),
			),
			mcp.WithString("name_exact",
				mcp.Description("Exact name to match"),
			),
			mcp.WithArray("kind_in",
				mcp.Description("Node types to match (e.g., function_declaration, class_declaration)"),
				mcp.WithStringItems(),
			),
			mcp.WithString("in_file",
				mcp.Description("Only search files matching this glob (slash path or base name)."),
			),
			mcp.WithString("not_in_file",
				mcp.Description("Skip files matching this glob (slash path or base name)."),
			),
			mcp.WithNumber("max_results",
				mcp.Min(1),
				mcp.Max(1000),
				mcp.Description("Maximum number of results to return (1-1000, default: 50, page size for pagination)"),
			),
			mcp.WithString("format",
				mcp.Enum("compact", "verbose", "location"),
				mcp.Description("Output format: \"compact\" (default, one line per match), \"verbose\" (full code+captures), \"location\" (file:line only)"),
			),
			mcp.WithString("cursor",
				mcp.Description("Pagination cursor from a previous truncated response. Pass back to fetch the next page."),
			),
			mcp.WithBoolean("verbose",
				mcp.Description("Emit \"Found N match(es):\" preamble. Default: false (v2 default)."),
			),
		),
		s.handleASTQuery,
	)

	// Register LSP-based tools if LSP is enabled
	if s.lspManager != nil {
		s.mcp.AddTool(
			mcp.NewTool("lsp_query",
				mcp.WithDescription("Query LSP for symbol info, definition, or references at a file position. "+
					"Give the position as line+column, or pass symbol_name to resolve it via AST (no line/column needed). "+
					"See resource filepuff://help/lsp_query for flags and examples."),
				readOnlyAnnotations(),
				mcp.WithString("action",
					mcp.Required(),
					mcp.Enum("hover", "definition", "references", "rename", "diagnostics"),
					mcp.Description("LSP operation: hover | definition | references | rename (preview only, never applied) | diagnostics (takes only file)"),
				),
				mcp.WithString("file",
					mcp.Required(),
					mcp.Description("Path to the file"),
				),
				mcp.WithString("symbol_name",
					mcp.Description("Resolve the position from a named symbol (function, struct, class, etc.) instead of line+column. Errors if the name is ambiguous or not found."),
				),
				mcp.WithString("symbol_kind",
					mcp.Enum(symbolKinds()...),
					mcp.Description("Disambiguate symbol_name by kind when multiple symbols share the name. Accepted: function, method, struct, class, interface, type, enum, trait, constant, module."),
				),
				mcp.WithString("new_name",
					mcp.Description("New identifier. Required for action=rename and rejected for other actions. Rename returns a preview and never edits files."),
				),
				mcp.WithNumber("line",
					mcp.Description("Line number (1-indexed). Required unless symbol_name is given."),
				),
				mcp.WithNumber("column",
					mcp.Description("Column number (1-indexed). Required unless symbol_name is given."),
				),
				mcp.WithBoolean("include_declaration",
					mcp.Description("Include the declaration in results. Only valid for action=references (default: true)."),
				),
				mcp.WithBoolean("compact",
					mcp.Description("Compact output: one line per file with all refs in brackets. Only valid for action=references. Default: true; set false for one line per reference."),
				),
				mcp.WithBoolean("verbose",
					mcp.Description("Emit count/header preamble. Applies to all actions. Default: false."),
				),
			),
			s.handleLSPQuery,
		)
	}

	// Register edit tools
	s.mcp.AddTool(
		mcp.NewTool("edit_apply",
			mcp.WithReadOnlyHintAnnotation(false),
			mcp.WithDestructiveHintAnnotation(true),
			mcp.WithIdempotentHintAnnotation(false),
			mcp.WithOpenWorldHintAnnotation(false),
			mcp.WithDescription("Apply an edit to a file. Uses AST-aware editing for code files (Go, TypeScript, JavaScript, Python, C, C++, Rust) with syntax validation, and text-based editing for other files (Markdown, JSON, YAML, config files, etc.). "+
				"See resource filepuff://help/edit_apply for flags and examples."),
			mcp.WithString("file",
				mcp.Required(),
				mcp.Description("Path to the file to edit"),
			),
			mcp.WithString("operation",
				mcp.Required(),
				mcp.Enum("replace", "insert_before", "insert_after", "delete", "create"),
				mcp.Description("Edit operation: replace, insert_before, insert_after, delete, create. create writes new_content to a new file, fails if the path exists and needs no selector."),
			),
			mcp.WithString("new_content",
				mcp.Description("New content (required for replace/insert operations). Inserted verbatim: send it as normal JSON (real newlines, quotes JSON-escaped as usual). The server does NOT re-interpret escape sequences, so backslash sequences in source code (e.g. \\n, \\t, \\\\ inside string literals, regexes, or Windows paths) are preserved exactly. Indentation is not auto-applied — include the leading whitespace you want. Line endings are normalized to the file's existing convention (LF or CRLF)."),
			),
			// AST-mode selectors (for code files)
			mcp.WithString("selector_kind",
				mcp.Description("AST node type to match (e.g., function_declaration, class_declaration). For code files only."),
			),
			mcp.WithString("selector_name",
				mcp.Description("Name of the symbol to match. For code files only."),
			),
			// Shared selectors
			mcp.WithNumber("selector_line",
				mcp.Description("Line number (1-indexed). For AST mode: narrows search. For text mode: start of line range."),
			),
			mcp.WithNumber("selector_index",
				mcp.Description("Index of the match to use. Required when the selector matches more than once: the ambiguity error lists the match lines."),
			),
			// Text-mode selectors (for non-code files or explicit text matching)
			mcp.WithNumber("selector_line_end",
				mcp.Description("End line number for range selection (text mode). Used with selector_line."),
			),
			mcp.WithString("selector_text",
				mcp.Description("Exact text to match (text mode). Must be unique or use selector_index."),
			),
			mcp.WithString("selector_pattern",
				mcp.Description("Regex pattern to match (text mode). Must be unique or use selector_index."),
			),
			mcp.WithString("expected_hash",
				mcp.Description("Etag from file_read (at least 8 hex chars, a prefix of the 16-hex hash). If the file differs, the edit aborts with \"file changed on disk\"."),
			),
			mcp.WithBoolean("format",
				mcp.Description("Run the language formatter configured with MCP_FORMATTERS on the new content (default true). Set false to skip it. No effect when no formatter is configured."),
			),
			mcp.WithString("response",
				mcp.Enum("count", "diff", "none"),
				mcp.Description("Response format: \"count\" (default, \"+3 -1\" line counts), \"diff\" (full unified diff), \"none\" (empty). Default: count."),
			),
			mcp.WithBoolean("compact_response",
				mcp.Description("Deprecated: use response=count. Alias for response=\"count\" kept for pre-v2 compatibility."),
			),
		),
		s.handleEditApply,
	)
}

// Run serves MCP over stdin/stdout until stdin closes or ctx is cancelled, then shuts down.
func (s *Server) Run(ctx context.Context) error {
	return s.serve(ctx, os.Stdin, os.Stdout)
}

func (s *Server) serve(ctx context.Context, in io.Reader, out io.Writer) error {
	s.logger.Info("starting MCP server",
		"workspace", s.cfg.WorkspaceRoot,
		"lsp_enabled", s.cfg.EnableLSP,
	)

	listenErr := server.NewStdioServer(s.mcp).Listen(ctx, in, out)

	shutdownCtx, cancel := context.WithTimeout(context.Background(), ServerShutdownTimeout)
	defer cancel()
	shutdownErr := s.Shutdown(shutdownCtx)
	if shutdownErr != nil {
		s.logger.Error("error during shutdown", "error", shutdownErr)
	} else {
		s.logger.Info("server shutdown complete")
	}

	if errors.Is(listenErr, context.Canceled) {
		listenErr = nil
	}
	return errors.Join(listenErr, shutdownErr)
}

// Shutdown waits for in-flight tool calls until ctx expires, then releases LSP and parser resources.
func (s *Server) Shutdown(ctx context.Context) error {
	s.logger.Info("shutting down MCP server")

	var drainErr error
	drained := make(chan struct{})
	go func() {
		s.inflight.Wait()
		close(drained)
	}()
	select {
	case <-drained:
	case <-ctx.Done():
		drainErr = fmt.Errorf("in-flight tool calls not drained: %w", ctx.Err())
	}

	if s.lspManager != nil {
		_ = s.lspManager.Close() // Close always returns nil and is idempotent
	}

	if s.parser != nil && drainErr == nil {
		s.parser.Close()
	}

	return drainErr
}

// trackInflight counts running tool calls so Shutdown can drain them.
func (s *Server) trackInflight(next server.ToolHandlerFunc) server.ToolHandlerFunc {
	return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		s.inflight.Add(1)
		defer s.inflight.Done()
		return next(ctx, req)
	}
}

// pruneHelpResources drops help resources of tools that are not registered.
func (s *Server) pruneHelpResources() {
	registered := s.mcp.ListTools()
	var stale []string
	for name := range helpResources {
		if _, ok := registered[name]; !ok {
			stale = append(stale, helpResourceURIPrefix+name)
		}
	}
	if len(stale) > 0 {
		s.mcp.DeleteResources(stale...)
	}
}

// readOnlyAnnotations marks a tool as a pure local read.
func readOnlyAnnotations() mcp.ToolOption {
	return func(t *mcp.Tool) {
		for _, opt := range []mcp.ToolOption{
			mcp.WithReadOnlyHintAnnotation(true),
			mcp.WithDestructiveHintAnnotation(false),
			mcp.WithIdempotentHintAnnotation(true),
			mcp.WithOpenWorldHintAnnotation(false),
		} {
			opt(t)
		}
	}
}
