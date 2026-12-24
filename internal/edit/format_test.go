package edit

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lukaszraczylo/mcp-filepuff/internal/parser"
)

// fakeFormatter upper-cases the word "keep" so a test can see whether it ran.
type fakeFormatter struct {
	warning string
	calls   int
}

func (f *fakeFormatter) Format(_ context.Context, _ string, content []byte) ([]byte, bool, string) {
	f.calls++
	if f.warning != "" {
		return content, false, f.warning
	}
	return bytes.ReplaceAll(content, []byte("keep"), []byte("KEEP")), true, ""
}

func TestEngineFormatter(t *testing.T) {
	const orig = "package main\n\nfunc A() {}\n"
	tests := []struct {
		name        string
		op          EditOperation
		noFormat    bool
		warning     string
		apply       bool
		wantDisk    string
		wantWarning string
		wantFmt     bool
		wantCalls   int
	}{
		{name: "replace formats", op: EditReplace, apply: true, wantDisk: "package main\n\nfunc KEEP() {}\n", wantFmt: true, wantCalls: 1},
		{name: "format disabled", op: EditReplace, noFormat: true, apply: true, wantDisk: "package main\n\nfunc keep() {}\n"},
		{name: "formatter warning keeps content", op: EditReplace, warning: "formatter x failed: boom", apply: true, wantDisk: "package main\n\nfunc keep() {}\n", wantWarning: "boom", wantCalls: 1},
		{name: "dry run diff shows formatted content", op: EditReplace, apply: false, wantDisk: orig, wantFmt: true, wantCalls: 1},
		{name: "create formats", op: EditCreate, apply: true, wantDisk: "package main\n\nfunc KEEP() {}\n", wantFmt: true, wantCalls: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			registry := parser.NewRegistry()
			defer registry.Close()
			e := NewEngine(registry)
			ff := &fakeFormatter{warning: tc.warning}
			e.SetFormatter(ff)

			path := filepath.Join(t.TempDir(), "a.go")
			ed := &ASTEdit{File: path, Operation: tc.op, NoFormat: tc.noFormat, NewContent: "func keep() {}", MaxFileSize: 1 << 20, MaxEditSize: 1 << 20}
			if tc.op == EditCreate {
				ed.NewContent = "package main\n\nfunc keep() {}\n"
			} else {
				if err := os.WriteFile(path, []byte(orig), 0o644); err != nil {
					t.Fatal(err)
				}
				ed.Selector = ASTSelector{Kind: "function_declaration", Name: "A"}
			}

			var res *EditResult
			var err error
			if tc.apply {
				res, err = e.Apply(context.Background(), ed)
			} else {
				res, err = e.Preview(context.Background(), ed)
			}
			if err != nil || !res.Success {
				t.Fatalf("edit failed: err=%v res=%+v", err, res)
			}
			if ff.calls != tc.wantCalls {
				t.Errorf("formatter calls = %d, want %d", ff.calls, tc.wantCalls)
			}
			if res.Formatted != tc.wantFmt {
				t.Errorf("Formatted = %v, want %v", res.Formatted, tc.wantFmt)
			}
			if !strings.Contains(res.FormatWarning, tc.wantWarning) || (tc.wantWarning == "" && res.FormatWarning != "") {
				t.Errorf("FormatWarning = %q, want %q", res.FormatWarning, tc.wantWarning)
			}
			if tc.wantFmt && !strings.Contains(res.Diff, "KEEP") {
				t.Errorf("diff lacks formatted content:\n%s", res.Diff)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.wantDisk {
				t.Errorf("disk = %q, want %q", got, tc.wantDisk)
			}
		})
	}
}
