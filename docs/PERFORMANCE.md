# MCP Filepuff Performance Tuning Guide

This guide provides detailed information on optimizing mcp-filepuff performance, understanding resource usage, and configuring the server for your workload.

## Table of Contents

- [Parser Cache Configuration](#parser-cache-configuration)
- [File Size Limits](#file-size-limits)
- [LSP Configuration](#lsp-configuration)
- [Memory Usage Patterns](#memory-usage-patterns)
- [Benchmarking](#benchmarking)
- [Production Recommendations](#production-recommendations)

---

## Parser Cache Configuration

The parser cache is critical for performance as it avoids re-parsing files that haven't changed.

### How the Cache Works

```
┌─────────────────────────────────────────────────────────────┐
│                      Parse Request                          │
│                    (file, content)                          │
└─────────────────────────┬───────────────────────────────────┘
                          │
                          ▼
               ┌──────────────────────┐
               │  Content Hash Check  │
               │    (xxHash64)        │
               └──────────┬───────────┘
                          │
              ┌───────────┴───────────┐
              │                       │
              ▼                       ▼
        Cache Hit               Cache Miss
              │                       │
              ▼                       ▼
     Return cached tree      Parse with Tree-sitter
              │                       │
              │                       ▼
              │                 Store in LRU cache
              │                       │
              └───────────┬───────────┘
                          │
                          ▼
                   Return ParseResult
```

### Cache Configuration

The LRU cache holds up to **100 parsed AST trees** by default. This is sufficient for most development workflows where you interact with a subset of files.

**Cache Key**: grammar, content length and xxHash64 of the file content. A hit also re-checks the length.

**Eviction Policy**: Least Recently Used (LRU) - when the cache is full, the least recently accessed entry is evicted.

### Optimizing Cache Performance

1. **Batch Related Operations**: When working on related files, perform all operations on one file before moving to the next. This maximizes cache hits.

2. **Monitor Hit Rate**: A healthy cache has >80% hit rate. Lower rates suggest:
   - Working with too many files simultaneously
   - Files changing frequently between operations

3. **Cache Invalidation**: The cache is content-based (hash), so modified files automatically get re-parsed.

---

## File Size Limits

### Default Limits

| Limit | Default Value | Environment Variable |
|-------|---------------|---------------------|
| Max File Size | 10 MB | - |
| Max Parse Size | 10 MB | - |
| Max Edit Size | 100 KB | - |
| Max Search Results | 50 | - |
| Resource link threshold | 64 KiB | - |

These limits have no environment variable. Set them in the config file. The config file caps each size at 100 MB and `max_search_results` at 100000.

### Configuration

Configure via `.mcp-filepuff.json` in workspace root:

```json
{
  "max_file_size": 10485760,
  "max_parse_size": 10485760,
  "max_search_results": 50,
  "max_edit_size": 102400,
  "resource_link_threshold_bytes": 65536
}
```

### Understanding Limits

**Max File Size (10 MB)**
- Maximum size of a file read by `file_read` or edited by `edit_apply`
- Prevents memory exhaustion with large files
- Increase for codebases with large generated files

**Max Search Results (50)**
- Default page size of `file_search`. Pass `max_results` and `cursor` to page through more.

**Resource link threshold (64 KiB)**
- `file_read` output above this size is returned as a `filepuff://read` resource link instead of inline text. Override per call with `max_inline_bytes` or `force_inline`.

**Max Parse Size (10 MB)**
- Maximum file size for AST parsing

**Max Edit Size (100 KB)**
- Maximum size of the `new_content` of one `edit_apply` call
- A larger `new_content` is rejected

### Token-Efficient Reading

For large files, use token-efficient options:

```json
// Get only symbol summary
{"path": "large_file.go", "include_ast": true, "symbols_only": true}

// Signatures only, bodies elided
{"path": "large_file.go", "mode": "skeleton"}

// Limit output lines
{"path": "large_file.go", "max_lines": 50}

// Read specific line range
{"path": "large_file.go", "line_start": 100, "line_end": 150}
```

---

## LSP Configuration

### Timeout Configuration

```bash
# LSP request timeout (default: 10 seconds)
export MCP_LSP_TIMEOUT="30s"

# Search timeout (default: 30 seconds)
export MCP_SEARCH_TIMEOUT="30s"
```

### LSP Server Lifecycle

```
┌─────────────────────────────────────────────────────────────┐
│                     LSP Request                             │
│              (hover, definition, references, rename, diagnostics)                │
└─────────────────────────┬───────────────────────────────────┘
                          │
                          ▼
               ┌──────────────────────┐
               │  Check Server Pool   │
               │   (by language)      │
               └──────────┬───────────┘
                          │
              ┌───────────┴───────────┐
              │                       │
              ▼                       ▼
       Server Exists           No Server
              │                       │
              ▼                       ▼
       Update lastUsed         Start New Server
              │                       │
              │                       ▼
              │              Initialize (handshake)
              │                       │
              └───────────┬───────────┘
                          │
                          ▼
                 ┌─────────────────┐
                 │ Open Document   │
                 │ (if not open)   │
                 └────────┬────────┘
                          │
                          ▼
                 ┌─────────────────┐
                 │  Execute LSP    │
                 │    Request      │
                 └────────┬────────┘
                          │
                          ▼
                   Return Result
```

### Server Pool Management

- **Idle Timeout**: 5 minutes (servers closed after inactivity)
- **Pool Reaper**: Checks every 60 seconds for idle servers
- **One Server Per Language**: Efficient resource usage

### Optimizing LSP Performance

1. **First Request Latency**: Initial LSP requests are slow due to server startup and project indexing. Subsequent requests are fast.

2. **gopls Optimization**: For Go projects, gopls performance depends on module cache:
   ```bash
   # Pre-populate module cache
   go mod download
   ```

3. **typescript-language-server**: Ensure `node_modules` is populated:
   ```bash
   npm install
   ```

4. **clangd**: Requires `compile_commands.json` for best results:
   ```bash
   # Generate with CMake
   cmake -DCMAKE_EXPORT_COMPILE_COMMANDS=ON .
   ```

---

## Memory Usage Patterns

### Component Memory Usage

| Component | Memory Pattern | Notes |
|-----------|---------------|-------|
| Parser Registry | Per-language parsers | Created on first use of a language |
| AST Cache | LRU, 100 entries max | Holds one parse tree per distinct file content |
| LSP Servers | External processes | One per language, memory depends on the server and project |
| Search (ripgrep) | Streaming | Output is capped by `max_search_results` |
| Edit Engine | Per-operation | Proportional to file size |

### Reducing Memory Usage

1. **Disable LSP**: If you don't need go-to-definition/references:
   ```bash
   export MCP_ENABLE_LSP="false"
   ```
   This avoids starting any language server process.

2. **Reduce Cache Size**: For memory-constrained environments, you can recompile with a smaller cache size (requires code change).

3. **Close Idle Servers**: LSP servers are automatically closed after 5 minutes of inactivity.

---

## Benchmarking

### Running Benchmarks

The project includes comprehensive benchmarks:

```bash
# Run all benchmarks
go test -bench=. ./...

# Run parser benchmarks with memory stats
go test -bench=. -benchmem ./internal/parser/...

# Run with specific count for stability
go test -bench=. -count=5 ./internal/parser/...
```

### Available Benchmarks

**Parser Benchmarks** (`internal/parser/parser_bench_test.go`):
- `BenchmarkParse` - parsing at 100, 1000, 5000 and 10000 lines
- `BenchmarkParseCacheHit` - cache hit
- `BenchmarkParseCacheMiss` - cache miss
- `BenchmarkParseLanguages` - Go, TypeScript, Python and JavaScript
- `BenchmarkParseComplexity` - simple functions, nested structures, complex types
- `BenchmarkContentHash` - xxHash64 at several input sizes
- `BenchmarkIsBinary` - binary detection
- `BenchmarkParseWithMaxSize` - parse size limit
- `BenchmarkConcurrentParse` - parallel parsing

**Other benchmarks**:
- `internal/parser/cache_test.go`: `BenchmarkContentHash_xxHash`, `BenchmarkCacheHitRate`
- `internal/query/regex_cache_test.go` and `internal/util/regex_cache_test.go`: regex compile cache
- `pkg/fuzzy/fuzzy_test.go`: string distance and matcher benchmarks

Results depend on the machine. Run the benchmarks on your own hardware and compare runs of the same build.

### Profiling

```bash
# CPU profiling
go test -bench=BenchmarkParseLanguages -cpuprofile=cpu.prof ./internal/parser/...
go tool pprof cpu.prof

# Memory profiling
go test -bench=BenchmarkParseLanguages -memprofile=mem.prof ./internal/parser/...
go tool pprof mem.prof

# Generate flame graph (requires pprof)
go tool pprof -http=:8080 cpu.prof
```

---

## Production Recommendations

### Environment Variables

```bash
# Essential configuration
export MCP_WORKSPACE_ROOT="/path/to/workspace"
export MCP_LSP_TIMEOUT="10s"
export MCP_SEARCH_TIMEOUT="30s"
export MCP_ENABLE_LSP="true"

# Optional optimizations
export MCP_FOLLOW_SYMLINKS="true"
export MCP_RESPECT_GITIGNORE="true"
```

### Logging Configuration

```bash
# Development
./mcp-filepuff -log-level debug -log-file /tmp/mcp-filepuff.log

# Production (minimal logging)
./mcp-filepuff -log-level warn
```

### Health Monitoring

Run `mcp-filepuff -version` to check the binary. Start the server with `-log-level info` and read its log output for startup errors.

### Performance Checklist

- [ ] Language servers installed and in PATH
- [ ] Project initialized (go.mod, package.json, etc.)
- [ ] Reasonable file size limits for your codebase
- [ ] LSP timeout appropriate for project size
- [ ] Adequate system memory (recommend 2+ GB free)

### Troubleshooting Slow Performance

1. **Slow Initial Operations**
   - LSP servers need to index project
   - Wait for initial indexing to complete
   - Check LSP server logs for progress

2. **Slow Search**
   - Check for overly broad patterns
   - Exclude large directories (node_modules, vendor)
   - Verify .gitignore is respected

3. **High Memory Usage**
   - Disable unused LSP servers
   - Check for memory leaks in language servers
   - Monitor cache size

4. **Timeouts**
   - Increase timeout values
   - Check for I/O bottlenecks
   - Verify network filesystems are responsive

---

## See Also

- [API.md](API.md) - Complete API reference
- [ERROR_CODES.md](ERROR_CODES.md) - Error code reference
- [README.md](../README.md) - Getting started
