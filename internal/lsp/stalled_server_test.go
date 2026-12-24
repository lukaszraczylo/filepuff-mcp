package lsp

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lukaszraczylo/mcp-filepuff/pkg/protocol"
)

// guard bounds a wait so a regression fails the test instead of hanging it.
const guard = 20 * time.Second

func waitDone(t *testing.T, what string, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(guard):
		t.Fatalf("%s did not finish: blocked behind the stalled server", what)
	}
}

// waitWriteInFlight blocks until a client write holds the write lock.
func waitWriteInFlight(t *testing.T, c *Client) {
	t.Helper()
	deadline := time.Now().Add(guard)
	for time.Now().Before(deadline) {
		if c.writeMu.TryLock() {
			c.writeMu.Unlock()
			time.Sleep(time.Millisecond)
			continue
		}
		return
	}
	t.Fatal("write never started")
}

func TestStalledServerDoesNotBlockOthers(t *testing.T) {
	dir := t.TempDir()
	m := testManager(dir)
	injectFakeLang(t, m, protocol.LangPython, false)
	injectFakeLang(t, m, protocol.LangGo, true)
	m.idleTimeout = time.Hour

	m.mu.RLock()
	stuck, other := m.servers[protocol.LangGo], m.servers[protocol.LangPython]
	m.mu.RUnlock()
	other.mu.Lock()
	other.lastUsed = time.Now().Add(-2 * time.Hour)
	other.mu.Unlock()

	big := writeGoFile(t, dir, "big.go", "package a\n// "+strings.Repeat("x", 8<<20)+"\n", time.Now().Add(-time.Hour))
	small := writeGoFile(t, dir, "p.py", "x = 1\n", time.Now().Add(-time.Hour))

	stuckCtx, cancelStuck := context.WithCancel(context.Background())
	defer cancelStuck()
	stuckErr := make(chan error, 1)
	go func() {
		_, err := m.ensureDocumentOpen(stuckCtx, stuck, big)
		stuckErr <- err
	}()
	waitWriteInFlight(t, stuck.client)

	t.Run("other language still opens documents", func(t *testing.T) {
		done := make(chan struct{})
		var changed bool
		var err error
		go func() {
			defer close(done)
			changed, err = m.ensureDocumentOpen(context.Background(), other, small)
		}()
		waitDone(t, "other-language didOpen", done)
		if err != nil || !changed {
			t.Fatalf("changed=%v err=%v, want true,nil", changed, err)
		}
	})

	t.Run("reaper still runs and closes the idle server", func(t *testing.T) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			m.reapOnce()
		}()
		waitDone(t, "reapOnce", done)
		m.mu.RLock()
		_, pyAlive := m.servers[protocol.LangPython]
		_, goAlive := m.servers[protocol.LangGo]
		m.mu.RUnlock()
		if pyAlive || !goAlive {
			t.Errorf("python alive=%v go alive=%v, want false,true", pyAlive, goAlive)
		}
	})

	t.Run("stuck request returns when its context ends", func(t *testing.T) {
		select {
		case err := <-stuckErr:
			t.Fatalf("stuck request returned early: %v", err)
		default:
		}
		cancelStuck()
		select {
		case err := <-stuckErr:
			if !errors.Is(err, context.Canceled) {
				t.Errorf("err = %v, want context.Canceled", err)
			}
		case <-time.After(guard):
			t.Fatal("stuck request ignored its context")
		}
		stuck.mu.Lock()
		_, tracked := stuck.openDocs[fileToURI(big)]
		stuck.mu.Unlock()
		if tracked {
			t.Error("document recorded as open although the send failed")
		}
	})
}

func TestStalledServerRequestHonoursTimeout(t *testing.T) {
	dir := t.TempDir()
	m := testManager(dir)
	injectFakeLang(t, m, protocol.LangGo, true)
	m.SetTimeout(200 * time.Millisecond)
	srv := m.servers[protocol.LangGo]
	big := writeGoFile(t, dir, "big.go", "package a\n// "+strings.Repeat("x", 8<<20)+"\n", time.Now().Add(-time.Hour))

	done := make(chan struct{})
	var err error
	go func() {
		defer close(done)
		_, err = m.ensureDocumentOpen(context.Background(), srv, big)
	}()
	waitDone(t, "ensureDocumentOpen", done)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
}

func TestConcurrentOpenSendsOneDidOpen(t *testing.T) {
	dir := t.TempDir()
	m := testManager(dir)
	logPath := injectFake(t, m)
	srv := m.servers[protocol.LangGo]
	file := writeGoFile(t, dir, "a.go", "package a\n", time.Now().Add(-time.Hour))

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := m.ensureDocumentOpen(context.Background(), srv, file); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if got := len(waitLog(t, logPath, `"textDocument/didOpen"`, 1)); got != 1 {
		t.Errorf("didOpen count = %d, want 1", got)
	}
	if got := len(fakeLog(t, logPath, `"textDocument/didChange"`)); got != 0 {
		t.Errorf("didChange count = %d, want 0", got)
	}
}
