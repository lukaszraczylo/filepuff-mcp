// Package server implements the MCP server for file operations.
package server

// helpFileRead is the full flag documentation and examples for the file_read tool,
// served at filepuff://help/file_read.
const helpFileRead = "# file_read — flags and examples\n\n" +
	"## Token-saving features\n\n" +
	"| Flag | Effect |\n" +
	"|------|--------|\n" +
	"| `previous_etag` | Skip re-reading unchanged files. Returns `[unchanged, etag: ...]` if file is unchanged. |\n" +
	"| `symbol_name` | Read only a named function/struct/class — eliminates an ast_query round-trip. |\n" +
	"| `symbols_only=true` | Return only symbol list (~95% fewer tokens). Requires `include_ast=true`. |\n" +
	"| `mode` | `full` (default) \\| `skeleton` (signatures + `{ ... }` stubs, bodies elided) \\| `symbols_only` (also turns on `include_ast`, so it needs no other flag) |\n" +
	"| `strip` | Remove content classes before line-numbering: `imports`, `license`, `block_comments`. Emits `[stripped: ...]` footer. Line numbers stay aligned to the original file. |\n" +
	"| `no_line_numbers=true` | Omit the `  12│ ` line-number prefix (~10% savings). `line_number_interval=0` has the same effect. |\n" +
	"| `line_number_interval=N` | Print line numbers only every N lines. |\n" +
	"| `compact_line_numbers` | Default `true`: compact `12│` prefix (no padding, no trailing space). Set `false` for the padded `  12│ ` form. |\n" +
	"| `collapse_blank_lines=true` | Collapse consecutive blank lines to one. |\n" +
	"| `max_lines=N` | Truncate output with omitted count notice. Applied after `line_start`/`line_end`. |\n" +
	"| `paths=[...]` | Read multiple files in one call. Each file gets a `--- path ---` header. |\n" +
	"| `force_inline=true` | Return content inline even above the resource-link threshold, and read a file that looks binary. |\n" +
	"| `max_inline_bytes=N` | Per-call inline threshold in bytes. `0` uses the server default (`resource_link_threshold_bytes`, 65536). |\n\n" +
	"A file with a NUL byte in its first 8192 bytes is refused as binary unless `force_inline=true`.\n\n" +
	"All responses include `[etag: hex]` footer (8 hex chars) for use as `previous_etag` in subsequent reads, or as `expected_hash` in `edit_apply`.\n\n" +
	"## Examples\n\n" +
	"```json\n" +
	"// Full file\n" +
	`{"path": "main.go"}` + "\n\n" +
	"// Etag check — returns unchanged notice if file hasn't changed\n" +
	`{"path": "main.go", "previous_etag": "a3f9c2b1"}` + "\n\n" +
	"// Read only one named symbol\n" +
	`{"path": "server.go", "symbol_name": "handleFileRead"}` + "\n\n" +
	"// Skeleton mode — signatures only, bodies elided\n" +
	`{"path": "server.go", "mode": "skeleton"}` + "\n\n" +
	"// Strip imports and license header\n" +
	`{"path": "main.go", "strip": ["imports", "license"]}` + "\n\n" +
	"// Batch read multiple files\n" +
	`{"paths": ["a.go", "b.go"]}` + "\n\n" +
	"// Specific line range\n" +
	`{"path": "main.go", "line_start": 10, "line_end": 50}` + "\n" +
	"```\n"

// helpFileSearch is the full flag documentation and examples for the file_search tool,
// served at filepuff://help/file_search.
const helpFileSearch = "# file_search — flags and examples\n\n" +
	"## Output format\n\n" +
	"Matches grouped by file. Each file section has matching lines prefixed by `L{line}│` and context lines prefixed by `   │`. Zero matches: `No matches found.`\n\n" +
	"## Flags\n\n" +
	"| Flag | Effect |\n" +
	"|------|--------|\n" +
	"| `verbose=true` | Emit `Found N matches in M files:` preamble (v1 behaviour). Default: false. |\n" +
	"| `cluster=true` | Coalesce consecutive match lines into ranges (`L12-14│ text`). Drops context lines for density. |\n" +
	"| `cursor` | Opaque pagination token from a previous truncated response — fetches next page. |\n" +
	"| `max_results` | Page size for pagination (default: the `max_search_results` config value, 50). Re-run with `cursor` to get next page. |\n" +
	"| `context_lines` | Number of context lines around matches (default: 0). |\n" +
	"| `ignore_case` | Case-insensitive search. |\n" +
	"| `regex` | Treat pattern as regex (default: true). |\n" +
	"| `file_types` | Restrict to file extensions, e.g. `[\"go\", \"ts\"]`. |\n" +
	"| `paths` | Paths to search in (defaults to workspace root). Paths outside the workspace root are dropped with a warning. |\n" +
	"| `globs` | ripgrep `--glob` filters, e.g. `[\"*.go\", \"!*_test.go\"]`. A leading `!` excludes. Absolute paths and `..` are rejected. |\n" +
	"| `include_hidden=true` | Search hidden files and directories (dotfiles). `.git` is never searched, in any letter case. Default: false. |\n\n" +
	"Non-fatal problems print as `[warning: ...]` lines at the top of the output, for example dropped paths, ripgrep read errors, or a search stopped at its match cap.\n\n" +
	"The search stops after 10000 matches. The total is then a lower bound and later pages can differ. Relative paths resolve against the workspace root.\n\n" +
	"## Examples\n\n" +
	"```json\n" +
	"// Search for error-returning functions in Go files\n" +
	`{"pattern": "func.*Error", "file_types": ["go"], "max_results": 20}` + "\n\n" +
	"// Case-insensitive literal search\n" +
	`{"pattern": "TODO", "ignore_case": true}` + "\n\n" +
	"// Paginated search — fetch next page\n" +
	`{"pattern": "import", "max_results": 50, "cursor": "<token from previous response>"}` + "\n\n" +
	"// Only non-test Go files\n" +
	`{"pattern": "http.Get", "globs": ["*.go", "!*_test.go"]}` + "\n\n" +
	"// Clustered — dense view of many matches\n" +
	`{"pattern": "return err", "file_types": ["go"], "cluster": true}` + "\n" +
	"```\n"

// helpASTQuery is the full flag documentation and examples for the ast_query tool,
// served at filepuff://help/ast_query.
const helpASTQuery = "# ast_query — flags and examples\n\n" +
	"## Output format\n\n" +
	"Entries in format `**file:line** (node_type)` with code blocks and captured variables (`$NAME=value`). Zero matches: `No matches found.`\n\n" +
	"## Flags\n\n" +
	"| Flag | Effect |\n" +
	"|------|--------|\n" +
	"| `verbose=true` | Emit `Found N match(es):` preamble (v1 behaviour). Default: false. |\n" +
	"| `format` | `compact` (default, one line per match) \\| `verbose` (full code+captures) \\| `location` (file:line only) |\n" +
	"| `cursor` | Opaque pagination token from a previous truncated response — fetches next page. |\n" +
	"| `max_results` | Page size, 1-1000 (default: 50). |\n" +
	"| `in_file` | Only search files matching this glob (slash path or base name). |\n" +
	"| `not_in_file` | Skip files matching this glob (slash path or base name). |\n" +
	"| `name_exact` | Exact symbol name to match. |\n" +
	"| `name_matches` | Regex pattern to filter by name. |\n" +
	"| `kind_in` | Node types to match (e.g. `function_declaration`, `class_declaration`). |\n" +
	"| `paths` | Paths to search in (defaults to workspace root). |\n\n" +
	"## Pattern placeholders\n\n" +
	"| Placeholder | Meaning |\n" +
	"|-------------|----------|\n" +
	"| `$NAME` | Matches a single node, captures as `$NAME` |\n" +
	"| `$$$ARGS` | Matches zero or more nodes (variadic capture) |\n" +
	"| `$_` | Wildcard — matches any single node, no capture |\n\n" +
	"## Matching semantics (important)\n\n" +
	"The pattern is parsed with the grammar of the target language and matched against the code structurally. " +
	"`$NAME` binds one node, `$$$ARGS` binds zero or more nodes, and `$_` matches without binding. " +
	"A name used twice in one pattern must bind the same text both times. " +
	"So `func $NAME($$$ARGS) error` matches only functions that return `error`.\n\n" +
	"If the pattern does not parse as code in the target language, the tool falls back to keyword and kind matching " +
	"and ends the output with a `[notice: pattern could not be parsed as code, ...]` line, also when there are zero matches. " +
	"The fallback does not enforce argument or return-type shapes: the leading keyword and placeholders select the node kind only.\n\n" +
	"`name_exact`, `name_matches` and `kind_in` are applied as filters in both modes.\n\n" +
	"## Scope\n\n" +
	"The walk skips hidden directories (dot-prefixed) and dependency directories " +
	"(`node_modules`, `vendor`, `bower_components`) — these hold third-party code that would " +
	"flood results. To query inside one, name it explicitly in `paths` (e.g. `\"paths\": [\"vendor/foo\"]`); " +
	"the targeted root is never skipped. Note: unlike file_search, ast_query does not consult .gitignore.\n\n" +
	"## Examples\n\n" +
	"```json\n" +
	"// Go functions/methods that return error\n" +
	`{"pattern": "func $NAME($$$ARGS) error", "language": "go"}` + "\n\n" +
	"// Python classes\n" +
	`{"pattern": "class $NAME: $$$BODY", "language": "python"}` + "\n\n" +
	"// Specific named function\n" +
	`{"pattern": "func $NAME($$$ARGS)", "language": "go", "name_exact": "NewServer"}` + "\n\n" +
	"// Skip test files\n" +
	`{"pattern": "func $NAME($$$ARGS)", "language": "go", "not_in_file": "*_test.go"}` + "\n\n" +
	"// Compact output — one line per match\n" +
	`{"pattern": "func $NAME($$$ARGS) error", "language": "go", "format": "compact"}` + "\n" +
	"```\n"

// helpLSPQuery is the full flag documentation and examples for the lsp_query tool,
// served at filepuff://help/lsp_query.
const helpLSPQuery = "# lsp_query — flags and examples\n\n" +
	"## Actions\n\n" +
	"### hover\n" +
	"Returns type/doc from LSP, falls back to AST node info. `verbose=true` adds `**Symbol Information**` header.\n\n" +
	"### definition\n" +
	"Returns `file:line:col` + 3-line code preview for each definition. `verbose=true` adds `Found N definition(s):` header.\n\n" +
	"### references\n" +
	"Returns references grouped by file. Flags:\n" +
	"- `include_declaration` (default true) — include the declaration itself\n" +
	"- `compact=true` — collapse to one line per file\n" +
	"- `verbose=true` — add `Found N reference(s):` header\n\n" +
	"Note: `include_declaration` and `compact` are errors when used with actions other than `references`.\n\n" +
	"### rename\n" +
	"Needs `new_name`. Returns the edits the language server proposes, listed per file. It never writes them. " +
	"Apply the edits with `edit_apply`. `new_name` is an error for any other action.\n\n" +
	"### diagnostics\n" +
	"Takes only `file` (and `verbose`). `line`, `column`, `symbol_name` and `symbol_kind` are errors. " +
	"The call waits up to 5 seconds for the language server to publish. An empty result after the wait can mean the server is still analysing, so retry.\n\n" +
	"Requests time out after `lsp_timeout` (default 10s, env `MCP_LSP_TIMEOUT`).\n\n" +
	"## Position: line+column or symbol_name\n\n" +
	"Give the position directly with `line`+`column`, or pass `symbol_name` (optionally `symbol_kind`) to " +
	"resolve it from the AST — handy when you know the name but not the coordinates. Ambiguous or unknown " +
	"names return an error (with candidates / a 'did you mean' hint).\n\n" +
	"## Examples\n\n" +
	"```json\n" +
	"// Hover — type/doc at position\n" +
	`{"action": "hover", "file": "server.go", "line": 45, "column": 6}` + "\n\n" +
	"// Definition by symbol name — no line/column needed\n" +
	`{"action": "definition", "file": "server.go", "symbol_name": "NewServer"}` + "\n\n" +
	"// Definition — where is this symbol defined?\n" +
	`{"action": "definition", "file": "handler.go", "line": 23, "column": 10}` + "\n\n" +
	"// References — all usages\n" +
	`{"action": "references", "file": "types.go", "line": 5, "column": 6}` + "\n\n" +
	"// References — compact (one line per file)\n" +
	`{"action": "references", "file": "types.go", "line": 5, "column": 6, "compact": true}` + "\n\n" +
	"// Rename preview — nothing is written\n" +
	`{"action": "rename", "file": "types.go", "line": 5, "column": 6, "new_name": "Config"}` + "\n\n" +
	"// Diagnostics for a file\n" +
	`{"action": "diagnostics", "file": "types.go"}` + "\n" +
	"```\n"

// helpEditApply is the full flag documentation and examples for the edit_apply tool,
// served at filepuff://help/edit_apply.
const helpEditApply = "# edit_apply — flags and examples\n\n" +
	"## Response format (`response` flag)\n\n" +
	"| Value | Output |\n" +
	"|-------|--------|\n" +
	"| `count` (default) | `+3 -1` added/removed line counts only |\n" +
	"| `diff` | Full unified diff of changes made |\n" +
	"| `none` | Empty response (silent success) |\n\n" +
	"`compact_response=true` is a deprecated alias for `response=\"count\"` kept for pre-v2 compatibility.\n\n" +
	"For code files (Go, TypeScript, JavaScript, Python, C, C++, Rust) syntax is validated before writing — the edit is rejected if it adds syntax errors compared with the original file.\n\n" +
	"## Operations\n\n" +
	"`replace`, `insert_before`, `insert_after`, `delete` and `create`. `create` writes `new_content` to a new file, creates missing parent directories, " +
	"fails if the path already exists and needs no selector. For a file with a known language, `create` refuses content that has syntax errors.\n\n" +
	"Writes are atomic: a temporary file in the target directory, then a rename. Files with several hard links, or in a directory that does not allow a temporary file, are written in place. Extended attributes and ACLs can be lost on the atomic path. Paths in a sibling git worktree or the main tree are writable when `allow_worktrees` is on, but never inside a `.git` directory.\n\n" +
	"## Formatting\n\n" +
	"When the operator sets `MCP_FORMATTERS`, the formatter for the file's language runs on the new content of every operation, including `create`, before syntax validation and before the diff is built. Pass `format=false` to skip it. If the formatter fails or times out, the unformatted content is written and the response adds a `warning:` line. A successful run adds `formatted: true`.\n\n" +
	"## Guards\n\n" +
	"- `expected_hash`: etag from `file_read` (at least 8 hex chars). If the file differs, the edit aborts with `file changed on disk`.\n" +
	"- Writes to `.git` and `.mcp-filepuff.json` are denied.\n" +
	"- `new_content` is limited by `max_edit_size` (default 100 KB) and the target file by `max_file_size` (default 10 MB).\n\n" +
	"## new_content handling\n\n" +
	"`new_content` is inserted **verbatim**. Send it as normal JSON — real newlines (or JSON `\\n`), with quotes JSON-escaped as usual. The server does not re-interpret escape sequences, so literal backslash sequences in source (`\\n`, `\\t`, `\\\\`, regexes, Windows paths) are written exactly as given. Indentation is not auto-applied — include the leading whitespace you want. Line endings are normalized to the file's existing convention (LF or CRLF).\n\n" +
	"## Selector types\n\n" +
	"### AST-mode selectors (code files)\n" +
	"- `selector_kind` — AST node type (e.g. `function_declaration`, `class_declaration`)\n" +
	"- `selector_name` — symbol name to match\n\n" +
	"### Text-mode selectors (all files)\n" +
	"- `selector_text` — exact text to match (must be unique, or use `selector_index`)\n" +
	"- `selector_pattern` — regex pattern to match (must be unique, or use `selector_index`)\n" +
	"- `selector_line` / `selector_line_end` — line range\n\n" +
	"### Shared\n" +
	"- `selector_index` — 0-based index of the match to use. Required when the selector matches more than once: the error lists the match lines.\n\n" +
	"## Examples\n\n" +
	"```json\n" +
	"// AST mode — replace a named function\n" +
	"{\n" +
	`  "file": "main.go",` + "\n" +
	`  "operation": "replace",` + "\n" +
	`  "selector_kind": "function_declaration",` + "\n" +
	`  "selector_name": "Hello",` + "\n" +
	`  "new_content": "func Hello() {\n\treturn\n}"` + "\n" +
	"}\n\n" +
	"// Text mode — replace a markdown header\n" +
	"{\n" +
	`  "file": "README.md",` + "\n" +
	`  "operation": "replace",` + "\n" +
	`  "selector_text": "## Old Header",` + "\n" +
	`  "new_content": "## New Header"` + "\n" +
	"}\n\n" +
	"// Line range replacement\n" +
	"{\n" +
	`  "file": "config.yaml",` + "\n" +
	`  "operation": "replace",` + "\n" +
	`  "selector_line": 5,` + "\n" +
	`  "selector_line_end": 10,` + "\n" +
	`  "new_content": "key: value"` + "\n" +
	"}\n\n" +
	"// Create a new file\n" +
	"{\n" +
	`  "file": "notes/todo.md",` + "\n" +
	`  "operation": "create",` + "\n" +
	`  "new_content": "# Todo\n"` + "\n" +
	"}\n\n" +
	"// Guard against concurrent changes with the etag from file_read\n" +
	"{\n" +
	`  "file": "main.go",` + "\n" +
	`  "operation": "delete",` + "\n" +
	`  "selector_name": "Hello",` + "\n" +
	`  "expected_hash": "a3f9c2b1"` + "\n" +
	"}\n\n" +
	"// Request full diff in response\n" +
	"{\n" +
	`  "file": "main.go",` + "\n" +
	`  "operation": "replace",` + "\n" +
	`  "selector_name": "Hello",` + "\n" +
	`  "new_content": "func Hello() {}",` + "\n" +
	`  "response": "diff"` + "\n" +
	"}\n" +
	"```\n"
