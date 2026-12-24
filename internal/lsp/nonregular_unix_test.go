//go:build unix

package lsp

import (
	"context"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/lukaszraczylo/mcp-filepuff/pkg/protocol"
)

func TestEnsureDocumentOpenRejectsNonRegularFile(t *testing.T) {
	dir := t.TempDir()
	m := testManager(dir)
	injectFake(t, m)
	srv := m.servers[protocol.LangGo]
	fifo := filepath.Join(dir, "pipe.go")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}

	done := make(chan struct{})
	var err error
	go func() {
		defer close(done)
		_, err = m.ensureDocumentOpen(context.Background(), srv, fifo)
	}()
	select {
	case <-done:
	case <-time.After(guard):
		t.Fatal("ensureDocumentOpen blocked reading a FIFO")
	}
	if err == nil {
		t.Fatal("want error for a FIFO source file")
	}
}
