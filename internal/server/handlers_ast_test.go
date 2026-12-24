package server

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
)

func runAST(t *testing.T, srv *Server, args map[string]interface{}) (string, bool) {
	t.Helper()
	req := mcp.CallToolRequest{}
	req.Params.Arguments = args
	res, err := srv.handleASTQuery(context.Background(), req)
	if err != nil {
		t.Fatalf("handleASTQuery: %v", err)
	}
	return res.Content[0].(mcp.TextContent).Text, res.IsError
}

func writeASTFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestASTQueryValidation(t *testing.T) {
	srv, dir := newFeaturesServer(t)
	base := func() map[string]interface{} {
		return map[string]interface{}{"pattern": "func $NAME() $RET", "language": "go", "paths": []interface{}{dir}}
	}
	tests := []struct {
		mutate  func(m map[string]interface{})
		name    string
		want    string
		wantErr bool
	}{
		{func(m map[string]interface{}) { m["pattern"] = "" }, "empty pattern", "pattern", true},
		{func(m map[string]interface{}) { m["language"] = "klingon" }, "bad language", "unsupported language", true},
		{func(m map[string]interface{}) { m["max_results"] = float64(0) }, "zero max", "max_results", true},
		{func(m map[string]interface{}) { m["max_results"] = float64(-3) }, "negative max", "max_results", true},
		{func(m map[string]interface{}) { m["max_results"] = float64(1000000) }, "huge max capped", "a.go", false},
		{func(m map[string]interface{}) { m["paths"] = []interface{}{filepath.Join(dir, "nope")} }, "missing path", "not found", true},
		{func(m map[string]interface{}) { m["paths"] = []interface{}{"/etc"} }, "outside path", "outside workspace", true},
		{func(m map[string]interface{}) { m["paths"] = []interface{}{dir, filepath.Join(dir, "nope")} }, "partial path", "[warning: path not found", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := base()
			tt.mutate(m)
			text, isErr := runAST(t, srv, m)
			if isErr != tt.wantErr || !strings.Contains(text, tt.want) {
				t.Errorf("isErr=%v want %v, text=%q want substring %q", isErr, tt.wantErr, text, tt.want)
			}
		})
	}
}

func TestASTQueryLanguageExtensions(t *testing.T) {
	srv, dir := newFeaturesServer(t)
	writeASTFile(t, filepath.Join(dir, "c.cc"), "int add(int a, int b) { return a + b; }\n")
	writeASTFile(t, filepath.Join(dir, "h.h"), "int sub(int a, int b) { return a - b; }\n")
	writeASTFile(t, filepath.Join(dir, "x.tsx"), "function Comp() { return 1; }\n")

	tests := []struct{ lang, pattern, file string }{
		{"c++", "int $NAME($$$ARGS) { $$$BODY }", "c.cc"},
		{"c", "int $NAME($$$ARGS) { $$$BODY }", "h.h"},
		{"typescript", "function $NAME() { $$$BODY }", "x.tsx"},
	}
	for _, tt := range tests {
		t.Run(tt.lang+"/"+tt.file, func(t *testing.T) {
			text, _ := runAST(t, srv, map[string]interface{}{"pattern": tt.pattern, "language": tt.lang, "paths": []interface{}{dir}})
			if strings.Contains(text, "scanned 0 files") {
				t.Errorf("expected %s walked (scanned 0 files), got %q", tt.file, text)
			}
		})
	}
}

func TestASTQuerySymlinkOutsideRootSkipped(t *testing.T) {
	srv, dir := newFeaturesServer(t)
	outside := t.TempDir()
	writeASTFile(t, filepath.Join(outside, "secret.go"), "package x\n\nfunc Secret() int { return 1 }\n")
	if err := os.Symlink(filepath.Join(outside, "secret.go"), filepath.Join(dir, "link.go")); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	text, _ := runAST(t, srv, map[string]interface{}{"pattern": "func $NAME() $RET", "language": "go", "paths": []interface{}{dir}})
	if strings.Contains(text, "Secret") || strings.Contains(text, "link.go") {
		t.Errorf("symlink target outside root leaked: %q", text)
	}
	if !strings.Contains(text, "a.go") {
		t.Errorf("regular files must still match: %q", text)
	}
}

func TestASTQueryFailedFilesFooter(t *testing.T) {
	srv, dir := newFeaturesServer(t)
	bad := filepath.Join(dir, "unreadable.go")
	writeASTFile(t, bad, "package x\n")
	if err := os.Chmod(bad, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(bad, 0o600) })
	if f, err := os.Open(bad); err == nil {
		_ = f.Close()
		t.Skip("file still readable (running as root)")
	}
	text, _ := runAST(t, srv, map[string]interface{}{"pattern": "func $NAME() $RET", "language": "go", "paths": []interface{}{dir}})
	if !strings.Contains(text, "[1 files failed]") {
		t.Errorf("expected failure footer, got %q", text)
	}
}

func TestASTQueryCursorFingerprintMismatch(t *testing.T) {
	srv, dir := newFeaturesServer(t)
	args := func(cur string) map[string]interface{} {
		m := map[string]interface{}{"pattern": "func $NAME() $RET", "language": "go", "paths": []interface{}{dir}, "max_results": float64(2)}
		if cur != "" {
			m["cursor"] = cur
		}
		return m
	}
	text, _ := runAST(t, srv, args(""))
	var cur string
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "[cursor: ") {
			cur = strings.TrimSuffix(strings.Fields(line)[1], ",")
		}
	}
	if cur == "" {
		t.Fatalf("no cursor in %q", text)
	}
	if out, isErr := runAST(t, srv, args(cur)); isErr {
		t.Fatalf("unchanged tree must accept cursor: %q", out)
	}
	writeASTFile(t, filepath.Join(dir, "c.go"), "package main\n\nfunc Zeta() int { return 3 }\n")
	out, isErr := runAST(t, srv, args(cur))
	if !isErr || !strings.Contains(out, "results changed") {
		t.Errorf("expected results-changed error, got isErr=%v %q", isErr, out)
	}
}

func TestASTQueryCursorHashCoversInFile(t *testing.T) {
	a := &astQueryParams{pattern: "p", language: "go"}
	b := &astQueryParams{pattern: "p", language: "go", inFile: "*.go"}
	c := &astQueryParams{pattern: "p", language: "go", notInFile: "*.go"}
	if astQueryHash(a) == astQueryHash(b) || astQueryHash(a) == astQueryHash(c) || astQueryHash(b) == astQueryHash(c) {
		t.Error("in_file and not_in_file must change the query hash")
	}
}

func TestASTQueryCountCapFooter(t *testing.T) {
	got := buildASTCursorFooter(astCountCap, 0, 50, "h", "fp", true)
	if !strings.Contains(got, "remaining: 9950+]") {
		t.Errorf("capped footer: %q", got)
	}
	if got := buildASTCursorFooter(3, 0, 50, "h", "fp", false); got != "" {
		t.Errorf("no footer expected, got %q", got)
	}
}

func TestASTQueryFilterErrorsAreToolErrors(t *testing.T) {
	srv, dir := newFeaturesServer(t)
	tests := []struct {
		args map[string]interface{}
		name string
		want string
	}{
		{map[string]interface{}{"name_matches": "(["}, "bad regex", "name_matches"},
		{map[string]interface{}{"in_file": "[a-"}, "bad in_file glob", "in_file"},
		{map[string]interface{}{"not_in_file": "[a-"}, "bad not_in_file glob", "not_in_file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := map[string]interface{}{"pattern": "func $NAME() $RET", "language": "go", "paths": []interface{}{dir}}
			for k, v := range tt.args {
				args[k] = v
			}
			text, isErr := runAST(t, srv, args)
			if !isErr || !strings.Contains(text, tt.want) {
				t.Errorf("isErr=%v text=%q, want error containing %q", isErr, text, tt.want)
			}
			if strings.Contains(text, "files failed") {
				t.Errorf("query error must not count as failed files: %q", text)
			}
		})
	}
}

func TestASTQueryInFileFilter(t *testing.T) {
	srv, dir := newFeaturesServer(t)
	text, isErr := runAST(t, srv, map[string]interface{}{"pattern": "func $NAME() $RET", "language": "go", "paths": []interface{}{dir}, "in_file": "b.go"})
	if isErr || !strings.Contains(text, "Delta") || strings.Contains(text, "Alpha") {
		t.Errorf("in_file=b.go: isErr=%v text=%q", isErr, text)
	}
}

func TestASTQueryPatternNoticeOnZeroMatches(t *testing.T) {
	srv, dir := newFeaturesServer(t)
	text, isErr := runAST(t, srv, map[string]interface{}{"pattern": "zzz_nonexistent $NAME ((", "language": "go", "paths": []interface{}{dir}})
	if isErr {
		t.Fatalf("unexpected error: %q", text)
	}
	if !strings.Contains(text, "[notice:") || !strings.Contains(text, "No matches found") {
		t.Errorf("want notice and no-match line, got %q", text)
	}
}

func TestASTQueryResultPathsRelativeToRoot(t *testing.T) {
	srv, dir := newFeaturesServer(t)
	text, isErr := runAST(t, srv, map[string]interface{}{"pattern": "func $NAME() $RET", "language": "go", "paths": []interface{}{dir}})
	if isErr {
		t.Fatalf("unexpected error: %q", text)
	}
	if strings.Contains(text, dir) {
		t.Errorf("result paths must be relative to the workspace root, got %q", text)
	}
	if !strings.Contains(text, "b.go") {
		t.Errorf("want b.go in results, got %q", text)
	}
}

func TestASTQueryDataLanguagesRejected(t *testing.T) {
	srv, dir := newFeaturesServer(t)
	for name, body := range map[string]string{"c.json": `{"a": 1}`, "c.yaml": "a: 1\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, lang := range []string{"json", "yaml"} {
		t.Run(lang, func(t *testing.T) {
			text, isErr := runAST(t, srv, map[string]interface{}{"pattern": "$X", "language": lang, "paths": []interface{}{dir}})
			if !isErr || !strings.Contains(text, "unsupported language") {
				t.Errorf("want unsupported-language tool error, got isErr=%v %q", isErr, text)
			}
		})
	}
}

func TestASTQuerySkipsFIFO(t *testing.T) {
	srv, dir := newFeaturesServer(t)
	if err := exec.Command("mkfifo", filepath.Join(dir, "x.go")).Run(); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	type out struct {
		text  string
		isErr bool
	}
	done := make(chan out, 1)
	go func() {
		text, isErr := runAST(t, srv, map[string]interface{}{"pattern": "func $NAME() $RET", "language": "go", "paths": []interface{}{dir}})
		done <- out{text, isErr}
	}()
	select {
	case o := <-done:
		if o.isErr {
			t.Errorf("unexpected tool error: %q", o.text)
		}
		if !strings.Contains(o.text, "a.go") {
			t.Errorf("regular files must still match: %q", o.text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ast_query hung on a FIFO named x.go")
	}
}

func TestASTQueryErrorCodes(t *testing.T) {
	srv, dir := newFeaturesServer(t)
	base := func() map[string]interface{} {
		return map[string]interface{}{"pattern": "func $NAME() $RET", "language": "go", "paths": []interface{}{dir}}
	}
	tests := []struct {
		mutate func(m map[string]interface{})
		name   string
		prefix string
	}{
		{func(m map[string]interface{}) { delete(m, "pattern") }, "missing pattern", "[1401]"},
		{func(m map[string]interface{}) { m["pattern"] = "" }, "empty pattern", "[1404]"},
		{func(m map[string]interface{}) { m["max_results"] = float64(0) }, "zero max", "[1401]"},
		{func(m map[string]interface{}) { m["language"] = "klingon" }, "unknown language", "[1101]"},
		{func(m map[string]interface{}) { m["name_matches"] = "(" }, "bad filter regex", "[1401]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := base()
			tt.mutate(m)
			text, isErr := runAST(t, srv, m)
			if !isErr || !strings.HasPrefix(text, tt.prefix) {
				t.Errorf("isErr=%v text=%q want prefix %q", isErr, text, tt.prefix)
			}
		})
	}
}

func TestASTWalkErrorResult(t *testing.T) {
	expired, cancelExpired := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelExpired()
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	tests := []struct {
		ctx    context.Context
		name   string
		prefix string
	}{
		{expired, "deadline", "[1402]"},
		{cancelled, "cancelled", "request cancelled"},
		{context.Background(), "plain", "boom"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := astWalkErrorResult(tt.ctx, errors.New("boom"))
			text := res.Content[0].(mcp.TextContent).Text
			if !res.IsError || !strings.HasPrefix(text, tt.prefix) {
				t.Errorf("text=%q want prefix %q", text, tt.prefix)
			}
		})
	}
}
