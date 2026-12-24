package format

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const testTimeout = 10 * time.Second

func script(t *testing.T, dir, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("formatter fakes need sh")
	}
	p := filepath.Join(dir, "fake.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRunnerFormat(t *testing.T) {
	tests := []struct {
		name        string
		body        string
		argsSuffix  string
		timeout     time.Duration
		maxEdit     int64
		file        string
		input       string
		wantOut     string
		wantWarning string
		wantRan     bool
	}{
		{name: "success", body: "tr a-z A-Z", file: "a.go", input: "abc\n", wantOut: "ABC\n", wantRan: true},
		{name: "file placeholder", body: `printf '%s' "$1"`, argsSuffix: " --path={file}", file: "a.go", input: "x", wantOut: "--path=ROOT/a.go", wantRan: true},
		{name: "no formatter for language", body: "tr a-z A-Z", file: "a.py", input: "abc\n", wantOut: "abc\n"},
		{name: "non-zero exit", body: "echo boom >&2; exit 3", file: "a.go", input: "abc\n", wantOut: "abc\n", wantWarning: "boom"},
		{name: "stderr first line only", body: "printf 'first\\nsecond\\n' >&2; exit 1", file: "a.go", input: "abc\n", wantOut: "abc\n", wantWarning: "first"},
		{name: "empty output", body: "cat >/dev/null", file: "a.go", input: "abc\n", wantOut: "abc\n", wantWarning: "empty output"},
		{name: "timeout", body: "exec sleep 30", timeout: 100 * time.Millisecond, file: "a.go", input: "abc\n", wantOut: "abc\n", wantWarning: "timed out"},
		{name: "output cap", body: "yes | head -c 100000", maxEdit: 10, file: "a.go", input: "abc\n", wantOut: "abc\n", wantWarning: "output exceeds"},
		{name: "shell metacharacters stay literal", body: `printf '%s|' "$@"`, argsSuffix: " ; touch PWNED $(id) `id`", file: "a.go", input: "x", wantOut: ";|touch|PWNED|$(id)|`id`|", wantRan: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			bin := script(t, t.TempDir(), tc.body)
			timeout := tc.timeout
			if timeout == 0 {
				timeout = testTimeout
			}
			maxEdit := tc.maxEdit
			if maxEdit == 0 {
				maxEdit = 1 << 20
			}
			r := New(map[string]string{"go": bin + tc.argsSuffix}, root, timeout, maxEdit)
			file := filepath.Join(root, tc.file)
			out, ran, warn := r.Format(context.Background(), file, []byte(tc.input))

			want := strings.ReplaceAll(tc.wantOut, "ROOT", root)
			if string(out) != want {
				t.Errorf("out = %q, want %q", out, want)
			}
			if ran != tc.wantRan {
				t.Errorf("ran = %v, want %v", ran, tc.wantRan)
			}
			if !strings.Contains(warn, tc.wantWarning) || (tc.wantWarning == "" && warn != "") {
				t.Errorf("warning = %q, want it to contain %q", warn, tc.wantWarning)
			}
			if _, err := os.Stat(filepath.Join(root, "PWNED")); err == nil {
				t.Error("shell metacharacters were executed")
			}
		})
	}
}

func TestRunnerFormatStartError(t *testing.T) {
	r := New(map[string]string{"go": "/nonexistent/formatter-bin"}, t.TempDir(), testTimeout, 1<<20)
	out, ran, warn := r.Format(context.Background(), "a.go", []byte("abc"))
	if string(out) != "abc" || ran || !strings.Contains(warn, "formatter /nonexistent/formatter-bin failed") {
		t.Errorf("got out=%q ran=%v warn=%q", out, ran, warn)
	}
}

func TestNewSkipsBadEntries(t *testing.T) {
	r := New(map[string]string{"klingon": "x", "go": "  ", "python": "black -"}, "", testTimeout, 1)
	if len(r.commands) != 1 {
		t.Errorf("commands = %v, want only python", r.commands)
	}
}

func TestFirstLineTruncates(t *testing.T) {
	got := firstLine(strings.Repeat("a", 500) + "\nnext")
	if len(got) > maxWarningBytes+3 || strings.Contains(got, "next") {
		t.Errorf("firstLine len=%d %q", len(got), got)
	}
}
