package server

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	xxhash "github.com/cespare/xxhash/v2"
	"github.com/lukaszraczylo/mcp-filepuff/internal/config"
	"github.com/lukaszraczylo/mcp-filepuff/internal/cursor"
	"github.com/mark3labs/mcp-go/mcp"
)

// newTestServer creates a minimal server pointing at tmpDir.
func newTestServer(t *testing.T, tmpDir string) *Server {
	t.Helper()
	cfg := &config.Config{
		WorkspaceRoot: tmpDir,
		EnableLSP:     false,
		MaxFileSize:   10 * 1024 * 1024, // 10 MB — required for file reads to succeed
		MaxParseSize:  10 * 1024 * 1024,
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	srv, err := New(cfg, logger)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return srv
}

// callRead calls handleFileRead with the given args map and returns the text content.
func callRead(t *testing.T, srv *Server, args map[string]interface{}) string {
	t.Helper()
	req := mcp.CallToolRequest{}
	req.Params.Arguments = args
	result, err := srv.handleFileRead(context.Background(), req)
	if err != nil {
		t.Fatalf("handleFileRead error: %v", err)
	}
	if result == nil {
		t.Fatal("handleFileRead returned nil")
	}
	if len(result.Content) == 0 {
		t.Fatal("handleFileRead returned empty content")
	}
	tc, ok := result.Content[0].(mcp.TextContent)
	if !ok {
		t.Fatal("handleFileRead did not return TextContent")
	}
	return tc.Text
}

// callReadResult calls handleFileRead and returns the raw CallToolResult (not just text).
func callReadResult(t *testing.T, srv *Server, args map[string]interface{}) *mcp.CallToolResult {
	t.Helper()
	req := mcp.CallToolRequest{}
	req.Params.Arguments = args
	result, err := srv.handleFileRead(context.Background(), req)
	if err != nil {
		t.Fatalf("handleFileRead error: %v", err)
	}
	if result == nil {
		t.Fatal("handleFileRead returned nil")
	}
	return result
}

// newTestServerWithThreshold creates a server with a custom ResourceLinkThresholdBytes.
func newTestServerWithThreshold(t *testing.T, tmpDir string, thresholdBytes int) *Server {
	t.Helper()
	cfg := &config.Config{
		WorkspaceRoot:              tmpDir,
		EnableLSP:                  false,
		MaxFileSize:                10 * 1024 * 1024,
		MaxParseSize:               10 * 1024 * 1024,
		ResourceLinkThresholdBytes: thresholdBytes,
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	srv, err := New(cfg, logger)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return srv
}

// writeFile writes content to a file in tmpDir and returns its absolute path.
func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0600); err != nil {
		t.Fatalf("WriteFile(%s): %v", name, err)
	}
	return p
}

// ---- Feature 1: skeleton mode ----

func TestSkeletonModeGo(t *testing.T) {
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	goSrc := `package main

// Hello says hello
func Hello() {
	println("Hello, World!")
	println("more body")
}

func Add(a, b int) int {
	return a + b
}
`
	f := writeFile(t, tmpDir, "test.go", goSrc)

	out := callRead(t, srv, map[string]interface{}{
		"path": f,
		"mode": "skeleton",
	})

	// Should contain function signatures
	if !strings.Contains(out, "func Hello()") {
		t.Errorf("skeleton output missing Hello signature, got:\n%s", out)
	}
	if !strings.Contains(out, "func Add(") {
		t.Errorf("skeleton output missing Add signature, got:\n%s", out)
	}
	// Should NOT contain body contents
	if strings.Contains(out, `println("more body")`) {
		t.Errorf("skeleton output should not contain body contents, got:\n%s", out)
	}
	// Should contain placeholder
	if !strings.Contains(out, "{ ... }") {
		t.Errorf("skeleton output missing { ... } placeholder, got:\n%s", out)
	}
	// Should contain etag footer
	if !strings.Contains(out, "[etag:") {
		t.Errorf("skeleton output missing etag footer, got:\n%s", out)
	}
}

func TestSkeletonModeFullFlagAlias(t *testing.T) {
	// mode="full" should behave identically to not specifying mode
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	goSrc := "package main\nfunc F() { println(1) }\n"
	f := writeFile(t, tmpDir, "test.go", goSrc)

	outFull := callRead(t, srv, map[string]interface{}{"path": f, "mode": "full"})
	outDefault := callRead(t, srv, map[string]interface{}{"path": f})

	// Both should have same content (etag will be same, line content same)
	if outFull != outDefault {
		t.Errorf("mode=full differs from default\nfull: %q\ndefault: %q", outFull, outDefault)
	}
}

func TestSkeletonModeSymbolsOnlyAlias(t *testing.T) {
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	goSrc := "package main\nfunc F() { println(1) }\n"
	f := writeFile(t, tmpDir, "test.go", goSrc)

	// mode=symbols_only should return symbols summary (needs include_ast implicitly)
	out := callRead(t, srv, map[string]interface{}{
		"path": f,
		"mode": "symbols_only",
	})
	// Should contain etag but NOT the function body
	if !strings.Contains(out, "[etag:") {
		t.Errorf("symbols_only output missing etag, got:\n%s", out)
	}
	if strings.Contains(out, "println") {
		t.Errorf("symbols_only should not contain body, got:\n%s", out)
	}
}

func TestSkeletonModeTypeScript(t *testing.T) {
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	tsSrc := `// a function
function greet(name: string): string {
  return "Hello " + name;
}

class Greeter {
  greet(name: string) {
    return "hi " + name;
  }
}
`
	f := writeFile(t, tmpDir, "test.ts", tsSrc)

	out := callRead(t, srv, map[string]interface{}{"path": f, "mode": "skeleton"})

	if !strings.Contains(out, "function greet") {
		t.Errorf("TS skeleton missing function signature, got:\n%s", out)
	}
	if !strings.Contains(out, "{ ... }") {
		t.Errorf("TS skeleton missing placeholder, got:\n%s", out)
	}
	if strings.Contains(out, `"Hello " + name`) {
		t.Errorf("TS skeleton should not contain body, got:\n%s", out)
	}
}

func TestSkeletonModePython(t *testing.T) {
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	pySrc := `def greet(name):
    print("Hello " + name)
    print("extra line")

class Foo:
    def bar(self):
        return 42
`
	f := writeFile(t, tmpDir, "test.py", pySrc)

	out := callRead(t, srv, map[string]interface{}{"path": f, "mode": "skeleton"})

	if !strings.Contains(out, "def greet") {
		t.Errorf("Python skeleton missing greet signature, got:\n%s", out)
	}
	if strings.Contains(out, "extra line") {
		t.Errorf("Python skeleton should not contain body, got:\n%s", out)
	}
	// Python uses "..." as placeholder
	if !strings.Contains(out, "...") {
		t.Errorf("Python skeleton missing ... placeholder, got:\n%s", out)
	}
}

func TestSkeletonModeRust(t *testing.T) {
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	rsSrc := `fn add(a: i32, b: i32) -> i32 {
    let result = a + b;
    result
}

struct Foo {
    x: i32,
}
`
	f := writeFile(t, tmpDir, "test.rs", rsSrc)

	out := callRead(t, srv, map[string]interface{}{"path": f, "mode": "skeleton"})

	if !strings.Contains(out, "fn add(") {
		t.Errorf("Rust skeleton missing fn signature, got:\n%s", out)
	}
	if !strings.Contains(out, "{ ... }") {
		t.Errorf("Rust skeleton missing placeholder, got:\n%s", out)
	}
	if strings.Contains(out, "let result") {
		t.Errorf("Rust skeleton should not contain body, got:\n%s", out)
	}
}

// ---- Feature 2: strip flag ----

// A misspelled symbol_name should fail with a "did you mean" hint listing the
// closest real symbols, so the model can self-correct.
func TestReadSymbolNotFoundSuggestsNearest(t *testing.T) {
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	goSrc := "package main\n\nfunc Hello() {}\n\nfunc Goodbye() {}\n"
	f := writeFile(t, tmpDir, "main.go", goSrc)

	out := callRead(t, srv, map[string]interface{}{
		"path":        f,
		"symbol_name": "Helo", // typo for Hello
	})

	if !strings.Contains(out, "not found") {
		t.Errorf("expected not-found error, got:\n%s", out)
	}
	if !strings.Contains(out, "did you mean") || !strings.Contains(out, "Hello") {
		t.Errorf("expected suggestion of Hello, got:\n%s", out)
	}
}

func TestStripImportsGo(t *testing.T) {
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	goSrc := `package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Println("hello")
}
`
	f := writeFile(t, tmpDir, "test.go", goSrc)

	out := callRead(t, srv, map[string]interface{}{
		"path":  f,
		"strip": []interface{}{"imports"},
	})

	if strings.Contains(out, `"fmt"`) {
		t.Errorf("strip=imports should remove import block, got:\n%s", out)
	}
	if !strings.Contains(out, "func main") {
		t.Errorf("strip=imports should keep function, got:\n%s", out)
	}
	if !strings.Contains(out, "[stripped: imports]") {
		t.Errorf("strip footer missing, got:\n%s", out)
	}
}

func TestStripLicenseGoBlockComment(t *testing.T) {
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	goSrc := `/* Copyright 2024 Acme Corp. All rights reserved.
   License: MIT
*/
package main

func main() {}
`
	f := writeFile(t, tmpDir, "main.go", goSrc)

	out := callRead(t, srv, map[string]interface{}{
		"path":  f,
		"strip": []interface{}{"license"},
	})

	if strings.Contains(out, "Copyright") {
		t.Errorf("strip=license should remove license comment, got:\n%s", out)
	}
	if !strings.Contains(out, "func main") {
		t.Errorf("strip=license should keep code, got:\n%s", out)
	}
	if !strings.Contains(out, "[stripped: license]") {
		t.Errorf("license strip footer missing, got:\n%s", out)
	}
}

func TestStripBlockCommentsGo(t *testing.T) {
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	goSrc := `package main

/* This is a block comment
   spanning multiple lines */
func main() {
	/* inline block */
	println("hi")
}
`
	f := writeFile(t, tmpDir, "test.go", goSrc)

	out := callRead(t, srv, map[string]interface{}{
		"path":  f,
		"strip": []interface{}{"block_comments"},
	})

	if strings.Contains(out, "This is a block comment") {
		t.Errorf("strip=block_comments should remove block comments, got:\n%s", out)
	}
	if strings.Contains(out, "inline block") {
		t.Errorf("strip=block_comments should remove inline block comment, got:\n%s", out)
	}
	if !strings.Contains(out, "func main") {
		t.Errorf("strip=block_comments should keep code, got:\n%s", out)
	}
	if !strings.Contains(out, "[stripped: block_comments]") {
		t.Errorf("block_comments strip footer missing, got:\n%s", out)
	}
}

func TestStripMultipleFlags(t *testing.T) {
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	goSrc := `/* Copyright 2024. License: MIT */
package main

import "fmt"

func main() {
	fmt.Println("hello")
}
`
	f := writeFile(t, tmpDir, "main.go", goSrc)

	out := callRead(t, srv, map[string]interface{}{
		"path":  f,
		"strip": []interface{}{"license", "imports"},
	})

	if strings.Contains(out, "Copyright") {
		t.Errorf("license not stripped, got:\n%s", out)
	}
	if strings.Contains(out, `"fmt"`) {
		t.Errorf("imports not stripped, got:\n%s", out)
	}
	if !strings.Contains(out, "[stripped:") {
		t.Errorf("strip footer missing, got:\n%s", out)
	}
}

func TestStripNoRemovalProducesNoFooter(t *testing.T) {
	// A file with no imports: strip=imports should not add footer
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	goSrc := "package main\nfunc main() {}\n"
	f := writeFile(t, tmpDir, "test.go", goSrc)

	out := callRead(t, srv, map[string]interface{}{
		"path":  f,
		"strip": []interface{}{"imports"},
	})

	if strings.Contains(out, "[stripped:") {
		t.Errorf("should not have stripped footer when nothing removed, got:\n%s", out)
	}
}

func TestStripImportsPython(t *testing.T) {
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	pySrc := `import os
from sys import argv

def main():
    print(argv[0])
`
	f := writeFile(t, tmpDir, "test.py", pySrc)

	out := callRead(t, srv, map[string]interface{}{
		"path":  f,
		"strip": []interface{}{"imports"},
	})

	if strings.Contains(out, "import os") {
		t.Errorf("Python imports not stripped, got:\n%s", out)
	}
	if strings.Contains(out, "from sys") {
		t.Errorf("Python from-import not stripped, got:\n%s", out)
	}
	if !strings.Contains(out, "def main") {
		t.Errorf("Python function missing after strip, got:\n%s", out)
	}
}

// ---- Feature 3: short etag (8 hex chars) ----

func TestEtagIs8Chars(t *testing.T) {
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	f := writeFile(t, tmpDir, "test.go", "package main\n")

	out := callRead(t, srv, map[string]interface{}{"path": f})

	// Find "[etag: XXXXXXXX]"
	idx := strings.Index(out, "[etag: ")
	if idx < 0 {
		t.Fatalf("no etag in output: %q", out)
	}
	rest := out[idx+7:]
	end := strings.Index(rest, "]")
	if end < 0 {
		t.Fatalf("malformed etag in output: %q", out)
	}
	etagVal := rest[:end]
	if len(etagVal) != 8 {
		t.Errorf("etag should be 8 hex chars, got %d chars: %q", len(etagVal), etagVal)
	}
	// Validate hex
	for _, c := range etagVal {
		isDigit := c >= '0' && c <= '9'
		isHexLower := c >= 'a' && c <= 'f'
		if !isDigit && !isHexLower {
			t.Errorf("etag contains non-hex char %q in %q", c, etagVal)
		}
	}
}

func TestEtagPreviousEtagShortCircuit(t *testing.T) {
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	f := writeFile(t, tmpDir, "test.go", "package main\n")

	// First read: get the etag
	out1 := callRead(t, srv, map[string]interface{}{"path": f})
	idx := strings.Index(out1, "[etag: ")
	etag := out1[idx+7 : idx+7+8]

	// Second read with same etag: should short-circuit
	out2 := callRead(t, srv, map[string]interface{}{
		"path":          f,
		"previous_etag": etag,
	})
	if !strings.Contains(out2, "[unchanged, etag:") {
		t.Errorf("expected [unchanged, etag:] for same etag, got: %q", out2)
	}
}

func TestEtagOldLongEtagStillWorks(t *testing.T) {
	// An old client sending the real 16-char etag must still short-circuit.
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	f := writeFile(t, tmpDir, "test.go", "package main\n")

	fakeOldEtag := fmt.Sprintf("%016x", xxhash.Sum64([]byte("package main\n")))

	out2 := callRead(t, srv, map[string]interface{}{
		"path":          f,
		"previous_etag": fakeOldEtag,
	})
	if !strings.Contains(out2, "[unchanged, etag:") {
		t.Errorf("old 16-char etag should still short-circuit, got: %q", out2)
	}
}

func TestEtagDifferentFileChanges(t *testing.T) {
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	f := writeFile(t, tmpDir, "test.go", "package main\n")

	out1 := callRead(t, srv, map[string]interface{}{"path": f})
	idx := strings.Index(out1, "[etag: ")
	etag1 := out1[idx+7 : idx+7+8]

	// Modify the file
	if err := os.WriteFile(f, []byte("package main\n// changed\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// Read again with old etag: should NOT short-circuit
	out2 := callRead(t, srv, map[string]interface{}{
		"path":          f,
		"previous_etag": etag1,
	})
	if strings.Contains(out2, "[unchanged") {
		t.Errorf("modified file should not return unchanged, got: %q", out2)
	}
}

// ---- Feature 4: compact_line_numbers ----

func TestCompactLineNumbers(t *testing.T) {
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	content := "line one\nline two\nline three\n"
	f := writeFile(t, tmpDir, "test.txt", content)

	out := callRead(t, srv, map[string]interface{}{
		"path":                 f,
		"compact_line_numbers": true,
	})

	// Should have "1│" not "   1│ "
	if !strings.Contains(out, "1│line one") {
		t.Errorf("compact prefix not found, got:\n%s", out)
	}
	// Should NOT have padded format
	if strings.Contains(out, "   1│ line one") {
		t.Errorf("compact should not have padded prefix, got:\n%s", out)
	}
}

func TestCompactLineNumbersDefaultAndOptOut(t *testing.T) {
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	content := "line one\nline two\n"
	f := writeFile(t, tmpDir, "test.txt", content)

	// Default is now the compact prefix (token-saving): "1│line one".
	def := callRead(t, srv, map[string]interface{}{"path": f})
	if !strings.Contains(def, "1│line one") || strings.Contains(def, "   1│ line one") {
		t.Errorf("default should use compact prefix, got:\n%s", def)
	}

	// Explicit opt-out restores the padded alignment.
	padded := callRead(t, srv, map[string]interface{}{"path": f, "compact_line_numbers": false})
	if !strings.Contains(padded, "   1│ line one") {
		t.Errorf("compact_line_numbers=false should restore padded format, got:\n%s", padded)
	}
}

func TestCompactLineNumbersWithInterval(t *testing.T) {
	// compact_line_numbers + line_number_interval should work together
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	var sb strings.Builder
	for i := 1; i <= 10; i++ {
		sb.WriteString("line\n")
	}
	f := writeFile(t, tmpDir, "test.txt", sb.String())

	out := callRead(t, srv, map[string]interface{}{
		"path":                 f,
		"compact_line_numbers": true,
		"line_number_interval": 5,
	})

	// Line 5 should have number prefix
	if !strings.Contains(out, "5│line") {
		t.Errorf("compact+interval: line 5 should have number, got:\n%s", out)
	}
	// Line 1 (first) should have number
	if !strings.Contains(out, "1│line") {
		t.Errorf("compact+interval: line 1 should have number, got:\n%s", out)
	}
	// Line 10 (last) should have number
	if !strings.Contains(out, "10│line") {
		t.Errorf("compact+interval: line 10 should have number, got:\n%s", out)
	}
	// Non-interval line should have bare │ prefix (no number)
	if !strings.Contains(out, "│line") {
		t.Errorf("compact+interval: non-interval lines should have bare │, got:\n%s", out)
	}
}

func TestCompactLineNumbersWithNoLineNumbers(t *testing.T) {
	// compact_line_numbers + no_line_numbers: no_line_numbers wins
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	f := writeFile(t, tmpDir, "test.txt", "line one\n")

	out := callRead(t, srv, map[string]interface{}{
		"path":                 f,
		"compact_line_numbers": true,
		"no_line_numbers":      true,
	})

	// Should have NO prefix at all
	if strings.Contains(out, "│") {
		t.Errorf("no_line_numbers should suppress all prefixes, got:\n%s", out)
	}
}

// ---- Backward compatibility: existing behavior unchanged ----

func TestDefaultBehaviorUnchanged(t *testing.T) {
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	goSrc := `package main

func Hello() {
	println("hello")
}
`
	f := writeFile(t, tmpDir, "test.go", goSrc)

	out := callRead(t, srv, map[string]interface{}{"path": f})

	// All lines present
	if !strings.Contains(out, `println("hello")`) {
		t.Errorf("full mode missing body, got:\n%s", out)
	}
	// Default line numbers use the compact prefix.
	if !strings.Contains(out, "1│package main") {
		t.Errorf("default should have compact line numbers, got:\n%s", out)
	}
	// etag present
	if !strings.Contains(out, "[etag:") {
		t.Errorf("missing etag footer, got:\n%s", out)
	}
}

func TestSymbolsOnlyFlagStillWorks(t *testing.T) {
	// Old symbols_only=true + include_ast=true should still work
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	goSrc := "package main\nfunc Hello() { println(1) }\n"
	f := writeFile(t, tmpDir, "test.go", goSrc)

	out := callRead(t, srv, map[string]interface{}{
		"path":         f,
		"include_ast":  true,
		"symbols_only": true,
	})

	if strings.Contains(out, "println") {
		t.Errorf("symbols_only should suppress body, got:\n%s", out)
	}
	if !strings.Contains(out, "[etag:") {
		t.Errorf("symbols_only missing etag, got:\n%s", out)
	}
}

// ---- Feature: resource_link for big reads ----

func TestResourceLinkThresholdTrip(t *testing.T) {
	// When result bytes > threshold, handleFileRead returns a ResourceLink content block.
	tmpDir := t.TempDir()
	// Low threshold (10 bytes) guarantees even a tiny file trips it.
	srv := newTestServerWithThreshold(t, tmpDir, 10)

	f := writeFile(t, tmpDir, "big.txt", strings.Repeat("x", 200))

	result := callReadResult(t, srv, map[string]interface{}{"path": f})

	if len(result.Content) == 0 {
		t.Fatal("expected content, got none")
	}
	link, ok := result.Content[0].(mcp.ResourceLink)
	if !ok {
		t.Fatalf("expected ResourceLink content, got %T", result.Content[0])
	}
	if !strings.HasPrefix(link.URI, "filepuff://read/") {
		t.Errorf("ResourceLink URI should start with filepuff://read/, got: %q", link.URI)
	}
	if link.Name != f {
		t.Errorf("ResourceLink Name should be file path %q, got %q", f, link.Name)
	}
	if !strings.Contains(link.Description, "etag=") {
		t.Errorf("ResourceLink Description should contain etag=, got %q", link.Description)
	}
	if !strings.Contains(link.Description, "size=") {
		t.Errorf("ResourceLink Description should contain size=, got %q", link.Description)
	}
	if !strings.Contains(link.Description, "lines=") {
		t.Errorf("ResourceLink Description should contain lines=, got %q", link.Description)
	}
}

func TestResourceLinkForceInlineBypass(t *testing.T) {
	// force_inline=true must always return TextContent regardless of threshold.
	tmpDir := t.TempDir()
	srv := newTestServerWithThreshold(t, tmpDir, 1) // threshold = 1 byte, always trips

	f := writeFile(t, tmpDir, "test.txt", "hello world")

	result := callReadResult(t, srv, map[string]interface{}{
		"path":         f,
		"force_inline": true,
	})

	if len(result.Content) == 0 {
		t.Fatal("expected content, got none")
	}
	tc, ok := result.Content[0].(mcp.TextContent)
	if !ok {
		t.Fatalf("force_inline=true should return TextContent, got %T", result.Content[0])
	}
	if !strings.Contains(tc.Text, "hello world") {
		t.Errorf("force_inline result should contain file content, got: %q", tc.Text)
	}
}

func TestResourceLinkMaxInlineBytesOverride(t *testing.T) {
	// max_inline_bytes overrides server threshold per-call.
	tmpDir := t.TempDir()
	// Server threshold = 1 byte (always trips), but max_inline_bytes allows bigger.
	srv := newTestServerWithThreshold(t, tmpDir, 1)

	content := strings.Repeat("a", 50) // 50 bytes
	f := writeFile(t, tmpDir, "test.txt", content)

	// max_inline_bytes=100 > 50 bytes result → should inline
	result := callReadResult(t, srv, map[string]interface{}{
		"path":             f,
		"max_inline_bytes": 100,
	})

	if len(result.Content) == 0 {
		t.Fatal("expected content, got none")
	}
	_, ok := result.Content[0].(mcp.TextContent)
	if !ok {
		t.Fatalf("max_inline_bytes=100 with 50-byte file should return TextContent, got %T", result.Content[0])
	}
}

func TestResourceLinkStaleEtagRejection(t *testing.T) {
	// handleReadResource should reject fetch when file has changed since link was issued.
	tmpDir := t.TempDir()
	srv := newTestServerWithThreshold(t, tmpDir, 1) // always trips

	f := writeFile(t, tmpDir, "stale.txt", "original content")

	// Get a ResourceLink — captures etag of "original content"
	result := callReadResult(t, srv, map[string]interface{}{"path": f})
	link, ok := result.Content[0].(mcp.ResourceLink)
	if !ok {
		t.Fatalf("expected ResourceLink, got %T", result.Content[0])
	}
	// URI contains ?etag=<hash-of-original>
	if !strings.Contains(link.URI, "?etag=") {
		t.Fatalf("expected etag in URI, got %q", link.URI)
	}

	// Overwrite the file with new content.
	if err := os.WriteFile(f, []byte("modified content — different"), 0600); err != nil {
		t.Fatal(err)
	}

	// Fetch the resource using the stale URI — should error.
	req := mcp.ReadResourceRequest{}
	req.Params.URI = link.URI
	_, err := srv.handleReadResource(context.Background(), req)
	if err == nil {
		t.Fatal("expected error for stale etag, got nil")
	}
	if !strings.Contains(err.Error(), "file changed") {
		t.Errorf("error should mention 'file changed', got: %v", err)
	}
}

func TestResourceLinkBelowThresholdInlines(t *testing.T) {
	// When result is small (below threshold), always inline regardless of threshold setting.
	tmpDir := t.TempDir()
	// Large threshold — small file should be inlined.
	srv := newTestServerWithThreshold(t, tmpDir, 64*1024)

	f := writeFile(t, tmpDir, "small.txt", "tiny")

	result := callReadResult(t, srv, map[string]interface{}{"path": f})

	if len(result.Content) == 0 {
		t.Fatal("expected content, got none")
	}
	_, ok := result.Content[0].(mcp.TextContent)
	if !ok {
		t.Fatalf("small file should return TextContent, got %T", result.Content[0])
	}
}

func TestResourceLinkThresholdZeroDisabled(t *testing.T) {
	// threshold=0 disables the feature entirely — always inline.
	tmpDir := t.TempDir()
	srv := newTestServerWithThreshold(t, tmpDir, 0)

	f := writeFile(t, tmpDir, "test.txt", strings.Repeat("z", 10000))

	result := callReadResult(t, srv, map[string]interface{}{"path": f})

	if len(result.Content) == 0 {
		t.Fatal("expected content")
	}
	_, ok := result.Content[0].(mcp.TextContent)
	if !ok {
		t.Fatalf("threshold=0 should always inline, got %T", result.Content[0])
	}
}

func TestHandleReadResource_ValidFetch(t *testing.T) {
	// handleReadResource fetches file content when etag matches.
	tmpDir := t.TempDir()
	srv := newTestServerWithThreshold(t, tmpDir, 1)

	f := writeFile(t, tmpDir, "fetch.txt", "fetch me please")

	// Trigger a ResourceLink to get a valid URI with correct etag.
	toolResult := callReadResult(t, srv, map[string]interface{}{"path": f})
	link, ok := toolResult.Content[0].(mcp.ResourceLink)
	if !ok {
		t.Fatalf("expected ResourceLink, got %T", toolResult.Content[0])
	}

	req := mcp.ReadResourceRequest{}
	req.Params.URI = link.URI
	contents, err := srv.handleReadResource(context.Background(), req)
	if err != nil {
		t.Fatalf("handleReadResource error: %v", err)
	}
	if len(contents) == 0 {
		t.Fatal("expected resource contents, got none")
	}
	tc, ok := contents[0].(mcp.TextResourceContents)
	if !ok {
		t.Fatalf("expected TextResourceContents, got %T", contents[0])
	}
	if !strings.Contains(tc.Text, "fetch me please") {
		t.Errorf("resource contents should include file content, got: %q", tc.Text)
	}
}

func TestResourceLinkMIMEType(t *testing.T) {
	// Verify MIME types for common extensions.
	tmpDir := t.TempDir()
	srv := newTestServerWithThreshold(t, tmpDir, 1)

	cases := []struct {
		name     string
		content  string
		wantMIME string
	}{
		{"test.go", "package main\n", "text/x-go"},
		{"test.py", "# py\n", "text/x-python"},
		{"test.ts", "// ts\n", "text/typescript"},
		{"test.json", "{}\n", "application/json"},
		{"test.md", "# hi\n", "text/markdown"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := writeFile(t, tmpDir, c.name, c.content)
			result := callReadResult(t, srv, map[string]interface{}{"path": f})
			link, ok := result.Content[0].(mcp.ResourceLink)
			if !ok {
				t.Fatalf("expected ResourceLink for %s, got %T", c.name, result.Content[0])
			}
			if link.MIMEType != c.wantMIME {
				t.Errorf("%s: MIMEType = %q, want %q", c.name, link.MIMEType, c.wantMIME)
			}
		})
	}
}

// readErr calls file_read and returns the error text, failing if the call succeeds.
func readErr(t *testing.T, srv *Server, args map[string]interface{}) string {
	t.Helper()
	res := callReadResult(t, srv, args)
	if !res.IsError {
		t.Fatalf("expected error result, got %v", res.Content)
	}
	return res.Content[0].(mcp.TextContent).Text
}

func TestReadLineRangeValidation(t *testing.T) {
	srv := newTestServer(t, t.TempDir())
	f := writeFile(t, srv.cfg.WorkspaceRoot, "r.txt", "a\nb\nc\n")
	tests := []struct {
		name string
		args map[string]interface{}
		want string
	}{
		{"line_end zero", map[string]interface{}{"line_end": 0}, "line_end must be >= 1"},
		{"line_end negative", map[string]interface{}{"line_end": -3}, "line_end must be >= 1"},
		{"line_start negative", map[string]interface{}{"line_start": -1}, "line_start must be >= 1"},
		{"beyond eof", map[string]interface{}{"line_start": 10}, "3 lines"},
		{"start after end", map[string]interface{}{"line_start": 3, "line_end": 2}, "after line_end"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.args["path"] = f
			if got := readErr(t, srv, tt.args); !strings.Contains(got, tt.want) {
				t.Errorf("error %q should contain %q", got, tt.want)
			}
		})
	}
}

func TestReadNoPhantomLineAndEmptyFile(t *testing.T) {
	srv := newTestServer(t, t.TempDir())
	root := srv.cfg.WorkspaceRoot
	out := callRead(t, srv, map[string]interface{}{"path": writeFile(t, root, "a.txt", "a\nb\n")})
	if strings.Contains(out, "3│") {
		t.Errorf("phantom third line: %q", out)
	}
	empty := callRead(t, srv, map[string]interface{}{"path": writeFile(t, root, "e.txt", "")})
	if strings.Contains(empty, "│") {
		t.Errorf("empty file shows a numbered line: %q", empty)
	}
}

func TestReadCRLFConsistentAcrossSizes(t *testing.T) {
	srv := newTestServer(t, t.TempDir())
	root := srv.cfg.WorkspaceRoot
	small := callRead(t, srv, map[string]interface{}{"path": writeFile(t, root, "s.txt", "a\r\nb\r\n")})
	big := callRead(t, srv, map[string]interface{}{"path": writeFile(t, root, "b.txt", strings.Repeat("x", 1<<20)+"\r\nb\r\n"), "line_start": 2})
	for name, out := range map[string]string{"small": small, "big": big} {
		if strings.Contains(out, "\r") {
			t.Errorf("%s output keeps CR: %q", name, out)
		}
	}
}

func TestReadPreviousEtagMinLength(t *testing.T) {
	srv := newTestServer(t, t.TempDir())
	f := writeFile(t, srv.cfg.WorkspaceRoot, "p.txt", "hello\n")
	full := fmt.Sprintf("%016x", xxhash.Sum64([]byte("hello\n")))
	tests := []struct {
		name string
		prev string
		same bool
	}{
		{"8 char", full[:8], true},
		{"16 char", full, true},
		{"short prefix", full[:3], false},
		{"longer garbage with etag prefix", full[:8] + "zzzzzzzzzzzz", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := callRead(t, srv, map[string]interface{}{"path": f, "previous_etag": tt.prev})
			if got := strings.Contains(out, "[unchanged"); got != tt.same {
				t.Errorf("unchanged=%v want %v: %q", got, tt.same, out)
			}
		})
	}
}

func TestReadRejectsNonRegularAndBinary(t *testing.T) {
	srv := newTestServer(t, t.TempDir())
	root := srv.cfg.WorkspaceRoot
	if got := readErr(t, srv, map[string]interface{}{"path": root}); !strings.Contains(got, "directory") {
		t.Errorf("directory error = %q", got)
	}
	fifo := filepath.Join(root, "pipe")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	if got := readErr(t, srv, map[string]interface{}{"path": fifo}); !strings.Contains(got, "not a regular file") {
		t.Errorf("fifo error = %q", got)
	}
	bin := writeFile(t, root, "x.bin", "ab\x00cd")
	if got := readErr(t, srv, map[string]interface{}{"path": bin}); !strings.Contains(got, "binary file") {
		t.Errorf("binary error = %q", got)
	}
	if out := callRead(t, srv, map[string]interface{}{"path": bin, "force_inline": true}); !strings.Contains(out, "ab") {
		t.Errorf("force_inline read failed: %q", out)
	}
}

func TestReadBatchLimitsAndDedup(t *testing.T) {
	srv := newTestServer(t, t.TempDir())
	root := srv.cfg.WorkspaceRoot
	a := writeFile(t, root, "a.txt", "same\n")
	b := writeFile(t, root, "b.txt", "same\n")
	out := callRead(t, srv, map[string]interface{}{"paths": []interface{}{a, b}})
	if !strings.Contains(out, "duplicate of "+a) {
		t.Errorf("expected dedup, got %q", out)
	}
	many := make([]interface{}, maxBatchPaths+1)
	for i := range many {
		many[i] = a
	}
	if got := readErr(t, srv, map[string]interface{}{"paths": many}); !strings.Contains(got, "too many paths") {
		t.Errorf("path cap error = %q", got)
	}
}

func TestReadStripKeepsOriginalLineNumbersAndRejectsUnknownFlag(t *testing.T) {
	srv := newTestServer(t, t.TempDir())
	f := writeFile(t, srv.cfg.WorkspaceRoot, "m.go", "package m\n\nimport \"fmt\"\n\nvar X = fmt.Sprint(1)\n")
	out := callRead(t, srv, map[string]interface{}{"path": f, "strip": []interface{}{"imports"}})
	if !strings.Contains(out, "5│var X") {
		t.Errorf("original line number lost: %q", out)
	}
	got := readErr(t, srv, map[string]interface{}{"path": f, "strip": []interface{}{"bogus"}})
	if !strings.Contains(got, "valid: imports, license, block_comments") {
		t.Errorf("unknown flag error = %q", got)
	}
}

func TestSkeletonFallbackNotice(t *testing.T) {
	srv := newTestServer(t, t.TempDir())
	f := writeFile(t, srv.cfg.WorkspaceRoot, "plain.zzz", "text\n")
	out := callRead(t, srv, map[string]interface{}{"path": f, "mode": "skeleton"})
	if !strings.Contains(out, "1│text") {
		t.Errorf("fallback should show full content: %q", out)
	}
}

func TestSearchCursorHashAndPastEnd(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("rg not installed")
	}
	root := t.TempDir()
	cfg := &config.Config{
		WorkspaceRoot: root,
		MaxFileSize:   config.DefaultMaxFileSize,
		MaxParseSize:  config.DefaultMaxParseSize,
		SearchTimeout: 30 * time.Second,
	}
	srv, err := New(cfg, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "s.txt", "needle one\nneedle two\nneedle three\n")
	search := func(args map[string]interface{}) string {
		args["pattern"] = "needle"
		args["paths"] = []interface{}{root}
		req := mcp.CallToolRequest{}
		req.Params.Arguments = args
		res, err := srv.handleFileSearch(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		return res.Content[0].(mcp.TextContent).Text
	}
	first := search(map[string]interface{}{"max_results": 1})
	i := strings.Index(first, "[cursor: ")
	if i < 0 {
		t.Fatalf("no cursor in %q", first)
	}
	cur := first[i+len("[cursor: "):]
	cur = cur[:strings.IndexAny(cur, ",]")]
	if got := search(map[string]interface{}{"max_results": 1, "include_hidden": true, "cursor": cur}); !strings.Contains(got, "different query") {
		t.Errorf("include_hidden change should invalidate cursor: %q", got)
	}
	if got := search(map[string]interface{}{"max_results": 2, "cursor": cur}); !strings.Contains(got, "different query") {
		t.Errorf("max_results change should invalidate cursor: %q", got)
	}
	_, hash, err := cursor.Decode(cur)
	if err != nil {
		t.Fatal(err)
	}
	past := cursor.Encode(99, hash)
	if got := search(map[string]interface{}{"max_results": 1, "cursor": past}); !strings.Contains(got, "cursor past end (3 results)") {
		t.Errorf("past-end message = %q", got)
	}
}

func TestReadResourceURIRoundTrip(t *testing.T) {
	srv := newTestServer(t, t.TempDir())
	root := srv.cfg.WorkspaceRoot
	for _, name := range []string{"sp ace.txt", "q?x.txt", "h#sh.txt", "pct%41.txt"} {
		t.Run(name, func(t *testing.T) {
			f := writeFile(t, root, name, "body "+name)
			uri := buildReadResourceURI(f, "deadbeef")
			if strings.ContainsAny(strings.SplitN(uri, "?", 2)[0], " #") || strings.Count(uri, "?") != 1 {
				t.Fatalf("URI not escaped: %q", uri)
			}
			req := mcp.ReadResourceRequest{}
			req.Params.URI = buildReadResourceURI(f, "")
			got, err := srv.handleReadResource(context.Background(), req)
			if err != nil {
				t.Fatalf("read %q: %v", req.Params.URI, err)
			}
			if tc := got[0].(mcp.TextResourceContents); tc.Text != "body "+name {
				t.Errorf("text = %q", tc.Text)
			}
		})
	}
}

func TestReadResourceBinaryTooLargeAndCancelled(t *testing.T) {
	srv := newTestServer(t, t.TempDir())
	root := srv.cfg.WorkspaceRoot
	req := mcp.ReadResourceRequest{}

	req.Params.URI = buildReadResourceURI(writeFile(t, root, "b.bin", "a\x00b"), "")
	got, err := srv.handleReadResource(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got[0].(mcp.BlobResourceContents); !ok {
		t.Errorf("binary should be a blob, got %T", got[0])
	}

	srv.cfg.MaxFileSize = 4
	req.Params.URI = buildReadResourceURI(writeFile(t, root, "big.txt", "123456789"), "")
	if _, err := srv.handleReadResource(context.Background(), req); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("size cap error = %v", err)
	}
	srv.cfg.MaxFileSize = 1 << 20

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := srv.handleReadResource(ctx, req); err == nil {
		t.Error("cancelled ctx should error")
	}
}

func TestFileSearchGlobs(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{"a.go": "needle\n", "a_test.go": "needle\n", "b.txt": "needle\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	srv := newTestServer(t, dir)
	if srv.searcher == nil {
		t.Skip("ripgrep not installed")
	}
	srv.cfg.SearchTimeout = 10 * time.Second
	tests := []struct {
		name    string
		globs   []interface{}
		want    []string
		notWant []string
		isErr   bool
	}{
		{"include", []interface{}{"*.go"}, []string{"a.go", "a_test.go"}, []string{"b.txt"}, false},
		{"exclude", []interface{}{"*.go", "!*_test.go"}, []string{"a.go"}, []string{"a_test.go", "b.txt"}, false},
		{"warning shown", nil, []string{"[warning: ignored paths outside the workspace root"}, nil, false},
		{"dotdot rejected", []interface{}{"../*.go"}, []string{".."}, nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := mcp.CallToolRequest{}
			args := map[string]interface{}{"pattern": "needle", "globs": tt.globs}
			if tt.name == "warning shown" {
				args["paths"] = []interface{}{dir, "/etc"}
			}
			req.Params.Arguments = args
			res, err := srv.handleFileSearch(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			text := res.Content[0].(mcp.TextContent).Text
			if res.IsError != tt.isErr {
				t.Fatalf("isErr=%v want %v: %q", res.IsError, tt.isErr, text)
			}
			for _, w := range tt.want {
				if !strings.Contains(text, w) {
					t.Errorf("missing %q in %q", w, text)
				}
			}
			for _, w := range tt.notWant {
				if strings.Contains(text, w) {
					t.Errorf("unexpected %q in %q", w, text)
				}
			}
		})
	}
}

func TestFileReadMissingFileCode(t *testing.T) {
	tmp := t.TempDir()
	srv := newTestServer(t, tmp)
	text := callRead(t, srv, map[string]interface{}{"path": filepath.Join(tmp, "nope.go")})
	if !strings.HasPrefix(text, "[1303]") {
		t.Errorf("text = %q, want prefix [1303]", text)
	}
}
