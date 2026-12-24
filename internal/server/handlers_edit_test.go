package server

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/lukaszraczylo/mcp-filepuff/internal/config"
	"github.com/mark3labs/mcp-go/mcp"
)

// callEdit invokes handleEditApply with the given args and returns the result.
func callEdit(t *testing.T, srv *Server, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	req := mcp.CallToolRequest{}
	req.Params.Arguments = args
	res, err := srv.handleEditApply(context.Background(), req)
	if err != nil {
		t.Fatalf("handleEditApply error: %v", err)
	}
	if res == nil {
		t.Fatal("handleEditApply returned nil result")
	}
	return res
}

// TestEditApplyPreservesBackslashSequencesText is the primary regression guard for the
// double-unescape bug: new_content arrives from the JSON-RPC layer already fully decoded,
// so the handler must write it to disk verbatim. Literal backslash sequences (\n, \t, \",
// \\) that legitimately appear in source code must survive byte-for-byte.
func TestEditApplyPreservesBackslashSequencesText(t *testing.T) {
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	f := writeFile(t, tmpDir, "note.txt", "PLACEHOLDER\n")

	// Exactly the bytes a client intends after JSON decoding: backslash sequences are
	// real source text here, NOT escapes to be interpreted.
	newContent := `printf("a\nb\tc"); re = \d+; path = "C:\\tmp"; q = \"`

	res := callEdit(t, srv, map[string]any{
		"file":          f,
		"operation":     "replace",
		"selector_text": "PLACEHOLDER",
		"new_content":   newContent,
		"response":      "none",
	})
	if res.IsError {
		t.Fatalf("edit returned error: %+v", res.Content)
	}

	got, err := os.ReadFile(f)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	want := newContent + "\n"
	if string(got) != want {
		t.Fatalf("new_content not written verbatim (double-unescape regression).\nwant: %q\ngot:  %q", want, string(got))
	}
}

// TestEditApplyDiffResponseFencedNoLabel verifies response=diff emits the unified
// diff in a ```diff fence with no redundant "Diff:" label (the fence and the diff's
// own headers already identify it; the label would only cost tokens).
func TestEditApplyDiffResponseFencedNoLabel(t *testing.T) {
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)
	f := writeFile(t, tmpDir, "note.txt", "before\n")

	res := callEdit(t, srv, map[string]any{
		"file":          f,
		"operation":     "replace",
		"selector_text": "before",
		"new_content":   "after",
		"response":      "diff",
	})
	if res.IsError {
		t.Fatalf("edit returned error: %+v", res.Content)
	}
	out := res.Content[0].(mcp.TextContent).Text
	if !strings.HasPrefix(out, "```diff\n") {
		t.Errorf("diff response should start with the ```diff fence, got:\n%s", out)
	}
	if strings.Contains(out, "Diff:") {
		t.Errorf("diff response should not carry a redundant 'Diff:' label, got:\n%s", out)
	}
}

// TestCountDiffLinesHunkAware verifies the line counter skips file headers structurally and
// counts content lines whose own text begins with + or - (previously dropped as "+++"/"---").
func TestCountDiffLinesHunkAware(t *testing.T) {
	diff := "--- a.txt\n+++ a.txt\n@@ -1,3 +1,3 @@\n context\n+++plusprefix\n+normal add\n---minusprefix\n-normal del\n"
	added, removed := countDiffLines(diff)
	if added != 2 || removed != 2 {
		t.Fatalf("hunk-aware diff count wrong: added=%d removed=%d (want 2 and 2)", added, removed)
	}
}

// TestEditApplyPreservesBackslashSequencesCode covers the AST/code path: the same verbatim
// guarantee must hold for syntactically-validated code files.
func TestEditApplyPreservesBackslashSequencesCode(t *testing.T) {
	tmpDir := t.TempDir()
	srv := newTestServer(t, tmpDir)

	src := "package main\n\nfunc demo() {\n\tprintln(\"old\")\n}\n"
	f := writeFile(t, tmpDir, "demo.go", src)

	// Real tab indentation + literal backslash sequences inside string/raw-string literals.
	newBody := "func demo() {\n\tprintln(\"a\\nb\\tc\")\n\t_ = `\\d+`\n\t_ = \"C:\\\\tmp\"\n}"

	res := callEdit(t, srv, map[string]any{
		"file":          f,
		"operation":     "replace",
		"selector_kind": "function_declaration",
		"selector_name": "demo",
		"new_content":   newBody,
		"response":      "none",
	})
	if res.IsError {
		t.Fatalf("edit returned error: %+v", res.Content)
	}

	got, err := os.ReadFile(f)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if !strings.Contains(string(got), newBody) {
		t.Fatalf("backslash sequences corrupted in code edit.\nwant substring:\n%q\ngot file:\n%q", newBody, string(got))
	}
}

func TestEditApplyAuditBehaviours(t *testing.T) {
	tests := []struct {
		name    string
		file    string
		content string
		args    map[string]any
		wantErr string
		want    string
	}{
		{
			name: "ambiguous text without selector_index", file: "a.txt", content: "x\nx\n",
			args:    map[string]any{"operation": "replace", "selector_text": "x", "new_content": "y"},
			wantErr: "matched 2 places",
		},
		{
			name: "explicit selector_index 0", file: "a.txt", content: "x\nx\n",
			args: map[string]any{"operation": "replace", "selector_text": "x", "selector_index": 0, "new_content": "y"},
			want: "y\nx\n",
		},
		{
			name: "create new file", file: "sub/new.txt", content: "",
			args: map[string]any{"operation": "create", "new_content": "hi\n"},
			want: "hi\n",
		},
		{
			name: "stale expected_hash", file: "a.txt", content: "x\n",
			args:    map[string]any{"operation": "replace", "selector_text": "x", "new_content": "y", "expected_hash": "00000000"},
			wantErr: "file changed on disk",
		},
		{
			name: "git dir denied", file: ".git/config", content: "x\n",
			args:    map[string]any{"operation": "replace", "selector_text": "x", "new_content": "y"},
			wantErr: ".git",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			srv := newTestServer(t, dir)
			path := dir + "/" + tt.file
			if tt.content != "" {
				if err := os.MkdirAll(dir+"/"+tt.file[:max(0, strings.LastIndex(tt.file, "/"))], 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(tt.content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			tt.args["file"] = path
			tt.args["response"] = "none"
			res := callEdit(t, srv, tt.args)
			if tt.wantErr != "" {
				if !res.IsError || !strings.Contains(textOf(res), tt.wantErr) {
					t.Fatalf("want error %q, got %+v", tt.wantErr, res.Content)
				}
				return
			}
			if res.IsError {
				t.Fatalf("unexpected error: %+v", res.Content)
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != tt.want {
				t.Fatalf("got %q err %v, want %q", got, err, tt.want)
			}
		})
	}
}

func TestEditApplyMaxEditSize(t *testing.T) {
	dir := t.TempDir()
	srv := newTestServer(t, dir)
	srv.cfg.MaxEditSize = 4
	f := writeFile(t, dir, "a.txt", "x\n")
	res := callEdit(t, srv, map[string]any{
		"file": f, "operation": "replace", "selector_text": "x", "new_content": "too long",
	})
	if !res.IsError || !strings.Contains(textOf(res), "limit") {
		t.Fatalf("cap not enforced: %+v", res.Content)
	}
}

func textOf(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func TestEditApplyFormatter(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("formatter fake needs sh")
	}
	tests := []struct {
		name     string
		script   string
		args     map[string]any
		wantDisk string
		wantText []string
	}{
		{name: "formatter runs", script: "tr a-z A-Z", wantDisk: "Y = 2\n", args: map[string]any{}, wantText: []string{"+1 -1", "formatted: true"}},
		{name: "format false skips", script: "tr a-z A-Z", wantDisk: "y = 2\n", args: map[string]any{"format": false}, wantText: []string{"+1 -1"}},
		{name: "failure warns and writes unformatted", script: "echo boom >&2; exit 2", wantDisk: "y = 2\n", args: map[string]any{}, wantText: []string{"warning: formatter", "boom"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.Join(t.TempDir(), "fmt.sh")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+tc.script+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			cfg := &config.Config{
				WorkspaceRoot: dir, MaxFileSize: 1 << 20, MaxParseSize: 1 << 20, MaxEditSize: 1 << 20,
				Formatters: map[string]string{"python": bin}, FormatterTimeout: 10 * time.Second,
			}
			srv, err := New(cfg, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
			if err != nil {
				t.Fatal(err)
			}
			f := writeFile(t, dir, "note.py", "x = 1\n")
			args := map[string]any{"file": f, "operation": "replace", "selector_text": "x = 1", "new_content": "y = 2"}
			for k, v := range tc.args {
				args[k] = v
			}
			res := callEdit(t, srv, args)
			if res.IsError {
				t.Fatalf("edit error: %+v", res.Content)
			}
			text := res.Content[0].(mcp.TextContent).Text
			for _, w := range tc.wantText {
				if !strings.Contains(text, w) {
					t.Errorf("response %q lacks %q", text, w)
				}
			}
			got, _ := os.ReadFile(f)
			if string(got) != tc.wantDisk {
				t.Errorf("disk = %q, want %q", got, tc.wantDisk)
			}
		})
	}
}
