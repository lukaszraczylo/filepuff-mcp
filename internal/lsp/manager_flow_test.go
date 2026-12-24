package lsp

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lukaszraczylo/mcp-filepuff/pkg/protocol"
)

func testManager(root string) *Manager {
	return NewManager(root, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// injectFake installs a started fake server as the manager's Go server.
func injectFake(t *testing.T, m *Manager) string {
	t.Helper()
	return injectFakeLang(t, m, protocol.LangGo, false)
}

// injectFakeLang installs a started fake server for lang. A stalled server
// stops reading stdin after initialize.
func injectFakeLang(t *testing.T, m *Manager, lang protocol.Language, stall bool) string {
	t.Helper()
	if stall {
		t.Setenv("FAKE_LSP_STALL", "1")
	} else {
		t.Setenv("FAKE_LSP_STALL", "")
	}
	c, logPath := newFakeClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.Call(ctx, "initialize", struct{}{}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.servers[lang] = &ManagedServer{
		client:   c,
		language: lang,
		lastUsed: time.Now(),
		openDocs: make(map[string]*docState),
		ready:    true,
	}
	m.mu.Unlock()
	t.Cleanup(func() { _ = m.Close() })
	return logPath
}

func writeGoFile(t *testing.T, dir, name, text string, mtime time.Time) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEnsureDocumentOpenSendsDidChangeAfterEdit(t *testing.T) {
	dir := t.TempDir()
	m := testManager(dir)
	logPath := injectFake(t, m)
	base := time.Now().Add(-time.Hour)
	file := writeGoFile(t, dir, "a.go", "package a\n", base)

	srv := m.servers[protocol.LangGo]
	tests := []struct {
		name        string
		edit        func()
		wantChanged bool
		wantOpens   int
		wantChanges int
		wantVersion int
	}{
		{"first call opens", func() {}, true, 1, 0, 1},
		{"unchanged file sends nothing", func() {}, false, 1, 0, 1},
		{"edited file sends didChange", func() { writeGoFile(t, dir, "a.go", "package a\n\nvar X = 1\n", base.Add(time.Minute)) }, true, 1, 1, 2},
		{"edit with same size and new mtime", func() { writeGoFile(t, dir, "a.go", "package a\n\nvar X = 2\n", base.Add(2*time.Minute)) }, true, 1, 2, 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.edit()
			changed, err := m.ensureDocumentOpen(context.Background(), srv, file)
			if err != nil {
				t.Fatal(err)
			}
			if changed != tt.wantChanged {
				t.Errorf("changed = %v, want %v", changed, tt.wantChanged)
			}
			if got := len(waitLog(t, logPath, `"textDocument/didOpen"`, tt.wantOpens)); got != tt.wantOpens {
				t.Errorf("didOpen count = %d, want %d", got, tt.wantOpens)
			}
			if got := len(waitLog(t, logPath, `"textDocument/didChange"`, tt.wantChanges)); got != tt.wantChanges {
				t.Errorf("didChange count = %d, want %d", got, tt.wantChanges)
			}
			if got := srv.openDocs[fileToURI(file)].version; got != tt.wantVersion {
				t.Errorf("version = %d, want %d", got, tt.wantVersion)
			}
		})
	}
	last := fakeLog(t, logPath, `"textDocument/didChange"`)
	if !strings.Contains(last[len(last)-1], "var X = 2") || !strings.Contains(last[len(last)-1], `"version":3`) {
		t.Errorf("last didChange lacks full text or version: %s", last[len(last)-1])
	}
}

func TestOpenDocsLRUEviction(t *testing.T) {
	dir := t.TempDir()
	m := testManager(dir)
	logPath := injectFake(t, m)
	srv := m.servers[protocol.LangGo]
	base := time.Now().Add(-time.Hour)

	files := make([]string, MaxOpenDocs+5)
	for i := range files {
		files[i] = writeGoFile(t, dir, fmt.Sprintf("f%03d.go", i), "package a\n", base)
	}
	for i, f := range files {
		if _, err := m.ensureDocumentOpen(context.Background(), srv, f); err != nil {
			t.Fatal(err)
		}
		if i == 10 { // keep the first file hot so it survives eviction
			if _, err := m.ensureDocumentOpen(context.Background(), srv, files[0]); err != nil {
				t.Fatal(err)
			}
		}
	}

	if got := len(srv.openDocs); got != MaxOpenDocs {
		t.Errorf("open docs = %d, want %d", got, MaxOpenDocs)
	}
	if _, ok := srv.openDocs[fileToURI(files[0])]; !ok {
		t.Error("recently used document was evicted")
	}
	if _, ok := srv.openDocs[fileToURI(files[1])]; ok {
		t.Error("least recently used document was not evicted")
	}
	if got := len(waitLog(t, logPath, `"textDocument/didClose"`, 5)); got != 5 {
		t.Errorf("didClose count = %d, want 5", got)
	}
}

func TestManagerHoverRenameDiagnostics(t *testing.T) {
	dir := t.TempDir()
	m := testManager(dir)
	injectFake(t, m)
	base := time.Now().Add(-time.Hour)
	file := writeGoFile(t, dir, "a.go", "package a\n", base)
	ctx := context.Background()

	t.Run("hover", func(t *testing.T) {
		h, err := m.Hover(ctx, file, 1, 1)
		if err != nil || h == nil || h.Contents.Value != "hover!" {
			t.Fatalf("hover = %+v, err %v", h, err)
		}
	})

	t.Run("definition empty array is not nil", func(t *testing.T) {
		locs, err := m.Definition(ctx, file, 1, 1)
		if err != nil || locs == nil || len(locs) != 0 {
			t.Fatalf("locs = %#v, err %v; want empty non-nil", locs, err)
		}
	})

	t.Run("rename returns edit without applying", func(t *testing.T) {
		edit, err := m.Rename(ctx, file, 1, 1, "bar")
		if err != nil || edit == nil || len(edit.DocumentChanges) != 1 || edit.DocumentChanges[0].Edits[0].NewText != "bar" {
			t.Fatalf("edit = %+v, err %v", edit, err)
		}
		if b, _ := os.ReadFile(file); string(b) != "package a\n" {
			t.Errorf("file was modified: %q", b)
		}
	})

	t.Run("diagnostics cached, then refreshed after edit", func(t *testing.T) {
		items, fresh, err := m.Diagnostics(ctx, file)
		if err != nil || !fresh || len(items) != 1 {
			t.Fatalf("diags = %+v fresh=%v err=%v", items, fresh, err)
		}
		if items[0].Message != "len=10" {
			t.Errorf("message = %q, want len=10", items[0].Message)
		}
		writeGoFile(t, dir, "a.go", "package a\n\nvar X = 1\n", base.Add(time.Minute))
		items, fresh, err = m.Diagnostics(ctx, file)
		if err != nil || !fresh || items[0].Message != "len=21" {
			t.Fatalf("after edit: %+v fresh=%v err=%v", items, fresh, err)
		}
	})
}

func TestReaperSkipsBusyServers(t *testing.T) {
	dir := t.TempDir()
	m := testManager(dir)
	injectFake(t, m)
	srv := m.servers[protocol.LangGo]
	m.idleTimeout = time.Millisecond
	srv.lastUsed = time.Now().Add(-time.Hour)

	srv.inflight = 1
	m.reapOnce()
	if _, ok := m.servers[protocol.LangGo]; !ok {
		t.Fatal("busy server was reaped")
	}

	srv.inflight = 0
	m.reapOnce()
	if _, ok := m.servers[protocol.LangGo]; ok {
		t.Fatal("idle server was not reaped")
	}
}

func TestReleaseUpdatesLastUsed(t *testing.T) {
	m := testManager(t.TempDir())
	injectFake(t, m)
	srv := m.servers[protocol.LangGo]
	srv.lastUsed = time.Now().Add(-time.Hour)

	_, release, err := m.acquireServer(context.Background(), protocol.LangGo)
	if err != nil {
		t.Fatal(err)
	}
	if srv.inflight != 1 {
		t.Fatalf("inflight = %d, want 1", srv.inflight)
	}
	release()
	release()
	if srv.inflight != 0 || time.Since(srv.lastUsed) > time.Minute {
		t.Errorf("after release: inflight=%d lastUsed=%v", srv.inflight, srv.lastUsed)
	}
}

func TestURIToFileDecodes(t *testing.T) {
	tests := []struct{ name, uri, want string }{
		{"plain", "file:///tmp/a.go", "/tmp/a.go"},
		{"space", "file:///tmp/my%20dir/a.go", "/tmp/my dir/a.go"},
		{"unicode", "file:///tmp/%C3%A9/a.go", "/tmp/é/a.go"},
		{"not a file uri", "/tmp/a.go", "/tmp/a.go"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := URIToFile(tt.uri); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// fakeBinDir puts shell shims named after LSP binaries on PATH. Each shim runs
// the fake server in this test binary.
func fakeBinDir(t *testing.T, shims map[string]string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	for name, env := range shims {
		script := fmt.Sprintf("#!/bin/sh\n%s FAKE_LSP=1 exec %q\n", env, exe)
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return bin
}

func TestSlowInitDoesNotBlockOtherLanguages(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "fake.log")
	t.Setenv("FAKE_LSP_LOG", logPath)
	fakeBinDir(t, map[string]string{
		"gopls":  "FAKE_INIT_DELAY=3s",
		"clangd": "FAKE_INIT_DELAY=0s",
	})
	root := t.TempDir()
	m := testManager(root)
	t.Cleanup(func() { _ = m.Close() })

	goDone := make(chan error, 1)
	go func() {
		_, err := m.GetServer(context.Background(), protocol.LangGo)
		goDone <- err
	}()
	time.Sleep(200 * time.Millisecond)

	// Ordering, not elapsed time: the race detector slows process start-up too much for a time budget.
	if _, err := m.GetServer(context.Background(), protocol.LangC); err != nil {
		t.Fatalf("clangd: %v", err)
	}
	select {
	case <-goDone:
		t.Fatal("C server became ready only after the slow Go init finished")
	default:
	}
	if err := <-goDone; err != nil {
		t.Fatalf("gopls: %v", err)
	}

	init := fakeLog(t, logPath, `"method":"initialize"`)
	if len(init) == 0 {
		t.Fatal("no initialize logged")
	}
	rootURI := fileToURI(root)
	for _, want := range []string{`"rootUri":"` + rootURI + `"`, `"workspaceFolders":[{"uri":"` + rootURI + `","name":"` + filepath.Base(root) + `"}]`} {
		if !strings.Contains(init[0], want) {
			t.Errorf("initialize lacks %s: %s", want, init[0])
		}
	}
}

func TestGoplsEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("gopls"); err != nil {
		t.Skip("gopls not installed")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/e2e\n\ngo 1.21\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	src := "package main\n\nfunc greet() string { return \"hi\" }\n\nfunc main() { _ = greet() }\n"
	file := filepath.Join(root, "main.go")
	if err := os.WriteFile(file, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}

	m := testManager(root)
	m.SetTimeout(90 * time.Second)
	t.Cleanup(func() { _ = m.Close() })
	ctx := context.Background()

	hover, err := m.Hover(ctx, file, 3, 7)
	if err != nil {
		t.Fatalf("hover (init must accept gopls capabilities): %v", err)
	}
	if hover == nil || !strings.Contains(hover.Contents.Value, "greet") {
		t.Fatalf("hover = %+v", hover)
	}

	edit, err := m.Rename(ctx, file, 3, 7, "welcome")
	if err != nil || edit == nil {
		t.Fatalf("rename = %+v, err %v", edit, err)
	}
	total := 0
	for _, dc := range edit.DocumentChanges {
		total += len(dc.Edits)
	}
	for _, es := range edit.Changes {
		total += len(es)
	}
	if total != 2 {
		t.Errorf("rename edits = %d, want 2 (declaration and call)", total)
	}

	// Edit the file to introduce a type error: gopls must see the change.
	bad := src + "\nvar broken int = \"text\"\n"
	if err := os.WriteFile(file, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Minute)
	_ = os.Chtimes(file, future, future)

	diags, fresh, err := m.Diagnostics(ctx, file)
	if err != nil || !fresh {
		t.Fatalf("diagnostics err=%v fresh=%v", err, fresh)
	}
	var sawError bool
	for _, d := range diags {
		if d.Severity == 1 && strings.Contains(d.Message, "string") {
			sawError = true
		}
	}
	if !sawError {
		t.Errorf("no type error reported after edit: %+v", diags)
	}
}
