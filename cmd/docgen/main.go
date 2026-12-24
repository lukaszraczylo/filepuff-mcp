// Package main implements an API documentation generator for MCP tools.
package main

import (
	"fmt"
	"os"
	"strings"
)

// ToolParameter represents a parameter for an MCP tool.
type ToolParameter struct {
	Name        string
	Type        string
	Description string
	Required    bool
}

// Tool represents an MCP tool with its documentation.
type Tool struct {
	Name        string
	Description string
	Parameters  []ToolParameter
	Examples    []string
	Notes       []string
	ReadOnly    bool
	Category    string
}

// AllTools returns the complete list of MCP tools with their documentation.
// Parameters mirror the schemas registered in internal/server/server.go.
func AllTools() []Tool {
	return []Tool{
		{
			Name:        "file_search",
			Description: "Search for text patterns in files using ripgrep. Supports regex patterns, file type filtering, glob filters, context lines and pagination.",
			Category:    "Search",
			ReadOnly:    true,
			Parameters: []ToolParameter{
				{Name: "pattern", Type: "string", Required: true, Description: "The search pattern (regex by default)"},
				{Name: "paths", Type: "array[string]", Required: false, Description: "Paths to search in (defaults to workspace root). Paths outside the workspace root are dropped with a warning."},
				{Name: "file_types", Type: "array[string]", Required: false, Description: "File types to search (e.g., ['go', 'ts', 'py'])"},
				{Name: "globs", Type: "array[string]", Required: false, Description: "ripgrep --glob filters (e.g., ['*.go', '!*_test.go']). A leading '!' excludes. Absolute paths and '..' are rejected."},
				{Name: "ignore_case", Type: "boolean", Required: false, Description: "Case insensitive search"},
				{Name: "include_hidden", Type: "boolean", Required: false, Description: "Search hidden files and directories (dotfiles like .github/). .git is never searched, in any letter case. Default: false."},
				{Name: "regex", Type: "boolean", Required: false, Description: "Treat pattern as regex (default: true)"},
				{Name: "context_lines", Type: "number", Required: false, Description: "Number of context lines around matches (default: 0)"},
				{Name: "max_results", Type: "number", Required: false, Description: "Maximum number of results to return, used as the page size (default: the max_search_results config value, 50)"},
				{Name: "cluster", Type: "boolean", Required: false, Description: "Coalesce consecutive match lines into ranges (L12-14│ text). Drops context lines. Default: false."},
				{Name: "cursor", Type: "string", Required: false, Description: "Pagination cursor from a previous truncated response. Pass back to fetch the next page."},
				{Name: "verbose", Type: "boolean", Required: false, Description: "Emit a \"Found N matches in M files:\" preamble. Default: false."},
			},
			Examples: []string{
				`{"pattern": "func.*Error", "file_types": ["go"]}`,
				`{"pattern": "TODO", "ignore_case": true, "context_lines": 3}`,
				`{"pattern": "http.Get", "globs": ["*.go", "!*_test.go"]}`,
			},
			Notes: []string{
				"Registered only when ripgrep (rg) is found in PATH",
				"Respects .gitignore by default",
				"Non-fatal problems are printed as [warning: ...] lines at the top of the output",
				"Stops after 10000 matches. The total is then a lower bound, later pages can differ, and a warning says so",
				"Relative paths resolve against the workspace root",
			},
		},
		{
			Name:        "file_read",
			Description: "Read a file's contents with optional line range and AST symbol summary. Supports token-efficient modes.",
			Category:    "File Operations",
			ReadOnly:    true,
			Parameters: []ToolParameter{
				{Name: "path", Type: "string", Required: false, Description: "Path to the file to read (required unless paths is provided)"},
				{Name: "paths", Type: "array[string]", Required: false, Description: "Read multiple files in one call. Each file gets a '--- path ---' header. Overrides path if both provided."},
				{Name: "previous_etag", Type: "string", Required: false, Description: "Etag from a previous read of this file (at least 8 hex chars). If the file is unchanged, returns '[unchanged, etag: ...]' with no content."},
				{Name: "symbol_name", Type: "string", Required: false, Description: "Read only the named symbol instead of the whole file. Errors if the name is ambiguous or not found."},
				{Name: "symbol_kind", Type: "string", Required: false, Description: "Disambiguate symbol_name by kind: function, method, struct, class, interface, type, enum, trait, constant, module."},
				{Name: "line_start", Type: "number", Required: false, Description: "Starting line number (1-indexed)"},
				{Name: "line_end", Type: "number", Required: false, Description: "Ending line number (inclusive)"},
				{Name: "include_ast", Type: "boolean", Required: false, Description: "Include AST symbol summary (functions, classes, types, etc.)"},
				{Name: "symbols_only", Type: "boolean", Required: false, Description: "Return only the symbol summary without file content. Requires include_ast=true."},
				{Name: "mode", Type: "string", Required: false, Description: "full (default), skeleton (signatures with { ... } stubs, bodies elided) or symbols_only. mode=symbols_only also turns on include_ast."},
				{Name: "strip", Type: "array[string]", Required: false, Description: "Content classes to remove before line numbering: imports, license, block_comments. Prints a [stripped: ...] footer."},
				{Name: "max_lines", Type: "number", Required: false, Description: "Maximum number of lines to return. Applied after line_start/line_end."},
				{Name: "no_line_numbers", Type: "boolean", Required: false, Description: "Omit the line number prefix. line_number_interval=0 has the same effect."},
				{Name: "line_number_interval", Type: "number", Required: false, Description: "Print line numbers only every N lines (default: 1). 0 = no line numbers."},
				{Name: "compact_line_numbers", Type: "boolean", Required: false, Description: "Compact prefix '12│' instead of padded '  12│ '. Default: true. Set false for padded alignment."},
				{Name: "collapse_blank_lines", Type: "boolean", Required: false, Description: "Collapse runs of consecutive blank lines to a single blank line."},
				{Name: "force_inline", Type: "boolean", Required: false, Description: "Always return content inline, bypassing the resource-link threshold and the binary-file check. Default: false."},
				{Name: "max_inline_bytes", Type: "number", Required: false, Description: "Per-call inline threshold in bytes. Overrides resource_link_threshold_bytes for this call. 0 = use the server default."},
			},
			Examples: []string{
				`{"path": "server.go", "include_ast": true}`,
				`{"path": "server.go", "include_ast": true, "symbols_only": true}`,
				`{"path": "server.go", "mode": "skeleton"}`,
				`{"path": "server.go", "symbol_name": "handleFileRead"}`,
				`{"path": "server.go", "line_start": 10, "line_end": 50}`,
				`{"path": "main.go", "strip": ["imports", "license"]}`,
			},
			Notes: []string{
				"Every response ends with an [etag: ...] footer (8 hex chars). Pass it as previous_etag on the next read, or as expected_hash to edit_apply.",
				"Files with a NUL byte in the first 8192 bytes are refused as binary unless force_inline=true",
				"Output above the resource-link threshold (default 65536 bytes) is returned as a filepuff://read resource link",
				"With strip, line numbers stay aligned to the original file lines",
				"If skeleton mode fails, the response starts with a [notice: ...] line and shows the full content",
			},
		},
		{
			Name:        "ast_query",
			Description: "Search for code patterns in source files. Patterns are parsed with the target language's grammar and matched structurally, with $VAR placeholders that capture code.",
			Category:    "AST Operations",
			ReadOnly:    true,
			Parameters: []ToolParameter{
				{Name: "pattern", Type: "string", Required: true, Description: "Code pattern with placeholders: $NAME (single node), $$$ARGS (zero or more nodes), $_ (wildcard, no capture). Examples: 'func $NAME($$$ARGS) error', 'class $NAME { $$$BODY }'"},
				{Name: "language", Type: "string", Required: true, Description: "Target language: go, typescript, javascript, python, c, cpp, html, vue, elixir, rust"},
				{Name: "paths", Type: "array[string]", Required: false, Description: "Paths to search in (defaults to workspace root)"},
				{Name: "name_matches", Type: "string", Required: false, Description: "Regex pattern to filter by name"},
				{Name: "name_exact", Type: "string", Required: false, Description: "Exact name to match"},
				{Name: "kind_in", Type: "array[string]", Required: false, Description: "Node types to match (e.g., function_declaration, class_declaration)"},
				{Name: "in_file", Type: "string", Required: false, Description: "Only search files matching this glob (slash path or base name)."},
				{Name: "not_in_file", Type: "string", Required: false, Description: "Skip files matching this glob (slash path or base name)."},
				{Name: "max_results", Type: "number", Required: false, Description: "Maximum number of results, 1-1000 (default: 50). Used as the page size."},
				{Name: "format", Type: "string", Required: false, Description: "compact (default, one line per match), verbose (full code and captures) or location (file:line only)"},
				{Name: "cursor", Type: "string", Required: false, Description: "Pagination cursor from a previous truncated response. Pass back to fetch the next page."},
				{Name: "verbose", Type: "boolean", Required: false, Description: "Emit a \"Found N match(es):\" preamble. Default: false."},
			},
			Examples: []string{
				`{"pattern": "func $NAME($$$ARGS) error", "language": "go"}`,
				`{"pattern": "class $NAME: $$$BODY", "language": "python"}`,
				`{"pattern": "func $NAME($$$ARGS)", "language": "go", "name_exact": "NewServer", "not_in_file": "*_test.go"}`,
			},
			Notes: []string{
				"A repeated $NAME in one pattern must match the same text each time",
				"If the pattern does not parse as code in the target language, the tool falls back to keyword and kind matching and ends the output with a [notice: ...] line. The fallback does not enforce argument or return-type shapes. Use name_exact, name_matches and kind_in to narrow.",
				"Hidden directories and node_modules, vendor and bower_components are skipped unless named in paths",
				"Does not read .gitignore",
				"Powered by Tree-sitter",
			},
		},
		{
			Name:        "lsp_query",
			Description: "Query a language server for symbol info, definition, references, a rename preview or diagnostics. Give the position as line and column, or pass symbol_name to resolve it from the AST.",
			Category:    "LSP Operations",
			ReadOnly:    true,
			Parameters: []ToolParameter{
				{Name: "action", Type: "string", Required: true, Description: "hover, definition, references, rename (preview only, never applied) or diagnostics (takes only file)"},
				{Name: "file", Type: "string", Required: true, Description: "Path to the file"},
				{Name: "symbol_name", Type: "string", Required: false, Description: "Resolve the position from a named symbol instead of line and column. Errors if the name is ambiguous or not found. Cannot be combined with line or column."},
				{Name: "symbol_kind", Type: "string", Required: false, Description: "Disambiguate symbol_name by kind: function, method, struct, class, interface, type, enum, trait, constant, module."},
				{Name: "new_name", Type: "string", Required: false, Description: "New identifier. Required for action=rename and rejected for other actions."},
				{Name: "line", Type: "number", Required: false, Description: "Line number (1-indexed). Required unless symbol_name is given."},
				{Name: "column", Type: "number", Required: false, Description: "Column number (1-indexed). Required unless symbol_name is given."},
				{Name: "include_declaration", Type: "boolean", Required: false, Description: "Include the declaration in results. Only valid for action=references (default: true)."},
				{Name: "compact", Type: "boolean", Required: false, Description: "One line per file with all references in brackets. Only valid for action=references (default: true)."},
				{Name: "verbose", Type: "boolean", Required: false, Description: "Emit count and header preamble. Applies to all actions. Default: false."},
			},
			Examples: []string{
				`{"action": "hover", "file": "server.go", "line": 25, "column": 10}`,
				`{"action": "definition", "file": "server.go", "symbol_name": "NewServer"}`,
				`{"action": "references", "file": "types.go", "line": 5, "column": 6, "include_declaration": false}`,
				`{"action": "rename", "file": "types.go", "line": 5, "column": 6, "new_name": "Config"}`,
				`{"action": "diagnostics", "file": "server.go"}`,
			},
			Notes: []string{
				"Registered only when LSP is enabled (enable_lsp, default true)",
				"Requires a language server in PATH for the file type: gopls, typescript-language-server, pylsp, clangd or rust-analyzer",
				"rename lists the edits per file and never writes them. Apply them with edit_apply.",
				"diagnostics waits up to 5 seconds for the server to publish. An empty result after the wait may mean the server is still analysing.",
				"Requests time out after lsp_timeout (default 10s, env MCP_LSP_TIMEOUT)",
			},
		},
		{
			Name:        "edit_apply",
			Description: "Apply an edit to a file, or create a new file. Uses AST-aware editing for code files (Go, TypeScript, JavaScript, Python, C, C++, Rust) and text-based editing for other files (Markdown, JSON, YAML, config files, etc.).",
			Category:    "Edit Operations",
			ReadOnly:    false,
			Parameters: []ToolParameter{
				{Name: "file", Type: "string", Required: true, Description: "Path to the file to edit"},
				{Name: "operation", Type: "string", Required: true, Description: "replace, insert_before, insert_after, delete or create. create writes new_content to a new file, fails if the path exists and needs no selector."},
				{Name: "new_content", Type: "string", Required: false, Description: "New content (required for replace, insert and create). Inserted verbatim: escape sequences are not re-interpreted and indentation is not added. Line endings follow the file's existing convention."},
				{Name: "selector_kind", Type: "string", Required: false, Description: "AST node type to match (e.g., function_declaration, class_declaration). For code files only."},
				{Name: "selector_name", Type: "string", Required: false, Description: "Name of the symbol to match. For code files only."},
				{Name: "selector_line", Type: "number", Required: false, Description: "Line number (1-indexed). For AST mode: narrows search. For text mode: start of line range."},
				{Name: "selector_index", Type: "number", Required: false, Description: "Index of the match to use. Required when the selector matches more than once: the ambiguity error lists the match lines."},
				{Name: "selector_line_end", Type: "number", Required: false, Description: "End line number for range selection (text mode). Used with selector_line."},
				{Name: "selector_text", Type: "string", Required: false, Description: "Exact text to match (text mode)."},
				{Name: "selector_pattern", Type: "string", Required: false, Description: "Regex pattern to match (text mode)."},
				{Name: "expected_hash", Type: "string", Required: false, Description: "Etag from file_read (at least 8 hex chars, a prefix of the 16-hex hash). If the file differs, the edit aborts with \"file changed on disk\"."},
				{Name: "format", Type: "boolean", Required: false, Description: "Run the formatter configured with MCP_FORMATTERS on the new content (default true). false skips it"},
				{Name: "response", Type: "string", Required: false, Description: "count (default, \"+3 -1\" line counts), diff (full unified diff) or none (empty)"},
				{Name: "compact_response", Type: "boolean", Required: false, Description: "Deprecated alias for response=count"},
			},
			Examples: []string{
				`{"file": "server.go", "operation": "replace", "selector_kind": "function_declaration", "selector_name": "Hello", "new_content": "func Hello() {\n\tprintln(\"Updated\")\n}"}`,
				`{"file": "config.yaml", "operation": "replace", "selector_line": 5, "selector_line_end": 10, "new_content": "database:\n  host: production.db.example.com\n  port: 5432"}`,
				`{"file": "notes/todo.md", "operation": "create", "new_content": "# Todo\n"}`,
				`{"file": "server.go", "operation": "delete", "selector_name": "Hello", "expected_hash": "a3f9c2b1"}`,
			},
			Notes: []string{
				"For files with a known language, the edit is rejected if it adds syntax errors compared with the original file",
				"A selector that matches several places is an error unless selector_index is set",
				"new_content is limited by max_edit_size (default 100 KB) and the target file by max_file_size (default 10 MB)",
				"Writes to .git and .mcp-filepuff.json are denied",
				"With MCP_FORMATTERS set, the formatter for the file's language runs on the new content before syntax validation. If it fails, the unformatted content is written and the response carries a warning line",
				"Preserves file permissions and writes atomically (temporary file, then rename). Files with several hard links, or in a directory that does not allow a temporary file, are written in place. Extended attributes and ACLs can be lost on the atomic path",
				"create refuses content that has syntax errors, for files with a known language",
				"Paths outside the workspace root are allowed in a sibling git worktree or the main tree (allow_worktrees), never inside a .git directory",
				"File locking prevents concurrent edits of the same file",
			},
		},
	}
}

// GenerateMarkdown generates the complete API documentation in Markdown format.
func GenerateMarkdown() string {
	var sb strings.Builder

	sb.WriteString("# MCP Filepuff API Reference\n\n")
	sb.WriteString("> Generated by `make docs` (cmd/docgen). Edit cmd/docgen/main.go, not this file.\n\n")
	sb.WriteString("This document provides detailed API documentation for all MCP tools available in filepuff.\n\n")

	// Table of Contents
	sb.WriteString("## Table of Contents\n\n")
	tools := AllTools()
	categories := make(map[string][]Tool)
	categoryOrder := []string{}

	for _, tool := range tools {
		if _, ok := categories[tool.Category]; !ok {
			categoryOrder = append(categoryOrder, tool.Category)
		}
		categories[tool.Category] = append(categories[tool.Category], tool)
	}

	for _, cat := range categoryOrder {
		fmt.Fprintf(&sb, "### %s\n", cat)
		for _, tool := range categories[cat] {
			fmt.Fprintf(&sb, "- [`%s`](#%s)\n", tool.Name, tool.Name)
		}
		sb.WriteString("\n")
	}

	// Tool Documentation
	sb.WriteString("---\n\n")
	sb.WriteString("## Tool Reference\n\n")

	for _, cat := range categoryOrder {
		fmt.Fprintf(&sb, "### %s\n\n", cat)

		for _, tool := range categories[cat] {
			fmt.Fprintf(&sb, "#### `%s`\n\n", tool.Name)
			fmt.Fprintf(&sb, "%s\n\n", tool.Description)

			// Read-only indicator
			if tool.ReadOnly {
				sb.WriteString("🔒 **Read-only**: This tool does not modify files.\n\n")
			} else {
				sb.WriteString("⚠️ **Modifies files**: This tool writes to the filesystem.\n\n")
			}

			// Parameters
			if len(tool.Parameters) > 0 {
				sb.WriteString("**Parameters:**\n\n")
				sb.WriteString("| Name | Type | Required | Description |\n")
				sb.WriteString("|------|------|----------|-------------|\n")
				for _, param := range tool.Parameters {
					required := "No"
					if param.Required {
						required = "**Yes**"
					}
					fmt.Fprintf(&sb, "| `%s` | `%s` | %s | %s |\n",
						param.Name, param.Type, required, param.Description)
				}
				sb.WriteString("\n")
			} else {
				sb.WriteString("**Parameters:** None\n\n")
			}

			// Examples
			if len(tool.Examples) > 0 {
				sb.WriteString("**Examples:**\n\n")
				for _, example := range tool.Examples {
					sb.WriteString("```json\n")
					sb.WriteString(example)
					sb.WriteString("\n```\n\n")
				}
			}

			// Notes
			if len(tool.Notes) > 0 {
				sb.WriteString("**Notes:**\n\n")
				for _, note := range tool.Notes {
					fmt.Fprintf(&sb, "- %s\n", note)
				}
				sb.WriteString("\n")
			}

			sb.WriteString("---\n\n")
		}
	}

	// Additional sections
	sb.WriteString("## Supported Languages\n\n")
	sb.WriteString("| Language | Extensions | ast_query | LSP | edit_apply |\n")
	sb.WriteString("|----------|-----------|-----------|-----|------------|\n")
	sb.WriteString("| Go | .go | Yes | gopls | AST |\n")
	sb.WriteString("| TypeScript | .ts, .tsx, .mts, .cts | Yes | typescript-language-server | AST |\n")
	sb.WriteString("| JavaScript | .js, .jsx, .mjs, .cjs | Yes | typescript-language-server | AST |\n")
	sb.WriteString("| Python | .py, .pyw | Yes | pylsp | AST |\n")
	sb.WriteString("| C | .c, .h | Yes | clangd | AST |\n")
	sb.WriteString("| C++ | .cpp, .cc, .cxx, .hpp, .hxx, .hh | Yes | clangd | AST |\n")
	sb.WriteString("| Rust | .rs | Yes | rust-analyzer | AST |\n")
	sb.WriteString("| HTML | .html, .htm | Yes | - | Text |\n")
	sb.WriteString("| Vue | .vue | Yes* | - | Text |\n")
	sb.WriteString("| Elixir | .ex, .exs | Yes | - | Text |\n")
	sb.WriteString("| JSON | .json | No | - | Text |\n")
	sb.WriteString("| YAML | .yaml, .yml | No | - | Text |\n")
	sb.WriteString("\nfile_search works on any text file. AST = selectors by node kind and name. Text = selectors by text, regex or line range. Edits to files with a known language are syntax-checked.\n\n")
	sb.WriteString("\\* Vue files are parsed with the HTML grammar\n\n")

	sb.WriteString("## Error Handling\n\n")
	sb.WriteString("All tools return structured errors with:\n")
	sb.WriteString("- **Error code**: Numeric identifier for the error type\n")
	sb.WriteString("- **Message**: Human-readable error description\n")
	sb.WriteString("- **Context**: Additional information about the error\n")
	sb.WriteString("- **Remediation**: Suggested fix for the error\n\n")
	sb.WriteString("See [ERROR_CODES.md](ERROR_CODES.md) for a complete error reference.\n\n")

	sb.WriteString("## See Also\n\n")
	sb.WriteString("- [README.md](../README.md) - Project overview and installation\n")
	sb.WriteString("- [ERROR_CODES.md](ERROR_CODES.md) - Error code reference\n")
	sb.WriteString("- [PERFORMANCE.md](PERFORMANCE.md) - Performance tuning guide\n")

	return sb.String()
}

func main() {
	output := GenerateMarkdown()

	// Default output path
	outputPath := "docs/API.md"
	if len(os.Args) > 1 {
		outputPath = os.Args[1]
	}

	// Ensure docs directory exists
	if err := os.MkdirAll("docs", 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "Error creating docs directory: %v\n", err)
		os.Exit(1)
	}

	if err := os.WriteFile(outputPath, []byte(output), 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "Error writing file: %v\n", err)
		os.Exit(1)
	}

	fmt.Printf("API documentation generated: %s\n", outputPath)
}
