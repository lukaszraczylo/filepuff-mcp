# mcp-filepuff

A Go-based MCP (Model Context Protocol) server for Claude Code providing intelligent file operations with fast search, AST-aware querying, LSP integration, and safe editing capabilities.

## Features

- **Fast Text Search**: Powered by ripgrep for blazing-fast code search with regex support
- **AST-Aware File Reading**: Read files with symbol extraction using Tree-sitter
- **Code Pattern Matching**: Query code with structural patterns and `$VAR` capture placeholders
- **LSP Integration**: Hover, go-to-definition, find references, rename preview and diagnostics via language servers (lsp_query)
- **Safe Editing**: AST-aware file editing that rejects edits adding syntax errors, with an optional etag guard and file creation (edit_apply)
- **Multi-Language Support**: Go, TypeScript, JavaScript, Python, C, C++, Rust, HTML, Vue, Elixir (see [Supported Languages](#supported-languages))
- **Token Efficient**: Optimized for minimal token usage with symbols-only mode and output limiting

## Installation

### Quick Install (Recommended)

Install the latest version with a single command:

```bash
curl -sSL https://raw.githubusercontent.com/lukaszraczylo/filepuff-mcp/main/scripts/install.sh | bash
```

This script will:
- Automatically detect your platform (OS and architecture)
- Download the latest release
- Verify checksums
- Install to `~/.local/bin` (or `/usr/local/bin` if needed)
- Make the binary executable

### Docker

```bash
docker pull ghcr.io/lukaszraczylo/filepuff-mcp:latest
```

The MCP server communicates over stdio. Mount your workspace and run with `-i`:

```bash
docker run -i --rm -v /path/to/workspace:/workspace ghcr.io/lukaszraczylo/filepuff-mcp:latest -workspace /workspace
```

The image includes `git` and `ripgrep` and runs as the non-root user `filepuff` (uid 10001). The mounted workspace must be readable, and for edits writable, by that uid.

Claude Code configuration (`.claude/settings.json`):
```json
{
  "mcpServers": {
    "filepuff": {
      "command": "docker",
      "args": ["run", "-i", "--rm", "-v", ".:/workspace", "ghcr.io/lukaszraczylo/filepuff-mcp:latest", "-workspace", "/workspace"]
    }
  }
}
```

### Manual Installation

Download pre-built binaries from the [releases page](https://github.com/lukaszraczylo/filepuff-mcp/releases):

```bash
# macOS (ARM64)
curl -L https://github.com/lukaszraczylo/filepuff-mcp/releases/latest/download/mcp-filepuff_<version>_darwin_arm64.tar.gz | tar xz
mv mcp-filepuff ~/.local/bin/

# macOS (AMD64)
curl -L https://github.com/lukaszraczylo/filepuff-mcp/releases/latest/download/mcp-filepuff_<version>_darwin_amd64.tar.gz | tar xz
mv mcp-filepuff ~/.local/bin/

# Linux (ARM64)
curl -L https://github.com/lukaszraczylo/filepuff-mcp/releases/latest/download/mcp-filepuff_<version>_linux_arm64.tar.gz | tar xz
mv mcp-filepuff ~/.local/bin/

# Linux (AMD64)
curl -L https://github.com/lukaszraczylo/filepuff-mcp/releases/latest/download/mcp-filepuff_<version>_linux_amd64.tar.gz | tar xz
mv mcp-filepuff ~/.local/bin/

# Windows (PowerShell)
Invoke-WebRequest -Uri "https://github.com/lukaszraczylo/filepuff-mcp/releases/latest/download/mcp-filepuff_<version>_windows_amd64.zip" -OutFile mcp-filepuff.zip
Expand-Archive mcp-filepuff.zip -DestinationPath $env:USERPROFILE\.local\bin
```

Replace `<version>` with the actual version (e.g., `v1.0.0`).

### Prerequisites

- [ripgrep](https://github.com/BurntSushi/ripgrep) (`rg`) installed and in PATH. Without it the server starts but does not register `file_search`. The Docker image already includes it.

### Optional Dependencies (for LSP features)

- `gopls` - Go language server
- `typescript-language-server` - TypeScript/JavaScript language server
- `pylsp` - Python language server
- `clangd` - C/C++ language server
- `rust-analyzer` - Rust language server

### Build from Source

```bash
git clone https://github.com/lukaszraczylo/filepuff-mcp.git
cd filepuff-mcp
make build
```

The binary will be available at `bin/mcp-filepuff`.

### Install via Claude Code

After downloading or building the binary, configure it in Claude Code:

1. **Create or edit `~/.config/claude-code/claude_desktop_config.json`**:

```json
{
  "mcpServers": {
    "filepuff": {
      "command": "/usr/local/bin/mcp-filepuff",
      "args": ["-workspace", "/path/to/your/workspace", "-log-level", "info"]
    }
  }
}
```

2. **Restart Claude Code** to load the MCP server

3. **Verify** by asking Claude to read a file with `file_read`, or run `mcp-filepuff -version` to check the binary.

See the [Claude Code MCP documentation](https://code.claude.com/docs/en/mcp) for more details.

### Recommended Claude Code Configuration

#### Selective Tool Deferral

For optimal performance, keep the most frequently used tools loaded at startup and defer the rest. This follows [Anthropic's recommended practice](https://www.anthropic.com/engineering/advanced-tool-use) of loading 3-5 high-use tools immediately:

```json
{
  "mcpServers": {
    "filepuff": {
      "command": "mcp-filepuff",
      "args": ["-workspace", "."],
      "alwaysAllow": ["file_read", "file_search", "edit_apply"]
    }
  }
}
```

This keeps `file_read`, `file_search`, and `edit_apply` immediately available while deferring less frequently used tools (`ast_query`, `lsp_query`).

#### System Prompt Guidance

Add the following to your `CLAUDE.md` to help Claude understand the available tool categories:

```markdown
You have access to filepuff MCP tools providing:
- File reading with AST symbol summaries (file_read)
- Fast regex search powered by ripgrep (file_search)
- Structural code pattern matching across 10 languages (ast_query)
- LSP-powered hover, go-to-definition, find-references, rename preview and diagnostics (lsp_query)
- AST-aware file editing with syntax validation and file creation (edit_apply)
```

## Usage

### Running the Server (Standalone)

```bash
./bin/mcp-filepuff -workspace /path/to/workspace
```

### Command Line Options

- `-workspace string`: Workspace root directory (default: current directory)
- `-log-level string`: Log level - debug, info, warn, error (default: "info")
- `-log-file string`: Log file path (default: stderr)
- `-version`: Print version, commit and build date, then exit

### Configuration

Precedence, highest first: CLI flags, environment variables, config file, defaults.

1. **Environment Variables**:
   - `MCP_WORKSPACE_ROOT`: Workspace root directory
   - `MCP_LSP_TIMEOUT`: LSP request timeout as a Go duration (default "10s", e.g., "30s" or "2m"). An unparseable value is ignored.
   - `MCP_SEARCH_TIMEOUT`: Search timeout as a Go duration (default "30s")
   - `MCP_ENABLE_LSP`: Set to "false" or "0" to disable LSP (default on)
   - `MCP_FOLLOW_SYMLINKS`: Set to "false" or "0" to stop following symbolic links (default on)
   - `MCP_RESPECT_GITIGNORE`: Set to "false" or "0" to stop respecting .gitignore files (default on)
   - `MCP_ALLOW_WORKTREES`: Set to "false" or "0" to reject paths outside the workspace root, including git worktrees (default on)
   - `MCP_FORMATTERS`: JSON object that maps a language name to a formatter command, for example `{"go":"gofmt","typescript":"prettier --stdin-filepath {file}"}`. See [Formatters](#formatters). Default: none
   - `MCP_FORMATTER_TIMEOUT`: Formatter timeout as a Go duration (default "5s"). An unparseable or non-positive value is ignored.

   The boolean variables can only switch a feature off. Any other value leaves the default.

2. **Config File**: Create `.mcp-filepuff.json` in the workspace root. Keys and defaults:
   ```json
   {
     "enable_lsp": true,
     "follow_symlinks": true,
     "respect_gitignore": true,
     "allow_worktrees": true,
     "lsp_timeout": 10000000000,
     "search_timeout": 30000000000,
     "max_file_size": 10485760,
     "max_parse_size": 10485760,
     "max_search_results": 50,
     "max_edit_size": 102400,
     "resource_link_threshold_bytes": 65536
   }
   ```
   Durations in the file are integer nanoseconds. Sizes are bytes. `max_file_size`, `max_parse_size` and `max_edit_size` are capped at 100 MB and `max_search_results` at 100000. `workspace_root` in the file is ignored. The file is untrusted input: it can set `allow_worktrees` and `follow_symlinks` to `false` but never to `true`. A `formatters` key in the file is ignored with a warning, because formatters run commands. Use `MCP_FORMATTERS`.

#### Formatters

`edit_apply` can run a formatter on the new content. Set `MCP_FORMATTERS` in the server environment (not in `.mcp-filepuff.json`, which is untrusted):

```sh
MCP_FORMATTERS='{"go":"gofmt","python":"black -q -"}'
```

- Keys are language names such as `go`, `typescript`, `python`. An unknown language or an empty command is skipped with a warning. Invalid JSON disables all formatters.
- The command is split on whitespace and run without a shell. The token `{file}` in an argument becomes the absolute target path.
- The formatter reads the new file content on stdin and writes the formatted content to stdout. It runs in the workspace root and stops after `MCP_FORMATTER_TIMEOUT`.
- It applies to every operation, including `create`, before syntax validation. The diff shows the formatted content.
- If the formatter fails, times out or prints nothing, the unformatted content is written. The response adds a `warning:` line with the first line of stderr. Success adds `formatted: true`.
- Pass `format=false` to `edit_apply` to skip the formatter for one call.

#### Relative paths

A relative path in any tool resolves against the workspace root, not the server's working directory.

#### Worktrees

With `allow_worktrees` on, a path outside the workspace root is allowed only when it lies in the main working tree or a linked worktree of the git repository whose top level is the workspace root. The allowance covers writes as well as reads, so `edit_apply` can change files in a sibling worktree or the main tree, but never inside a `.git` directory. A workspace that is only a subdirectory of a repository gains nothing. The server checks that each worktree entry in the repository points back at its own `.git` file, so a forged `.git` file does not widen access.

#### Protected paths

`edit_apply` denies writes to `.git` and `.mcp-filepuff.json`.

### Claude Code Integration

To use mcp-filepuff with Claude Code, add it to your MCP server configuration:

1. **Global Configuration** (`~/.config/claude-code/mcp_servers.json`):
   ```json
   {
     "mcpServers": {
       "filepuff": {
         "command": "/path/to/mcp-filepuff",
         "args": ["-workspace", "/path/to/your/workspace"]
       }
     }
   }
   ```

2. **Project-specific Configuration** (`.claude/mcp_servers.json` in your project):
   ```json
   {
     "mcpServers": {
       "filepuff": {
         "command": "mcp-filepuff",
         "args": ["-workspace", "."]
       }
     }
   }
   ```

After configuration, Claude Code will have access to all mcp-filepuff tools for enhanced file operations.

### Making Claude Code Prefer Filepuff Tools

By default, Claude Code uses its built-in file operation tools. To make it prefer filepuff's enhanced tools, add instructions to your `CLAUDE.md` file:

**Global Configuration** (`~/.claude/CLAUDE.md`):
```markdown
# MCP Tool Preferences

When performing file operations, prefer filepuff MCP tools over built-in equivalents:

| Operation | Use This | Instead Of |
|-----------|----------|------------|
| Read files | `mcp__filepuff__file_read` | Read |
| Search content | `mcp__filepuff__file_search` | Grep |
| AST pattern search | `mcp__filepuff__ast_query` | Grep/Glob |
| Edit files | `mcp__filepuff__edit_apply` | Edit |
| Find definitions | `mcp__filepuff__lsp_query` with `action: definition` | Grep |
| Find references | `mcp__filepuff__lsp_query` with `action: references` | Grep |
| Symbol info | `mcp__filepuff__lsp_query` with `action: hover` | - |

Benefits of filepuff tools:
- AST-aware operations that understand code structure
- LSP integration for accurate symbol navigation
- Syntax validation before applying edits
```

You can also place this in a project-specific `CLAUDE.md` or `.claude/CLAUDE.md` file.

**Optional: Restrict Built-in Tools**

To enforce filepuff usage, add permission restrictions in `.claude/settings.json`:
```json
{
  "permissions": {
    "deny": ["Read", "Edit", "Grep"]
  }
}
```

## Available Tools

The server registers five tools: `file_search`, `file_read`, `ast_query`, `lsp_query` and `edit_apply`. `file_search` is registered only when ripgrep is found. `lsp_query` is registered only when LSP is enabled. Each tool also has a help resource, `filepuff://help/<tool>`, with flags and examples. See [docs/API.md](docs/API.md) for the full parameter tables.

### `file_search`
Search for text patterns in files using ripgrep.

**Parameters**:
- `pattern` (required): The search pattern (regex by default)
- `paths`: Paths to search in (defaults to workspace root). Paths outside the workspace root are dropped with a warning.
- `file_types`: File types to search (e.g., ["go", "ts", "py"])
- `globs`: ripgrep `--glob` filters (e.g., ["*.go", "!*_test.go"]). A leading `!` excludes. Absolute paths and `..` are rejected.
- `ignore_case`: Case insensitive search
- `include_hidden`: Search hidden files and directories (default: false). `.git` is never searched, whatever the case of its name or the globs.
- `regex`: Treat pattern as regex (default: true)
- `context_lines`: Number of context lines around matches (default: 0)
- `max_results`: Page size (default: the `max_search_results` config value, 50)
- `cluster`: Coalesce consecutive match lines into ranges (default: false)
- `cursor`: Pagination cursor from a truncated response
- `verbose`: Emit a "Found N matches in M files:" preamble (default: false)

Non-fatal problems appear as `[warning: ...]` lines at the top of the output. file_search stops after 10000 matches. The total is then a lower bound, later pages can differ, and a warning says so.

---

### `file_read`
Read a file's contents with optional line range and AST symbol summary. Supports token-efficient modes for AI assistants.

**Parameters**:
- `path`: Path to the file to read (required unless `paths` is given)
- `paths`: Read several files in one call. Overrides `path`.
- `previous_etag`: Etag from an earlier read. If the file is unchanged, the response is `[unchanged, etag: ...]` with no content.
- `symbol_name`, `symbol_kind`: Read only the named symbol. `symbol_kind` is one of function, method, struct, class, interface, type, enum, trait, constant, module.
- `line_start`: Starting line number (1-indexed)
- `line_end`: Ending line number (inclusive)
- `include_ast`: Include AST symbol summary (functions, classes, types, etc.)
- `symbols_only`: **[Token Efficient]** Return only symbol summary without file content. Requires `include_ast=true`. Reduces token usage by ~90-98%.
- `mode`: `full` (default), `skeleton` (signatures with `{ ... }` stubs) or `symbols_only`. `mode=symbols_only` also turns on `include_ast`.
- `strip`: Remove content classes before line numbering. Values: `imports`, `license`, `block_comments`. Adds a `[stripped: ...]` footer. Line numbers stay aligned to the original file.
- `max_lines`: **[Token Efficient]** Maximum number of lines to return. Applied after `line_start`/`line_end`.
- `no_line_numbers`, `line_number_interval`, `compact_line_numbers`, `collapse_blank_lines`: Line-number and blank-line formatting. `compact_line_numbers` defaults to true (`12│` instead of `  12│ `).
- `force_inline`: Return content inline even above the resource-link threshold, and read a file that looks binary.
- `max_inline_bytes`: Per-call inline threshold in bytes (default: `resource_link_threshold_bytes`, 65536). Larger output is returned as a `filepuff://read` resource link.

A file with a NUL byte in its first 8192 bytes is refused as binary unless `force_inline=true`. Every response ends with an `[etag: ...]` footer.

**Example Output with AST**:
```
**server.go** (245 lines, go)

Symbols:
  func NewServer  L12
  func (Server).Start  L45
  struct Server  L5
  type Config  L150

---

   12│ func NewServer(config Config) *Server {
   13│     return &Server{config: config}
   14│ }
```

**Token-Efficient Example (symbols_only)**:
```json
{"path": "server.go", "include_ast": true, "symbols_only": true}
```
Returns only the symbol summary (~500 tokens instead of ~8,000 tokens for the full file):
```
**server.go** (245 lines, go)

Symbols:
  func NewServer  L12
  func (Server).Start  L45
  struct Server  L5
  type Config  L150
```

**Token-Efficient Example (max_lines)**:
```json
{"path": "server.go", "max_lines": 50}
```
Returns first 50 lines with a truncation notice if the file is longer.

---

### `ast_query`
Search for code patterns in source files. The pattern is parsed with the target language's grammar and matched structurally.

**Parameters**:
- `pattern` (required): Code pattern with placeholders
  - `$NAME` - capture one node
  - `$$$ARGS` - capture zero or more nodes
  - `$_` - wildcard (match but don't capture)
- `language` (required): Target language (go, typescript, javascript, python, c, cpp, html, vue, elixir, rust)
- `paths`: Paths to search in
- `name_matches`: Regex pattern to filter by name
- `name_exact`: Exact name to match
- `kind_in`: Node types to match (e.g., function_declaration)
- `in_file`, `not_in_file`: Glob (slash path or base name) that files must, or must not, match
- `max_results`: Maximum number of results, 1-1000 (default: 50)
- `format`: `compact` (default), `verbose` or `location`
- `cursor`, `verbose`: Pagination cursor and "Found N match(es):" preamble

A name used twice in one pattern must bind the same text both times. If the pattern does not parse as code in the target language, the tool falls back to keyword and kind matching. The output then ends with a `[notice: pattern could not be parsed as code, ...]` line, and argument and return-type shapes are not enforced. Narrow such a query with `name_exact`, `name_matches` and `kind_in`. Hidden directories and `node_modules`, `vendor` and `bower_components` are skipped unless named in `paths`. `.gitignore` is not read.

**Examples**:
```json
// Find all Go functions returning error
{"pattern": "func $NAME($$$ARGS) error", "language": "go"}

// Find all Python classes
{"pattern": "class $NAME: $$$BODY", "language": "python"}

// Go functions outside test files
{"pattern": "func $NAME($$$ARGS)", "language": "go", "not_in_file": "*_test.go"}
```

---

### `lsp_query`
Query a language server. Give the position as `line` and `column`, or pass `symbol_name` (optionally with `symbol_kind`) to resolve it from the AST.

**Parameters**:
- `action` (required): `hover`, `definition`, `references`, `rename` or `diagnostics`
- `file` (required): Path to the file
- `symbol_name`, `symbol_kind`: Resolve the position from a named symbol. Cannot be combined with `line`/`column`.
- `line`, `column`: 1-indexed position. Required unless `symbol_name` is given.
- `include_declaration`: Include the declaration (default: true). `references` only.
- `compact`: One line per file (default: true). `references` only.
- `new_name`: New identifier. Required for `rename`, an error for other actions.
- `verbose`: Emit a count or header preamble (default: false)

`rename` returns a per-file list of the edits the language server proposes and never writes them. `diagnostics` takes only `file` and waits up to 5 seconds for the server to publish. Requests time out after `lsp_timeout` (default 10s).

**Examples**:
```json
{"action": "hover", "file": "server.go", "line": 25, "column": 10}
{"action": "definition", "file": "server.go", "symbol_name": "NewServer"}
{"action": "rename", "file": "types.go", "line": 5, "column": 6, "new_name": "Config"}
{"action": "diagnostics", "file": "server.go"}
```

---

### `edit_apply`
Apply an edit to a file, or create a new one. Uses AST-aware editing for code files (Go, TypeScript, JavaScript, Python, C, C++, Rust) and text-based editing for other files. For files with a known language, an edit that adds syntax errors compared with the original is rejected.

**Parameters**:
- `file` (required): Path to the file to edit
- `operation` (required): `replace`, `insert_before`, `insert_after`, `delete` or `create`
- `new_content`: New content (required for replace, insert and create). Inserted verbatim.
- `expected_hash`: Etag from `file_read` (at least 8 hex chars). If the file differs, the edit aborts with `file changed on disk`.
- `response`: `count` (default, e.g. `+3 -1`), `diff` or `none`

`create` writes `new_content` to a new file, creates missing parent directories, fails if the path exists and needs no selector. For a file with a known language, `create` refuses content that has syntax errors. Writes to `.git` and `.mcp-filepuff.json` are denied.

**AST-mode selectors** (for code files):
- `selector_kind`: Node type to match (e.g., function_declaration)
- `selector_name`: Name of the symbol to match

**Shared selectors**:
- `selector_line`: Line number (1-indexed). For AST mode: narrows search. For text mode: start of line range.
- `selector_index`: 0-based index of the match to use. Required when the selector matches more than once: the error lists the match lines.

**Text-mode selectors** (for non-code files or explicit text matching):
- `selector_line_end`: End line number for range selection
- `selector_text`: Exact text to match
- `selector_pattern`: Regex pattern to match

**Example (AST mode - Go file)**:
```json
{
  "file": "server.go",
  "operation": "replace",
  "selector_kind": "function_declaration",
  "selector_name": "Hello",
  "new_content": "func Hello() {\n\tprintln(\"New Hello\")\n}"
}
```

**Example (Text mode - Markdown file)**:
```json
{
  "file": "README.md",
  "operation": "replace",
  "selector_text": "## Installation",
  "new_content": "## Getting Started"
}
```

**Example (Text mode - JSON with regex)**:
```json
{
  "file": "package.json",
  "operation": "replace",
  "selector_pattern": "\"version\":\\s*\"[^\"]+\"",
  "new_content": "\"version\": \"2.0.0\""
}
```

**Example (Text mode - Line range)**:
```json
{
  "file": "config.yaml",
  "operation": "replace",
  "selector_line": 5,
  "selector_line_end": 10,
  "new_content": "database:\n  host: production.db.example.com\n  port: 5432"
}
```

**Example (create a file)**:
```json
{
  "file": "notes/todo.md",
  "operation": "create",
  "new_content": "# Todo\n"
}
```

## Supported Languages

| Language | Extensions | ast_query | LSP | edit_apply |
|----------|-----------|-----------|-----|------------|
| Go | .go | Yes | gopls | AST |
| TypeScript | .ts, .tsx, .mts, .cts | Yes | typescript-language-server | AST |
| JavaScript | .js, .jsx, .mjs, .cjs | Yes | typescript-language-server | AST |
| Python | .py, .pyw | Yes | pylsp | AST |
| C | .c, .h | Yes | clangd | AST |
| C++ | .cpp, .cc, .cxx, .hpp, .hxx, .hh | Yes | clangd | AST |
| Rust | .rs | Yes | rust-analyzer | AST |
| HTML | .html, .htm | Yes | - | Text |
| Vue | .vue | Yes* | - | Text |
| Elixir | .ex, .exs | Yes | - | Text |
| JSON | .json | No | - | Text |
| YAML | .yaml, .yml | No | - | Text |

`file_search` works on any text file. AST means selectors by node kind and name. Text means selectors by text, regex or line range. Edits to files with a known language are syntax-checked.

\* Vue files are parsed with the HTML grammar

## Development

### Build

```bash
make build
```

### Run Tests

```bash
make test
```

### Lint

```bash
make lint
```

### Clean

```bash
make clean
```

## Project Structure

```
.
├── cmd/
│   ├── docgen/             # Generates docs/API.md (make docs)
│   └── mcp-filepuff/       # Main entry point
├── internal/
│   ├── config/             # Configuration management
│   ├── edit/               # AST-aware editing engine
│   ├── lsp/                # LSP client and manager
│   ├── parser/             # Tree-sitter integration
│   ├── query/              # AST pattern matching
│   ├── search/             # Ripgrep wrapper
│   └── server/             # MCP server implementation
├── pkg/
│   └── protocol/           # Shared types
├── .github/
│   └── workflows/          # CI configuration
├── Makefile               # Build automation
└── .goreleaser.yaml       # Release configuration
```

## Architecture

### High-Level Overview

```
┌─────────────────────────────────────────────────────────┐
│                    MCP Server                           │
├─────────────────────────────────────────────────────────┤
│  Tools: file_search, file_read, ast_query,             │
│         lsp_query, edit_apply                           │
├─────────────────────────────────────────────────────────┤
│                    Core Engines                         │
├───────────┬─────────────┬────────────┬─────────────────┤
│  Search   │   Parser    │    LSP     │     Edit        │
│ (ripgrep) │(tree-sitter)│  Manager   │    Engine       │
└───────────┴─────────────┴────────────┴─────────────────┘
```

### Detailed Sequence Diagrams

#### LSP Integration Flow

The following diagram shows how LSP requests (hover, definition, references) flow through the system:

```mermaid
sequenceDiagram
    participant Client as MCP Client
    participant Server as MCP Server
    participant LSPMgr as LSP Manager
    participant LSPSrv as LSP Server (gopls/etc)
    participant FS as File System
    
    Client->>Server: lsp_query(action=hover, file, line, col)
    activate Server
    
    Server->>LSPMgr: GetServer(language)
    activate LSPMgr
    
    alt Server Not Running
        LSPMgr->>LSPSrv: Start Process
        LSPMgr->>LSPSrv: initialize request
        LSPSrv-->>LSPMgr: capabilities
        LSPMgr->>LSPSrv: initialized notification
    end
    
    LSPMgr-->>Server: ManagedServer
    deactivate LSPMgr
    
    Server->>LSPMgr: ensureDocumentOpen(file)
    activate LSPMgr
    
    alt Document Not Open
        LSPMgr->>FS: ReadFile(path)
        FS-->>LSPMgr: content
        LSPMgr->>LSPSrv: textDocument/didOpen
    end
    
    LSPMgr-->>Server: ready
    deactivate LSPMgr
    
    Server->>LSPSrv: textDocument/hover
    activate LSPSrv
    LSPSrv-->>Server: HoverResult
    deactivate LSPSrv
    
    Server-->>Client: Symbol information
    deactivate Server
```

#### Edit Operation Flow

The edit engine uses atomic writes and validation to ensure safe file modifications. An edit writes a temporary file in the target directory and renames it over the target. If the file has several hard links, or the directory does not allow a temporary file, the engine writes the file in place instead. Extended attributes and ACLs can be lost on the atomic path.



```mermaid
sequenceDiagram
    participant Client as MCP Client
    participant Server as MCP Server
    participant Edit as Edit Engine
    participant Parser as Parser Registry
    participant FS as File System
    
    Client->>Server: edit_apply(file, operation, selector, content)
    activate Server
    
    Server->>Edit: Apply(ctx, edit)
    activate Edit
    
    Edit->>Edit: lockFile(path)
    Note over Edit: Per-file mutex prevents<br/>concurrent edits
    
    Edit->>FS: ReadFile(path)
    FS-->>Edit: original content
    
    alt AST-Aware Mode (code files)
        Edit->>Parser: Parse(ctx, path, content)
        activate Parser
        Parser-->>Edit: ParseResult with AST
        deactivate Parser
        
        Edit->>Edit: resolveSelector(selector, tree)
        Note over Edit: Find target node by<br/>kind, name, line, index
        
        Edit->>Edit: applyEdit(operation, node, content)
        Note over Edit: Apply replace/insert/delete<br/>to the selected span
        
        Edit->>Parser: Parse(ctx, path, newContent)
        activate Parser
        Parser-->>Edit: Validate syntax
        deactivate Parser
        
        alt Syntax Error
            Edit-->>Server: ValidationError
            Server-->>Client: Error: invalid syntax
        end
    else Text Mode (non-code files)
        Edit->>Edit: resolveTextSelector(selector)
        Note over Edit: Find by text, pattern,<br/>or line range
        
        Edit->>Edit: applyTextEditOperation
    end
    
    Edit->>Edit: generateDiff(original, new)
    
    Edit->>FS: Stat(path) - get permissions
    Edit->>FS: WriteFile(path, content, perm)
    Note over Edit,FS: Atomic write preserves<br/>original permissions
    
    Edit->>Edit: unlockFile(path)
    
    Edit-->>Server: EditResult{Success, Diff}
    deactivate Edit
    
    Server-->>Client: Success + Diff
    deactivate Server
```

#### Parse and Cache Flow

The parser uses content-based caching for efficient AST reuse:

```mermaid
sequenceDiagram
    participant Client as MCP Client
    participant Server as MCP Server
    participant Parser as Parser Registry
    participant Cache as LRU Cache
    participant TS as Tree-sitter
    
    Client->>Server: file_read(path, include_ast=true)
    activate Server
    
    Server->>Parser: Parse(ctx, path, content)
    activate Parser
    
    Parser->>Parser: contentHash(content)
    Note over Parser: xxHash64 for fast<br/>content fingerprinting
    
    Parser->>Cache: Get(hash)
    activate Cache
    
    alt Cache Hit
        Cache-->>Parser: CachedTree
        Parser->>Parser: cacheHits++
        Note over Parser: ~100x faster than parsing
    else Cache Miss
        Cache-->>Parser: nil
        deactivate Cache
        Parser->>Parser: cacheMisses++
        
        Parser->>Parser: GetParser(language)
        Note over Parser: One parser per language,<br/>reused across requests
        
        Parser->>TS: ParseCtx(ctx, content)
        activate TS
        Note over TS: Tree-sitter parsing<br/>with timeout support
        TS-->>Parser: *sitter.Tree
        deactivate TS
        
        Parser->>Cache: Add(hash, tree)
        activate Cache
        Note over Cache: LRU eviction when<br/>capacity reached (100 entries)
        Cache-->>Parser: stored
        deactivate Cache
    end
    
    Parser->>Parser: extractErrors(tree)
    Parser->>Parser: ExtractSymbols(tree)
    
    Parser-->>Server: ParseResult{Tree, Language, Errors, Symbols}
    deactivate Parser
    
    Server->>Server: generateASTSummary()
    Server-->>Client: File content + Symbol summary
    deactivate Server
```

#### Request Flow Summary

```mermaid
flowchart TB
    subgraph "MCP Protocol Layer"
        A[MCP Client] --> B[MCP Server]
    end
    
    subgraph "Tool Handlers"
        B --> C{Tool Type}
        C -->|Search| D[file_search]
        C -->|Read| E[file_read]
        C -->|Query| F[ast_query]
        C -->|LSP| G[lsp_query<br/>hover, definition, references,<br/>rename, diagnostics]
        C -->|Edit| H[edit_apply]
    end
    
    subgraph "Core Engines"
        D --> I[Search Engine<br/>ripgrep]
        E --> J[Parser Registry]
        F --> J
        F --> K[Query Matcher]
        G --> L[LSP Manager]
        H --> M[Edit Engine]
        M --> J
    end
    
    subgraph "External Systems"
        I --> N[(File System)]
        J --> O[Tree-sitter]
        J --> P[(Parse Cache)]
        L --> Q[gopls<br/>typescript-language-server<br/>pylsp<br/>clangd]
        M --> N
    end
```

## Troubleshooting

### Common Issues

#### "ripgrep not found" Error
The `file_search` tool requires ripgrep (`rg`) to be installed and in your PATH.

**Solution**: Install ripgrep:
```bash
# macOS
brew install ripgrep

# Ubuntu/Debian
sudo apt install ripgrep

# Windows (with Chocolatey)
choco install ripgrep
```

#### LSP Features Not Working
LSP features (`lsp_query`) require language servers to be installed.

**Solution**: Install the appropriate language server:
```bash
# Go
go install golang.org/x/tools/gopls@latest

# TypeScript/JavaScript
npm install -g typescript-language-server typescript

# Python
pip install python-lsp-server

# C/C++
# macOS: brew install llvm
# Ubuntu: sudo apt install clangd
```

#### AST Parsing Fails for Valid Code
If AST parsing fails for code that compiles correctly, it may be a Tree-sitter grammar limitation.

**Solution**:
- Ensure the file has the correct extension for its language
- Check for unusual syntax that may not be supported by the Tree-sitter grammar
- Try using the `file_search` tool instead for text-based operations

#### Edit Operations Fail with "syntax error"
The edit engine rejects an edit that leaves the file with more syntax errors than it had before.

**Solution**:
- Ensure `new_content` is syntactically valid for the target language
- Check that the selector matches the node you mean. If it matches several places, the error lists the lines: set `selector_index` to choose one.

#### Timeout Errors
Long-running operations may timeout.

**Solution**: Configure timeout values via environment variables:
```bash
export MCP_LSP_TIMEOUT="30s"      # LSP operations (default: 10s)
export MCP_SEARCH_TIMEOUT="2m"    # Search operations (default: 30s)
```

#### Permission Denied Errors
The server needs read/write access to workspace files.

**Solution**:
- Ensure the user running the server has appropriate file permissions
- Check that the workspace path is correct and accessible
- On macOS, grant terminal/IDE full disk access if needed

### Debug Logging

Enable debug logging to troubleshoot issues:

```bash
./bin/mcp-filepuff -workspace /path/to/workspace -log-level debug -log-file /tmp/mcp-filepuff.log
```

### Verifying Installation

Print the version of the binary:

```bash
mcp-filepuff -version
```

Then ask your MCP client to list the server's tools. Expect `file_read`, `ast_query` and `edit_apply`, plus `file_search` when ripgrep is installed and `lsp_query` when LSP is enabled.

## Telemetry

On startup mcp-filepuff sends one anonymous adoption ping: project name, version and timestamp. It runs in the background with a 2-second timeout and cannot block startup. It never writes to stdout, so the MCP protocol channel stays clean.

To opt out, set `DO_NOT_TRACK=1`, `OSS_TELEMETRY_DISABLED=1` or `MCP_FILEPUFF_DISABLE_TELEMETRY=1`. See [oss-telemetry](https://github.com/lukaszraczylo/oss-telemetry#disabling-telemetry) for the wire format and source.

## License

MIT License
