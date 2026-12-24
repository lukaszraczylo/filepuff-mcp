package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/lukaszraczylo/mcp-filepuff/internal/lsp"
	"github.com/mark3labs/mcp-go/mcp"
)

// errorText extracts the text payload from an error CallToolResult.
func errorText(res *mcp.CallToolResult) string {
	if res == nil || len(res.Content) == 0 {
		return ""
	}
	if tc, ok := res.Content[0].(mcp.TextContent); ok {
		return tc.Text
	}
	return ""
}

// makeLocation builds an lsp.Location with a file:// URI.
func makeLocation(file string, line, col int) lsp.Location {
	return lsp.Location{
		URI: "file://" + file,
		Range: lsp.Range{
			Start: lsp.Position{Line: line - 1, Character: col - 1},
			End:   lsp.Position{Line: line - 1, Character: col - 1},
		},
	}
}

// groupLocations is a helper that mirrors the grouping logic in lspReferences.
func groupLocations(locations []lsp.Location) (map[string][]lsp.Location, []string) {
	fileGroups := make(map[string][]lsp.Location)
	fileOrder := make([]string, 0)
	for _, loc := range locations {
		filePath := lsp.URIToFile(loc.URI)
		if _, seen := fileGroups[filePath]; !seen {
			fileOrder = append(fileOrder, filePath)
		}
		fileGroups[filePath] = append(fileGroups[filePath], loc)
	}
	return fileGroups, fileOrder
}

// TestFormatReferencesVerbose verifies the default (non-compact) format is unchanged.
func TestFormatReferencesVerbose(t *testing.T) {
	locs := []lsp.Location{
		makeLocation("/a/foo.go", 12, 5),
		makeLocation("/a/foo.go", 13, 8),
		makeLocation("/a/bar.go", 15, 1),
	}
	groups, order := groupLocations(locs)
	out := formatReferences(groups, order, len(locs), false, true)

	if !strings.Contains(out, "Found 3 reference(s):") {
		t.Errorf("missing header, got:\n%s", out)
	}
	if !strings.Contains(out, "**") {
		t.Errorf("verbose format should use **file** markers, got:\n%s", out)
	}
	if !strings.Contains(out, "L12:5") {
		t.Errorf("missing L12:5 in verbose output, got:\n%s", out)
	}
	if !strings.Contains(out, "L13:8") {
		t.Errorf("missing L13:8 in verbose output, got:\n%s", out)
	}
	if !strings.Contains(out, "L15:1") {
		t.Errorf("missing L15:1 in verbose output, got:\n%s", out)
	}
}

// TestFormatReferencesCompactBasic verifies compact output for distinct lines.
func TestFormatReferencesCompactBasic(t *testing.T) {
	locs := []lsp.Location{
		makeLocation("/a/foo.go", 12, 5),
		makeLocation("/a/foo.go", 13, 8),
		makeLocation("/a/foo.go", 15, 12),
	}
	groups, order := groupLocations(locs)
	out := formatReferences(groups, order, len(locs), true, true)

	if !strings.Contains(out, "Found 3 reference(s):") {
		t.Errorf("missing header, got:\n%s", out)
	}
	// Should contain "foo.go:[12:5, 13:8, 15:12]  (3)"
	if !strings.Contains(out, "12:5") {
		t.Errorf("missing 12:5 in compact output, got:\n%s", out)
	}
	if !strings.Contains(out, "13:8") {
		t.Errorf("missing 13:8 in compact output, got:\n%s", out)
	}
	if !strings.Contains(out, "15:12") {
		t.Errorf("missing 15:12 in compact output, got:\n%s", out)
	}
	if !strings.Contains(out, "(3)") {
		t.Errorf("missing (3) count, got:\n%s", out)
	}
	// Compact format must NOT use ** markers
	if strings.Contains(out, "**") {
		t.Errorf("compact format must not use ** markers, got:\n%s", out)
	}
	// Must not have L prefix
	if strings.Contains(out, "L12") {
		t.Errorf("compact format must not have L prefix, got:\n%s", out)
	}
}

// TestFormatReferencesCompactSameLineCollapse verifies same-line columns collapse.
func TestFormatReferencesCompactSameLineCollapse(t *testing.T) {
	locs := []lsp.Location{
		makeLocation("/a/foo.go", 12, 5),
		makeLocation("/a/foo.go", 12, 8),
		makeLocation("/a/foo.go", 15, 3),
	}
	groups, order := groupLocations(locs)
	out := formatReferences(groups, order, len(locs), true, false)

	// Line 12 has two refs → should be collapsed: 12:{5,8}
	if !strings.Contains(out, "12:{5,8}") {
		t.Errorf("same-line refs should collapse to 12:{5,8}, got:\n%s", out)
	}
	// Line 15 is single → 15:3
	if !strings.Contains(out, "15:3") {
		t.Errorf("single ref on line 15 should be 15:3, got:\n%s", out)
	}
}

// TestFormatReferencesCompactMultiFile verifies compact output across multiple files.
func TestFormatReferencesCompactMultiFile(t *testing.T) {
	locs := []lsp.Location{
		makeLocation("/a/foo.go", 5, 1),
		makeLocation("/b/bar.go", 10, 3),
		makeLocation("/b/bar.go", 10, 7),
	}
	groups, order := groupLocations(locs)
	out := formatReferences(groups, order, len(locs), true, true)

	if !strings.Contains(out, "Found 3 reference(s):") {
		t.Errorf("missing header, got:\n%s", out)
	}
	// foo.go: one ref
	if !strings.Contains(out, "5:1") {
		t.Errorf("missing 5:1 for foo.go, got:\n%s", out)
	}
	// bar.go: two refs on same line → collapsed
	if !strings.Contains(out, "10:{3,7}") {
		t.Errorf("missing 10:{3,7} collapse for bar.go, got:\n%s", out)
	}
}

// TestFormatReferencesCompactSingleRef verifies single-reference compact output.
func TestFormatReferencesCompactSingleRef(t *testing.T) {
	locs := []lsp.Location{
		makeLocation("/a/only.go", 7, 2),
	}
	groups, order := groupLocations(locs)
	out := formatReferences(groups, order, len(locs), true, false)

	if !strings.Contains(out, "7:2") {
		t.Errorf("missing 7:2, got:\n%s", out)
	}
	if !strings.Contains(out, "(1)") {
		t.Errorf("missing (1), got:\n%s", out)
	}
}

// TestFormatReferencesCompactNoLPrefix verifies the L prefix is absent in compact mode.
func TestFormatReferencesCompactNoLPrefix(t *testing.T) {
	locs := []lsp.Location{
		makeLocation("/a/x.go", 3, 4),
	}
	groups, order := groupLocations(locs)
	out := formatReferences(groups, order, len(locs), true, false)

	if strings.Contains(out, "L3") {
		t.Errorf("compact output must not contain L prefix, got:\n%s", out)
	}
}

// TestFormatReferencesVerboseNoChange verifies compact=false preserves old L-prefix format.
func TestFormatReferencesVerbosePreservesLPrefix(t *testing.T) {
	locs := []lsp.Location{
		makeLocation("/a/x.go", 3, 4),
	}
	groups, order := groupLocations(locs)
	out := formatReferences(groups, order, len(locs), false, true)

	if !strings.Contains(out, "L3:4") {
		t.Errorf("verbose output must contain L3:4, got:\n%s", out)
	}
}

// resolveLSPSymbolPosition underpins lsp_query's symbol_name affordance: it maps
// a symbol name to the line:column of its name identifier, or returns an error
// result for not-found / ambiguous names. It does not require a running LSP.
func TestResolveLSPSymbolPosition(t *testing.T) {
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	goSrc := "package main\n" + // 1
		"\n" + // 2
		"type A struct{}\n" + // 3
		"func (a A) Run() {}\n" + // 4
		"\n" + // 5
		"type B struct{}\n" + // 6
		"func (b B) Run() {}\n" + // 7
		"\n" + // 8
		"func Unique() {}\n" // 9
	f := writeFile(t, tmpDir, "main.go", goSrc)
	ctx := context.Background()

	t.Run("unique symbol resolves to its name position", func(t *testing.T) {
		line, col, errRes := srv.resolveLSPSymbolPosition(ctx, f, "Unique", "")
		if errRes != nil {
			t.Fatalf("unexpected error result for Unique: %s", errorText(errRes))
		}
		if line != 9 || col != 6 {
			t.Errorf("Unique position = %d:%d, want 9:6", line, col)
		}
	})

	t.Run("ambiguous symbol errors", func(t *testing.T) {
		_, _, errRes := srv.resolveLSPSymbolPosition(ctx, f, "Run", "")
		if errRes == nil {
			t.Fatal("expected ambiguity error for Run")
		}
		if !strings.Contains(errorText(errRes), "ambiguous") {
			t.Errorf("expected 'ambiguous' in error, got: %s", errorText(errRes))
		}
	})

	t.Run("missing symbol errors", func(t *testing.T) {
		_, _, errRes := srv.resolveLSPSymbolPosition(ctx, f, "Nope", "")
		if errRes == nil {
			t.Fatal("expected not-found error for Nope")
		}
		if !strings.Contains(errorText(errRes), "not found") {
			t.Errorf("expected 'not found' in error, got: %s", errorText(errRes))
		}
	})
}

func callLSP(t *testing.T, srv *Server, args map[string]interface{}) (string, bool) {
	t.Helper()
	req := mcp.CallToolRequest{}
	req.Params.Arguments = args
	res, err := srv.handleLSPQuery(context.Background(), req)
	if err != nil {
		t.Fatalf("handleLSPQuery error: %v", err)
	}
	if res == nil || len(res.Content) == 0 {
		t.Fatal("empty result")
	}
	return errorText(res), res.IsError
}

func withLSPManager(t *testing.T, srv *Server, root string, timeout time.Duration) {
	t.Helper()
	srv.lspManager = lsp.NewManager(root, slog.New(slog.NewTextHandler(io.Discard, nil)))
	srv.lspManager.SetTimeout(timeout)
	t.Cleanup(func() { _ = srv.lspManager.Close() })
}

// shimGopls puts a gopls script with the given body first on PATH.
func shimGopls(t *testing.T, body string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gopls"), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestLSPQueryValidation(t *testing.T) {
	tmp := t.TempDir()
	f := writeFile(t, tmp, "main.go", "package main\n\nfunc Unique() {}\n")

	t.Run("nil manager is an error not a panic", func(t *testing.T) {
		srv := newTestServer(t, tmp)
		text, isErr := callLSP(t, srv, map[string]interface{}{"action": "hover", "file": f, "line": 1, "column": 1})
		if !isErr || !strings.Contains(text, "disabled") {
			t.Errorf("got %q (error=%v)", text, isErr)
		}
	})

	srv := newTestServer(t, tmp)
	withLSPManager(t, srv, tmp, time.Second)

	tests := []struct {
		name string
		args map[string]interface{}
		want []string
	}{
		{"unknown action lists all", map[string]interface{}{"action": "explode", "file": f},
			[]string{"hover", "definition", "references", "rename", "diagnostics"}},
		{"symbol_name with line", map[string]interface{}{"action": "hover", "file": f, "symbol_name": "Unique", "line": 3},
			[]string{"symbol_name cannot be combined"}},
		{"symbol_name with column", map[string]interface{}{"action": "hover", "file": f, "symbol_name": "Unique", "column": 2},
			[]string{"symbol_name cannot be combined"}},
		{"rename needs new_name", map[string]interface{}{"action": "rename", "file": f, "line": 3, "column": 6},
			[]string{"new_name is required"}},
		{"new_name only for rename", map[string]interface{}{"action": "hover", "file": f, "line": 3, "column": 6, "new_name": "x"},
			[]string{"new_name is only valid for action=rename"}},
		{"diagnostics rejects position", map[string]interface{}{"action": "diagnostics", "file": f, "line": 3},
			[]string{"line is not valid for action=diagnostics"}},
		{"compact only for references", map[string]interface{}{"action": "rename", "file": f, "line": 3, "column": 6, "new_name": "x", "compact": true},
			[]string{"compact is only valid for action=references"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text, isErr := callLSP(t, srv, tt.args)
			if !isErr {
				t.Fatalf("expected error, got %q", text)
			}
			for _, w := range tt.want {
				if !strings.Contains(text, w) {
					t.Errorf("error %q lacks %q", text, w)
				}
			}
		})
	}
}

func TestHoverFallbackOnlyWhenServerMissing(t *testing.T) {
	tmp := t.TempDir()
	f := writeFile(t, tmp, "main.go", "package main\n\nfunc Unique() {}\n")
	args := map[string]interface{}{"action": "hover", "file": f, "line": 3, "column": 6}

	tests := []struct {
		name         string
		shim         string
		emptyPath    bool
		wantFallback bool
		wantInError  string
	}{
		{name: "server not installed falls back", emptyPath: true, wantFallback: true},
		{name: "server dies at init is an error", shim: "exit 1", wantInError: "hover failed"},
		{name: "server hangs at init is an error", shim: "sleep 30", wantInError: "hover"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.emptyPath {
				t.Setenv("PATH", t.TempDir())
			} else {
				shimGopls(t, tt.shim)
			}
			srv := newTestServer(t, tmp)
			withLSPManager(t, srv, tmp, 500*time.Millisecond)

			text, isErr := callLSP(t, srv, args)
			if tt.wantFallback {
				if isErr || !strings.Contains(text, "AST fallback") {
					t.Errorf("want AST fallback, got %q (error=%v)", text, isErr)
				}
				return
			}
			if !isErr || strings.Contains(text, "AST fallback") || !strings.Contains(text, tt.wantInError) {
				t.Errorf("want error containing %q without fallback, got %q (error=%v)", tt.wantInError, text, isErr)
			}
		})
	}
}

func TestReadFilePreviewTruncatesOnRuneBoundary(t *testing.T) {
	tmp := t.TempDir()
	srv := newTestServer(t, tmp)
	for _, pad := range []int{0, 1} {
		long := strings.Repeat("a", pad) + strings.Repeat("é", PreviewLineMaxLength)
		f := writeFile(t, tmp, "long.go", long+"\n")
		out := srv.readFilePreview(f, 1, 0)
		if !utf8.ValidString(out) {
			t.Errorf("pad=%d: preview is not valid UTF-8: %q", pad, out)
		}
		if !strings.Contains(out, "...") {
			t.Errorf("pad=%d: preview not truncated", pad)
		}
	}
}

func TestFormatWorkspaceEdit(t *testing.T) {
	tmp := t.TempDir()
	srv := newTestServer(t, tmp)
	f := writeFile(t, tmp, "a.go", "x := \"😀\"; greet()\n")
	uri := "file://" + f

	edit := &lsp.WorkspaceEdit{
		DocumentChanges: []lsp.DocumentChange{
			{TextDocument: &lsp.VersionedTextDocumentIdentifier{URI: uri}, Edits: []lsp.TextEdit{
				{Range: lsp.Range{Start: lsp.Position{Line: 0, Character: 11}, End: lsp.Position{Line: 0, Character: 16}}, NewText: "welcome"},
			}},
			{Kind: "rename", OldURI: uri, NewURI: "file://" + filepath.Join(tmp, "b.go")},
		},
	}
	out := srv.formatWorkspaceEdit(edit, srv.newFileLines(), "welcome")
	// UTF-16 offset 11 is byte offset 13 (the emoji is 4 bytes, 2 units): 1-indexed col 14.
	for _, want := range []string{"1 edit(s) in 1 file(s)", "NOT applied", "a.go", "1:14-1:19", `"welcome"`, "rename file a.go -> b.go"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestLSPQueryWithGopls(t *testing.T) {
	if _, err := exec.LookPath("gopls"); err != nil {
		t.Skip("gopls not installed")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, root, "go.mod", "module example.com/e2e\n\ngo 1.21\n")
	// The emoji makes the byte column of greet differ from its UTF-16 column.
	src := "package main\n\nfunc greet() string { return \"hi\" }\n\nvar s = \"😀\"; var x = greet()\n\nfunc main() { _, _ = s, x }\n"
	f := writeFile(t, root, "main.go", src)
	srv := newTestServer(t, root)
	withLSPManager(t, srv, root, 90*time.Second)

	byteCol := strings.Index("var s = \"😀\"; var x = greet()", "greet") + 1

	t.Run("hover with multibyte prefix", func(t *testing.T) {
		text, isErr := callLSP(t, srv, map[string]interface{}{"action": "hover", "file": f, "line": 5, "column": byteCol})
		if isErr || !strings.Contains(text, "greet") {
			t.Errorf("got %q (error=%v)", text, isErr)
		}
	})
	t.Run("references report byte columns", func(t *testing.T) {
		text, isErr := callLSP(t, srv, map[string]interface{}{"action": "references", "file": f, "symbol_name": "greet", "compact": true})
		if isErr || !strings.Contains(text, "5:"+strconv.Itoa(byteCol)) {
			t.Errorf("want 5:%d in %q (error=%v)", byteCol, text, isErr)
		}
	})
	t.Run("rename lists edits and leaves the file alone", func(t *testing.T) {
		text, isErr := callLSP(t, srv, map[string]interface{}{"action": "rename", "file": f, "symbol_name": "greet", "new_name": "welcome"})
		if isErr || !strings.Contains(text, "2 edit(s)") || !strings.Contains(text, "5:"+strconv.Itoa(byteCol)) {
			t.Errorf("got %q (error=%v)", text, isErr)
		}
		if b, _ := os.ReadFile(f); string(b) != src {
			t.Error("rename modified the file")
		}
	})
	t.Run("diagnostics see an edit", func(t *testing.T) {
		if err := os.WriteFile(f, []byte(src+"\nvar broken int = \"text\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		future := time.Now().Add(time.Minute)
		_ = os.Chtimes(f, future, future)
		text, isErr := callLSP(t, srv, map[string]interface{}{"action": "diagnostics", "file": f})
		if isErr || !strings.Contains(text, "error") || !strings.Contains(text, "string") {
			t.Errorf("got %q (error=%v)", text, isErr)
		}
	})
}

func TestReadFilePreviewStripsCarriageReturn(t *testing.T) {
	tmp := t.TempDir()
	srv := newTestServer(t, tmp)
	f := writeFile(t, tmp, "crlf.go", "package a\r\nfunc B() {}\r\n")
	out := srv.readFilePreview(f, 2, 1)
	if strings.Contains(out, "\r") {
		t.Errorf("preview keeps carriage return: %q", out)
	}
	if !strings.Contains(out, "func B() {}") {
		t.Errorf("preview lost line text: %q", out)
	}
}

func TestLSPErrorResultCodes(t *testing.T) {
	tests := []struct {
		err    error
		name   string
		prefix string
	}{
		{context.DeadlineExceeded, "deadline", "[1203]"},
		{fmt.Errorf("wrapped: %w", context.DeadlineExceeded), "wrapped deadline", "[1203]"},
		{errors.New("boom"), "other", "hover failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := lspErrorResult("hover", tt.err)
			text := res.Content[0].(mcp.TextContent).Text
			if !res.IsError || !strings.HasPrefix(text, tt.prefix) {
				t.Errorf("text=%q want prefix %q", text, tt.prefix)
			}
		})
	}
}
