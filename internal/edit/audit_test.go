package edit

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func mkFile(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func readBack(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestEditSelectorAndContentRules(t *testing.T) {
	const goSrc = "package main\n\nfunc a() {}\n\nfunc b() {}\n"
	tests := []struct {
		name      string
		file      string
		content   string
		edit      ASTEdit
		wantErr   string // substring, empty = success
		want      string // expected file content on success
		unchanged bool
	}{
		{
			name: "E1 broken code rejected", file: "m.go", content: goSrc,
			edit:    ASTEdit{Operation: EditReplace, Selector: ASTSelector{Name: "a", Kind: "function_declaration"}, NewContent: "func a( {"},
			wantErr: "syntax", unchanged: true,
		},
		{
			name: "E9 text mode on code rejects syntax errors", file: "m.go", content: goSrc,
			edit:    ASTEdit{Operation: EditReplace, Selector: ASTSelector{Text: "func a() {}"}, NewContent: "func a( {"},
			wantErr: "syntax", unchanged: true,
		},
		{
			name: "E1 already broken file stays editable", file: "m.go", content: "package main\n\nfunc a( {\n\nfunc b() {}\n",
			edit: ASTEdit{Operation: EditReplace, Selector: ASTSelector{Text: "func b() {}"}, NewContent: "func c() {}"},
			want: "package main\n\nfunc a( {\n\nfunc c() {}\n",
		},
		{
			name: "E2 negative index text", file: "n.txt", content: "x x\n",
			edit:    ASTEdit{Operation: EditDelete, Selector: ASTSelector{Text: "x", Index: -1}},
			wantErr: "selector_index", unchanged: true,
		},
		{
			name: "E3 delete last line", file: "n.txt", content: "a\nb\nc\n",
			edit: ASTEdit{Operation: EditDelete, Selector: ASTSelector{AtLine: 3}},
			want: "a\nb\n",
		},
		{
			name: "E4 ambiguous text", file: "n.txt", content: "x\ny\nx\n",
			edit:    ASTEdit{Operation: EditReplace, Selector: ASTSelector{Text: "x"}, NewContent: "z"},
			wantErr: "matched 2 places (lines 1, 3)", unchanged: true,
		},
		{
			name: "E4 explicit index zero", file: "n.txt", content: "x\ny\nx\n",
			edit: ASTEdit{Operation: EditReplace, Selector: ASTSelector{Text: "x", IndexSet: true}, NewContent: "z"},
			want: "z\ny\nx\n",
		},
		{
			name: "E4 overlapping not counted", file: "n.txt", content: "aaa\n",
			edit: ASTEdit{Operation: EditReplace, Selector: ASTSelector{Text: "aa"}, NewContent: "b"},
			want: "ba\n",
		},
		{
			name: "E4 ambiguous AST kind", file: "m.go", content: goSrc,
			edit:    ASTEdit{Operation: EditDelete, Selector: ASTSelector{Kind: "function_declaration"}},
			wantErr: "matched 2 places (lines 3, 5)", unchanged: true,
		},
		{
			name: "E5 CRLF text selector", file: "n.txt", content: "one\r\ntwo\r\nthree\r\n",
			edit: ASTEdit{Operation: EditReplace, Selector: ASTSelector{Text: "one\ntwo"}, NewContent: "X"},
			want: "X\r\nthree\r\n",
		},
		{
			name: "E5 CRLF regex selector", file: "n.txt", content: "one\r\ntwo\r\nthree\r\n",
			edit: ASTEdit{Operation: EditReplace, Selector: ASTSelector{TextPattern: `one\ntwo`}, NewContent: "X"},
			want: "X\r\nthree\r\n",
		},
		{
			name: "E6 text with at_line", file: "n.txt", content: "a\nb\n",
			edit:    ASTEdit{Operation: EditDelete, Selector: ASTSelector{Text: "a", AtLine: 2}},
			wantErr: "cannot be combined", unchanged: true,
		},
		{
			name: "E6 line_end with kind", file: "m.go", content: goSrc,
			edit:    ASTEdit{Operation: EditDelete, Selector: ASTSelector{Kind: "function_declaration", AtLine: 3, LineEnd: 5}},
			wantErr: "line_end", unchanged: true,
		},
		{
			name: "E6 line_end without line", file: "n.txt", content: "a\n",
			edit:    ASTEdit{Operation: EditDelete, Selector: ASTSelector{Text: "a", LineEnd: 2}},
			wantErr: "selector", unchanged: true,
		},
		{
			name: "E7 insert_before keeps indent", file: "m.go", content: "package main\n\nfunc f() {\n\tx := 1\n\t_ = x\n}\n",
			edit: ASTEdit{Operation: EditInsertBefore, Selector: ASTSelector{Kind: "short_var_declaration"}, NewContent: "\ty := 2"},
			want: "package main\n\nfunc f() {\n\ty := 2\n\tx := 1\n\t_ = x\n}\n",
		},
		{
			name: "E8 delete leaves no blank line", file: "m.go", content: "package main\n\nfunc f() {\n\tx := 1\n\t_ = x\n}\n",
			edit: ASTEdit{Operation: EditDelete, Selector: ASTSelector{Kind: "short_var_declaration"}},
			want: "package main\n\nfunc f() {\n\t_ = x\n}\n",
		},
		{
			name: "E11 name needs a name field", file: "m.go", content: "package main\n\nfunc f() {\n\ta := 1\n\t_ = a\n}\n",
			edit:    ASTEdit{Operation: EditDelete, Selector: ASTSelector{Name: "a"}},
			wantErr: "no AST nodes", unchanged: true,
		},
		{
			name: "E12 no-op not applied", file: "n.txt", content: "a\nb\n",
			edit: ASTEdit{Operation: EditReplace, Selector: ASTSelector{Text: "a"}, NewContent: "a"},
			want: "a\nb\n",
		},
		{
			name: "F12 binary refused", file: "n.txt", content: "a\x00b\n",
			edit:    ASTEdit{Operation: EditReplace, Selector: ASTSelector{Text: "a"}, NewContent: "c"},
			wantErr: "binary", unchanged: true,
		},
		{
			name: "F12 file size cap", file: "n.txt", content: "abcdef\n",
			edit:    ASTEdit{Operation: EditReplace, Selector: ASTSelector{Text: "a"}, NewContent: "c", MaxFileSize: 3},
			wantErr: "size", unchanged: true,
		},
		{
			name: "D5 new_content cap", file: "n.txt", content: "a\n",
			edit:    ASTEdit{Operation: EditReplace, Selector: ASTSelector{Text: "a"}, NewContent: "cccc", MaxEditSize: 3},
			wantErr: "limit", unchanged: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := mkFile(t, tt.file, tt.content)
			ed := tt.edit
			ed.File = p
			res, err := mkEngine(t).Apply(context.Background(), &ed)
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantErr != "" {
				if res.Success || !strings.Contains(res.Error, tt.wantErr) {
					t.Fatalf("want error containing %q, got success=%v err=%q", tt.wantErr, res.Success, res.Error)
				}
				if tt.unchanged && readBack(t, p) != tt.content {
					t.Fatal("file was modified")
				}
				return
			}
			if !res.Success {
				t.Fatalf("unexpected error: %s", res.Error)
			}
			if got := readBack(t, p); got != tt.want {
				t.Fatalf("content:\nwant %q\ngot  %q", tt.want, got)
			}
			if tt.want == tt.content && res.Applied {
				t.Fatal("no-op edit reported Applied")
			}
		})
	}
}

func TestAtomicWritePreservesSymlinkAndMode(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.txt")
	if err := os.WriteFile(real, []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(real, 0o755|os.ModeSetgid); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.txt")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	res, err := mkEngine(t).Apply(context.Background(), &ASTEdit{
		File: link, Operation: EditReplace, Selector: ASTSelector{Text: "hello"}, NewContent: "bye",
	})
	if err != nil || !res.Success {
		t.Fatalf("apply: %v %+v", err, res)
	}
	if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("link replaced by regular file: %v", err)
	}
	if got := readBack(t, real); got != "bye\n" {
		t.Fatalf("real content %q", got)
	}
	fi, _ := os.Stat(real)
	if fi.Mode()&(os.ModePerm|os.ModeSetgid) != 0o755|os.ModeSetgid {
		t.Fatalf("mode lost: %v", fi.Mode())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Fatalf("temp file left behind: %v", entries)
	}
}

func TestLockKeyResolvesAliasesAndCleansUp(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(real, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "b.txt")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	e := mkEngine(t)
	k1, _ := resolveTarget(real)
	k2, _ := resolveTarget(link)
	if k1 != k2 {
		t.Fatalf("alias keys differ: %q %q", k1, k2)
	}
	unlock := e.lockFile(k1)
	if len(e.locks) != 1 {
		t.Fatalf("locks = %d", len(e.locks))
	}
	unlock()
	if len(e.locks) != 0 {
		t.Fatalf("idle lock entries leaked: %d", len(e.locks))
	}
}

func TestStaleAndExpectedHash(t *testing.T) {
	p := mkFile(t, "n.txt", "alpha\n")
	e := mkEngine(t)
	res, _ := e.Apply(context.Background(), &ASTEdit{
		File: p, Operation: EditReplace, Selector: ASTSelector{Text: "alpha"}, NewContent: "beta",
		ExpectedHash: "deadbeef",
	})
	if res.Success || !strings.Contains(res.Error, "file changed on disk") {
		t.Fatalf("stale hash accepted: %+v", res)
	}
	res, _ = e.Apply(context.Background(), &ASTEdit{
		File: p, Operation: EditReplace, Selector: ASTSelector{Text: "alpha"}, NewContent: "beta",
		ExpectedHash: contentEtag([]byte("alpha\n"))[:8],
	})
	if !res.Success {
		t.Fatalf("matching hash rejected: %s", res.Error)
	}

	before, _ := os.Stat(p)
	if err := os.WriteFile(p, []byte("changed!!\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := e.writeAtomic(p, p, []byte("x"), before)
	if err == nil || !strings.Contains(err.Error(), "file changed on disk") {
		t.Fatalf("stale write not aborted: %v", err)
	}
	if readBack(t, p) != "changed!!\n" {
		t.Fatal("stale write clobbered the file")
	}
}

func TestCreateOperation(t *testing.T) {
	dir := t.TempDir()
	e := mkEngine(t)
	p := filepath.Join(dir, "sub", "deep", "new.go")
	res, _ := e.Apply(context.Background(), &ASTEdit{File: p, Operation: EditCreate, NewContent: "package x\n"})
	if !res.Success || !res.Applied {
		t.Fatalf("create failed: %+v", res)
	}
	fi, err := os.Stat(p)
	if err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("stat: %v %v", fi, err)
	}
	if di, _ := os.Stat(filepath.Dir(p)); di.Mode().Perm() != 0o755 {
		t.Fatalf("dir perm %v", di.Mode().Perm())
	}
	res, _ = e.Apply(context.Background(), &ASTEdit{File: p, Operation: EditCreate, NewContent: "package y\n"})
	if res.Success || !strings.Contains(res.Error, "already exists") {
		t.Fatalf("overwrite allowed: %+v", res)
	}
	res, _ = e.Apply(context.Background(), &ASTEdit{File: filepath.Join(dir, "bad.go"), Operation: EditCreate, NewContent: "func ("})
	if res.Success {
		t.Fatal("syntactically broken create accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "bad.go")); err == nil {
		t.Fatal("broken file was written")
	}
	res, _ = e.Preview(context.Background(), &ASTEdit{File: filepath.Join(dir, "p.txt"), Operation: EditCreate, NewContent: "hi\n"})
	if !res.Success || res.Applied || res.Diff == "" {
		t.Fatalf("preview: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(dir, "p.txt")); err == nil {
		t.Fatal("preview wrote the file")
	}
}

func TestProtectedPathsDenied(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".git", "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	hook := filepath.Join(dir, ".git", "hooks", "pre-commit")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, ".mcp-filepuff.json")
	if err := os.WriteFile(cfg, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := mkEngine(t)
	for _, tc := range []struct {
		path string
		op   EditOperation
	}{{hook, EditReplace}, {cfg, EditReplace}, {filepath.Join(dir, ".git", "config"), EditCreate}} {
		res, _ := e.Apply(context.Background(), &ASTEdit{File: tc.path, Operation: tc.op, Selector: ASTSelector{AtLine: 1}, NewContent: "x\n"})
		if res.Success || !strings.Contains(res.Error, ".git") {
			t.Errorf("%s: write allowed: %+v", tc.path, res)
		}
	}
}

func TestDescribeWriteError(t *testing.T) {
	for errno, want := range map[syscall.Errno]string{
		syscall.ENOSPC: "no space left",
		syscall.EROFS:  "read-only",
		syscall.EACCES: "permission denied",
	} {
		t.Run(want, func(t *testing.T) {
			got := describeWriteError(&os.PathError{Op: "write", Path: "x", Err: errno})
			if !strings.Contains(got.Error(), want) {
				t.Fatalf("got %q", got)
			}
		})
	}
}

func TestConcurrentApplyAliasesSerialised(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "c.txt")
	if err := os.WriteFile(real, []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "l.txt")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	e := mkEngine(t)
	done := make(chan string, 8)
	for i := range 8 {
		path := real
		if i%2 == 1 {
			path = link
		}
		go func() {
			res, _ := e.Apply(context.Background(), &ASTEdit{
				File: path, Operation: EditInsertAfter, Selector: ASTSelector{AtLine: 1, LineEnd: 1},
				NewContent: fmt.Sprintf("line%d", i),
			})
			done <- res.Error
		}()
	}
	for range 8 {
		if msg := <-done; msg != "" {
			t.Errorf("concurrent edit failed: %s", msg)
		}
	}
	if n := strings.Count(readBack(t, real), "line"); n != 8 {
		t.Fatalf("lost updates: %d of 8", n)
	}
}
