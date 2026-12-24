package lsp

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	json "github.com/goccy/go-json"
	"github.com/lukaszraczylo/mcp-filepuff/pkg/errors"
	"github.com/lukaszraczylo/mcp-filepuff/pkg/protocol"
)

// LSP timeout and interval constants.
const (
	// DefaultLSPTimeout is the default timeout for LSP requests.
	DefaultLSPTimeout = 10 * time.Second
	// DefaultIdleTimeout is the duration before idle LSP servers are reaped.
	DefaultIdleTimeout = 5 * time.Minute
	// ReaperInterval is how often the idle server reaper runs.
	ReaperInterval = 60 * time.Second
	// ShutdownTimeout is the timeout for graceful LSP server shutdown.
	ShutdownTimeout = 2 * time.Second
	// MaxOpenDocs is the most documents kept open per server before the least recently used one is closed.
	MaxOpenDocs = 200
	// DiagnosticsWait is the longest the diagnostics action waits for a fresh publish.
	DiagnosticsWait = 5 * time.Second
)

// Manager manages LSP servers for different languages.
//
// Lock ordering: m.mu must always be acquired before srv.mu.
// Never acquire m.mu while holding srv.mu, and never hold srv.mu across I/O.
type Manager struct {
	servers       map[protocol.Language]*ManagedServer
	initLocks     map[protocol.Language]*sync.Mutex
	logger        *slog.Logger
	stopReaper    chan struct{}
	workspaceRoot string
	timeout       atomic.Int64 // nanoseconds
	idleTimeout   time.Duration
	mu            sync.RWMutex
	closeOnce     sync.Once
	stopped       bool
}

// ManagedServer represents a managed LSP server instance.
type ManagedServer struct {
	lastUsed     time.Time
	initErr      error
	client       *Client
	openDocs     map[string]*docState
	language     protocol.Language
	capabilities ServerCapabilities
	mu           sync.Mutex
	send         ctxLock // orders document notifications; srv.mu is never held across I/O
	docClock     uint64
	inflight     int
	ready        bool
}

// ctxLock is a mutex whose waiters give up when their context ends. The zero
// value is ready to use.
type ctxLock struct {
	once sync.Once
	ch   chan struct{}
}

func (l *ctxLock) lock(ctx context.Context) error {
	l.once.Do(func() { l.ch = make(chan struct{}, 1) })
	select {
	case l.ch <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *ctxLock) unlock() { <-l.ch }

// docState is what the server last received for an open document.
type docState struct {
	modTime  time.Time
	size     int64
	version  int
	lastUsed uint64
}

// ServerConfig contains the configuration for an LSP server.
type ServerConfig struct {
	Command []string
	Args    []string
}

// DefaultServerConfigs contains default configurations for LSP servers.
var DefaultServerConfigs = map[protocol.Language]ServerConfig{
	protocol.LangGo: {
		Command: []string{"gopls"},
		Args:    []string{"serve"},
	},
	protocol.LangTypeScript: {
		Command: []string{"typescript-language-server"},
		Args:    []string{"--stdio"},
	},
	protocol.LangJavaScript: {
		Command: []string{"typescript-language-server"},
		Args:    []string{"--stdio"},
	},
	protocol.LangPython: {
		Command: []string{"pylsp"},
	},
	protocol.LangC: {
		Command: []string{"clangd"},
	},
	protocol.LangCpp: {
		Command: []string{"clangd"},
	},
	protocol.LangRust: {
		Command: []string{"rust-analyzer"},
	},
}

// AllowedLSPBinaries is a whitelist of allowed LSP server binary names.
// This prevents command injection by ensuring only known LSP servers can be executed.
var AllowedLSPBinaries = map[string]bool{
	"gopls":                      true,
	"typescript-language-server": true,
	"pylsp":                      true,
	"clangd":                     true,
	// Common alternatives
	"tsserver":      true,
	"pyright":       true,
	"ruff-lsp":      true,
	"rust-analyzer": true,
	"ccls":          true,
}

// SetTimeout sets the per-request LSP timeout. A non-positive d keeps the
// current value. Call it before the first request.
func (m *Manager) SetTimeout(d time.Duration) {
	if d <= 0 {
		return
	}
	m.timeout.Store(int64(d))
}

// requestTimeout returns the per-request LSP timeout.
func (m *Manager) requestTimeout() time.Duration {
	return time.Duration(m.timeout.Load())
}

// NewManager creates a new LSP manager.
func NewManager(workspaceRoot string, logger *slog.Logger) *Manager {
	m := &Manager{
		servers:       make(map[protocol.Language]*ManagedServer),
		initLocks:     make(map[protocol.Language]*sync.Mutex),
		idleTimeout:   DefaultIdleTimeout,
		workspaceRoot: workspaceRoot,
		logger:        logger,
		stopReaper:    make(chan struct{}),
	}

	m.timeout.Store(int64(DefaultLSPTimeout))

	// Start idle reaper
	go m.reapIdleServers()

	return m
}

// GetServer returns or creates an LSP server for the given language.
func (m *Manager) GetServer(ctx context.Context, lang protocol.Language) (*ManagedServer, error) {
	srv, release, err := m.acquireServer(ctx, lang)
	if err != nil {
		return nil, err
	}
	release()
	return srv, nil
}

// acquireServer returns a ready server marked in use. The caller must call
// release when its request ends so the idle reaper keeps the server alive.
func (m *Manager) acquireServer(ctx context.Context, lang protocol.Language) (*ManagedServer, func(), error) {
	if srv := m.cachedServer(lang); srv != nil {
		return srv, m.releaser(srv), nil
	}

	// One start per language at a time. m.mu stays free during the slow
	// initialize handshake so other languages are not blocked.
	lock := m.initLock(lang)
	lock.Lock()
	defer lock.Unlock()

	if srv := m.cachedServer(lang); srv != nil {
		return srv, m.releaser(srv), nil
	}

	srv, err := m.startServer(ctx, lang)
	if err != nil {
		return nil, nil, err
	}

	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		_ = srv.client.Close()
		return nil, nil, errors.New(errors.ErrLSPCommunication, "LSP manager is closed")
	}
	stale := m.servers[lang]
	m.servers[lang] = srv
	m.mu.Unlock()

	if stale != nil {
		go func() { _ = stale.client.Close() }()
	}
	m.logger.Info("started LSP server", "language", lang)
	return srv, m.releaser(srv), nil
}

func (m *Manager) initLock(lang protocol.Language) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	l, ok := m.initLocks[lang]
	if !ok {
		l = &sync.Mutex{}
		m.initLocks[lang] = l
	}
	return l
}

// cachedServer returns a live ready server with its in-use count raised, or
// nil. A crashed server stays in the map, so liveness is checked too.
func (m *Manager) cachedServer(lang protocol.Language) *ManagedServer {
	m.mu.RLock()
	defer m.mu.RUnlock()
	srv, ok := m.servers[lang]
	if !ok || !srv.ready || !srv.client.IsRunning() {
		return nil
	}
	srv.mu.Lock()
	srv.inflight++
	srv.mu.Unlock()
	return srv
}

func (m *Manager) releaser(srv *ManagedServer) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			srv.mu.Lock()
			srv.inflight--
			srv.lastUsed = time.Now()
			srv.mu.Unlock()
		})
	}
}

// startServer spawns and initializes a server. The result has inflight=1.
func (m *Manager) startServer(ctx context.Context, lang protocol.Language) (*ManagedServer, error) {
	config, ok := DefaultServerConfigs[lang]
	if !ok {
		return nil, errors.New(errors.ErrLSPServerNotFound, fmt.Sprintf("no LSP server configured for language: %s", lang)).
			WithContext("language", string(lang)).
			WithRemediation("Configure an LSP server for this language or use a supported language")
	}

	cmdPath, err := exec.LookPath(config.Command[0])
	if err != nil {
		return nil, errors.NewLSPServerNotFound(string(lang), config.Command[0])
	}

	// Validate command against whitelist to prevent command injection
	binaryName := filepath.Base(cmdPath)
	if !AllowedLSPBinaries[binaryName] {
		return nil, errors.New(errors.ErrLSPServerNotFound, fmt.Sprintf("LSP binary %q is not in the allowed list", binaryName)).
			WithContext("language", string(lang)).
			WithContext("binary", binaryName).
			WithRemediation("Only whitelisted LSP server binaries are allowed for security reasons")
	}

	// exec.Command, not CommandContext: the server must outlive the request context.
	args := append(config.Command[1:], config.Args...)
	cmd := exec.Command(cmdPath, args...)
	cmd.Env = os.Environ()
	cmd.Dir = m.workspaceRoot
	client, err := NewClient(cmd)
	if err != nil {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		return nil, errors.Wrap(errors.ErrLSPCommunication, "failed to create LSP client", err).
			WithContext("language", string(lang)).
			WithContext("command", config.Command[0]).
			WithRemediation("Ensure the LSP server binary is executable and compatible with your system")
	}

	srv := &ManagedServer{
		client:   client,
		language: lang,
		lastUsed: time.Now(),
		openDocs: make(map[string]*docState),
		inflight: 1,
	}

	if err := m.initializeServer(ctx, srv); err != nil {
		srv.initErr = err
		wrapped := errors.Wrap(errors.ErrLSPInitFailed, "LSP server initialization failed", err).
			WithContext("language", string(lang)).
			WithContext("command", config.Command[0]).
			WithRemediation("Check LSP server logs for initialization errors")
		// The server's own stderr (missing module, bad config) explains the failure.
		if stderr := client.RecentStderr(); stderr != "" {
			wrapped = wrapped.WithContext("stderr", stderr)
		}
		_ = client.Close()
		return nil, wrapped
	}

	srv.ready = true
	return srv, nil
}

// initializeServer performs the LSP initialization handshake.
func (m *Manager) initializeServer(ctx context.Context, srv *ManagedServer) error {
	// Create context with timeout
	ctx, cancel := context.WithTimeout(ctx, m.requestTimeout())
	defer cancel()

	// Build root URI
	rootURI := fileToURI(m.workspaceRoot)

	// Send initialize request
	params := InitializeParams{
		ProcessID: os.Getpid(),
		RootURI:   rootURI,
		WorkspaceFolders: []WorkspaceFolder{
			{URI: rootURI, Name: filepath.Base(m.workspaceRoot)},
		},
		Capabilities: Capabilities{
			Workspace: WorkspaceClientCapabilities{WorkspaceFolders: true, Configuration: true},
			TextDocument: TextDocumentClientCapabilities{
				Hover: HoverCapability{
					ContentFormat: []string{"markdown", "plaintext"},
				},
				Definition: DefinitionCapability{
					LinkSupport: true,
				},
				References: ReferencesCapability{},
			},
		},
	}

	resp, err := srv.client.Call(ctx, "initialize", params)
	if err != nil {
		return fmt.Errorf("initialize failed: %w", err)
	}

	// Parse capabilities
	var result InitializeResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return fmt.Errorf("failed to parse initialize result: %w", err)
	}
	srv.capabilities = result.Capabilities

	// Send initialized notification
	if err := srv.client.Notify("initialized", struct{}{}); err != nil {
		return fmt.Errorf("initialized notification failed: %w", err)
	}

	return nil
}

// openFile returns a server for file with the document open and current. The
// caller must call release. changed reports that the server just received new
// text for the document.
func (m *Manager) openFile(ctx context.Context, file string) (srv *ManagedServer, release func(), changed bool, err error) {
	srv, release, err = m.acquireServer(ctx, protocol.DetectLanguage(file))
	if err != nil {
		return nil, nil, false, err
	}
	changed, err = m.ensureDocumentOpen(ctx, srv, file)
	if err != nil {
		release()
		return nil, nil, false, err
	}
	return srv, release, changed, nil
}

func positionParams(file string, line, col int) TextDocumentPositionParams {
	return TextDocumentPositionParams{
		TextDocument: TextDocumentIdentifier{URI: fileToURI(file)},
		Position:     Position{Line: line - 1, Character: col - 1},
	}
}

// isNullResult reports a JSON null or absent result.
func isNullResult(raw json.RawMessage) bool {
	return len(raw) == 0 || string(raw) == "null"
}

// Hover performs a hover request. line is 1-indexed and col is a 1-indexed
// UTF-16 code unit offset. A nil result means the server returned null.
func (m *Manager) Hover(ctx context.Context, file string, line, col int) (*HoverResult, error) {
	srv, release, _, err := m.openFile(ctx, file)
	if err != nil {
		return nil, err
	}
	defer release()

	ctx, cancel := context.WithTimeout(ctx, m.requestTimeout())
	defer cancel()

	resp, err := srv.client.Call(ctx, "textDocument/hover", HoverParams{TextDocumentPositionParams: positionParams(file, line, col)})
	if err != nil {
		return nil, fmt.Errorf("hover request failed: %w", err)
	}
	if isNullResult(resp.Result) {
		return nil, nil
	}

	var result HoverResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to parse hover result: %w", err)
	}
	return &result, nil
}

// Definition finds the definition of the symbol at the given position. The
// result is nil when the server returned null and empty when it returned [].
func (m *Manager) Definition(ctx context.Context, file string, line, col int) ([]Location, error) {
	srv, release, _, err := m.openFile(ctx, file)
	if err != nil {
		return nil, err
	}
	defer release()

	ctx, cancel := context.WithTimeout(ctx, m.requestTimeout())
	defer cancel()

	resp, err := srv.client.Call(ctx, "textDocument/definition", DefinitionParams{TextDocumentPositionParams: positionParams(file, line, col)})
	if err != nil {
		return nil, fmt.Errorf("definition request failed: %w", err)
	}
	if isNullResult(resp.Result) {
		return nil, nil
	}
	return parseDefinitionResult(resp.Result)
}

// parseDefinitionResult decodes a textDocument/definition result. Per LSP the
// result may be Location, Location[], LocationLink, or LocationLink[]. Because
// we advertise LinkSupport (see initialize), servers such as gopls and
// rust-analyzer return the LocationLink shape (targetUri/targetRange). A naive
// unmarshal into []Location silently succeeds with zero-value URIs/ranges, so
// decode into a unified shape that captures both and normalize to Location.
func parseDefinitionResult(raw json.RawMessage) ([]Location, error) {
	// locOrLink captures both the Location (uri/range) and LocationLink
	// (targetUri/targetRange) field sets; whichever is populated wins.
	type locOrLink struct {
		URI         string `json:"uri"`
		Range       Range  `json:"range"`
		TargetURI   string `json:"targetUri"`
		TargetRange Range  `json:"targetRange"`
	}
	toLocation := func(l locOrLink) (Location, bool) {
		if l.URI != "" {
			return Location{URI: l.URI, Range: l.Range}, true
		}
		if l.TargetURI != "" {
			return Location{URI: l.TargetURI, Range: l.TargetRange}, true
		}
		return Location{}, false
	}

	// Array form (Location[] or LocationLink[]).
	var arr []locOrLink
	if err := json.Unmarshal(raw, &arr); err == nil {
		locations := make([]Location, 0, len(arr))
		for _, l := range arr {
			if loc, ok := toLocation(l); ok {
				locations = append(locations, loc)
			}
		}
		return locations, nil
	}

	// Single object form (Location or LocationLink).
	var single locOrLink
	if err := json.Unmarshal(raw, &single); err != nil {
		return nil, fmt.Errorf("failed to parse definition result: %w", err)
	}
	if loc, ok := toLocation(single); ok {
		return []Location{loc}, nil
	}
	return nil, nil
}

// References finds all references to the symbol at the given position. The
// result is nil when the server returned null and empty when it returned [].
func (m *Manager) References(ctx context.Context, file string, line, col int, includeDeclaration bool) ([]Location, error) {
	srv, release, _, err := m.openFile(ctx, file)
	if err != nil {
		return nil, err
	}
	defer release()

	ctx, cancel := context.WithTimeout(ctx, m.requestTimeout())
	defer cancel()

	params := ReferenceParams{
		TextDocumentPositionParams: positionParams(file, line, col),
		Context:                    ReferenceContext{IncludeDeclaration: includeDeclaration},
	}
	resp, err := srv.client.Call(ctx, "textDocument/references", params)
	if err != nil {
		return nil, fmt.Errorf("references request failed: %w", err)
	}
	if isNullResult(resp.Result) {
		return nil, nil
	}

	var locations []Location
	if err := json.Unmarshal(resp.Result, &locations); err != nil {
		return nil, fmt.Errorf("failed to parse references result: %w", err)
	}
	return locations, nil
}

// Rename asks the server for the edits that rename the symbol at the position.
// It never applies them. A nil result means the server returned null.
func (m *Manager) Rename(ctx context.Context, file string, line, col int, newName string) (*WorkspaceEdit, error) {
	srv, release, _, err := m.openFile(ctx, file)
	if err != nil {
		return nil, err
	}
	defer release()

	ctx, cancel := context.WithTimeout(ctx, m.requestTimeout())
	defer cancel()

	resp, err := srv.client.Call(ctx, "textDocument/rename", RenameParams{
		TextDocumentPositionParams: positionParams(file, line, col),
		NewName:                    newName,
	})
	if err != nil {
		return nil, fmt.Errorf("rename request failed: %w", err)
	}
	if isNullResult(resp.Result) {
		return nil, nil
	}

	var edit WorkspaceEdit
	if err := json.Unmarshal(resp.Result, &edit); err != nil {
		return nil, fmt.Errorf("failed to parse rename result: %w", err)
	}
	return &edit, nil
}

// Diagnostics returns the diagnostics the server published for the file. When
// the server just received new text it waits up to DiagnosticsWait for a fresh
// publish. fresh is false when none arrived in time.
func (m *Manager) Diagnostics(ctx context.Context, file string) (diags []Diagnostic, fresh bool, err error) {
	srv, release, err := m.acquireServer(ctx, protocol.DetectLanguage(file))
	if err != nil {
		return nil, false, err
	}
	defer release()

	uri := fileToURI(file)
	_, before := srv.client.Diagnostics(uri)

	changed, err := m.ensureDocumentOpen(ctx, srv, file)
	if err != nil {
		return nil, false, err
	}

	if !changed {
		if items, gen := srv.client.Diagnostics(uri); gen > 0 {
			return items, true, nil
		}
	}

	srv.mu.Lock()
	var sent int
	if st, ok := srv.openDocs[uri]; ok {
		sent = st.version
	}
	srv.mu.Unlock()

	wait := min(m.requestTimeout(), DiagnosticsWait)
	waitCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	items, ok := srv.client.WaitDiagnostics(waitCtx, uri, before, sent)
	return items, ok, nil
}

// ensureDocumentOpen makes the server's copy of file match the disk. It sends
// didOpen for a new document and a full-text didChange when the file changed
// since the last send. changed reports whether it sent either.
func (m *Manager) ensureDocumentOpen(ctx context.Context, srv *ManagedServer, file string) (changed bool, err error) {
	uri := fileToURI(file)

	info, err := statRegular(file)
	if err != nil {
		return false, err
	}
	if srv.docCurrent(uri, info) {
		return false, nil
	}

	content, err := os.ReadFile(file)
	if err != nil {
		return false, fmt.Errorf("failed to read file: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, m.requestTimeout())
	defer cancel()
	if err := srv.send.lock(ctx); err != nil {
		return false, fmt.Errorf("waiting to send document: %w", err)
	}
	defer srv.send.unlock()

	// Another caller may have sent this content while this one waited.
	if srv.docCurrent(uri, info) {
		return false, nil
	}

	srv.mu.Lock()
	srv.docClock++
	st, open := srv.openDocs[uri]
	version := 1
	if open {
		version = st.version + 1
	}
	srv.mu.Unlock()

	if open {
		err = srv.client.NotifyCtx(ctx, "textDocument/didChange", DidChangeTextDocumentParams{
			TextDocument:   VersionedTextDocumentIdentifier{URI: uri, Version: version},
			ContentChanges: []TextDocumentContentChangeEvent{{Text: string(content)}},
		})
		if err != nil {
			return false, fmt.Errorf("didChange failed: %w", err)
		}
	} else {
		err = srv.client.NotifyCtx(ctx, "textDocument/didOpen", DidOpenTextDocumentParams{
			TextDocument: TextDocumentItem{
				URI:        uri,
				LanguageID: languageToLSPID(srv.language),
				Version:    version,
				Text:       string(content),
			},
		})
		if err != nil {
			return false, fmt.Errorf("didOpen failed: %w", err)
		}
	}

	srv.mu.Lock()
	if !open {
		st = &docState{}
		srv.openDocs[uri] = st
	}
	st.version = version
	st.modTime, st.size, st.lastUsed = info.ModTime(), info.Size(), srv.docClock
	evicted := srv.evictLRULocked(uri)
	srv.mu.Unlock()

	for _, old := range evicted {
		_ = srv.client.NotifyCtx(ctx, "textDocument/didClose", DidCloseTextDocumentParams{
			TextDocument: TextDocumentIdentifier{URI: old},
		})
	}
	return true, nil
}

// statRegular stats file and rejects anything but a regular file, because
// reading a FIFO or device can block forever.
func statRegular(file string) (os.FileInfo, error) {
	info, err := os.Stat(file)
	if err != nil {
		return nil, fmt.Errorf("failed to read file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("failed to read file: %s is not a regular file", file)
	}
	return info, nil
}

// docCurrent reports whether the server already has the file's current
// content, and marks the document as recently used when it does.
func (srv *ManagedServer) docCurrent(uri string, info os.FileInfo) bool {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	st, ok := srv.openDocs[uri]
	if !ok || st.size != info.Size() || !st.modTime.Equal(info.ModTime()) {
		return false
	}
	srv.docClock++
	st.lastUsed = srv.docClock
	return true
}

// evictLRULocked drops the least recently used documents beyond MaxOpenDocs,
// never the one named keep, and returns their URIs for the caller to close.
// The caller holds srv.mu.
func (srv *ManagedServer) evictLRULocked(keep string) []string {
	var evicted []string
	for len(srv.openDocs) > MaxOpenDocs {
		var oldest string
		var oldestUse uint64
		for uri, st := range srv.openDocs {
			if uri == keep {
				continue
			}
			if oldest == "" || st.lastUsed < oldestUse {
				oldest, oldestUse = uri, st.lastUsed
			}
		}
		if oldest == "" {
			break
		}
		delete(srv.openDocs, oldest)
		evicted = append(evicted, oldest)
	}
	return evicted
}

// CloseDocument closes a document in the server.
func (m *Manager) CloseDocument(ctx context.Context, lang protocol.Language, file string) error {
	m.mu.RLock()
	srv, ok := m.servers[lang]
	m.mu.RUnlock()

	if !ok || !srv.ready {
		return nil
	}

	uri := fileToURI(file)

	ctx, cancel := context.WithTimeout(ctx, m.requestTimeout())
	defer cancel()
	if err := srv.send.lock(ctx); err != nil {
		return fmt.Errorf("waiting to send didClose: %w", err)
	}
	defer srv.send.unlock()

	srv.mu.Lock()
	if _, ok := srv.openDocs[uri]; !ok {
		srv.mu.Unlock()
		return nil
	}
	delete(srv.openDocs, uri)
	srv.mu.Unlock()

	return srv.client.NotifyCtx(ctx, "textDocument/didClose", DidCloseTextDocumentParams{
		TextDocument: TextDocumentIdentifier{URI: uri},
	})
}

// reapIdleServers periodically closes idle servers.
func (m *Manager) reapIdleServers() {
	ticker := time.NewTicker(ReaperInterval)
	defer ticker.Stop()

	for {
		select {
		case <-m.stopReaper:
			return
		case <-ticker.C:
			m.reapOnce()
		}
	}
}

// reapOnce closes servers that are idle and have no request in flight.
func (m *Manager) reapOnce() {
	m.mu.RLock()
	snapshot := make(map[protocol.Language]*ManagedServer, len(m.servers))
	for lang, srv := range m.servers {
		snapshot[lang] = srv
	}
	m.mu.RUnlock()

	var toClose []*ManagedServer
	var langs []protocol.Language
	for lang, srv := range snapshot {
		if !m.idle(srv) {
			continue
		}
		m.mu.Lock()
		// Re-check under m.mu: a request may have taken the server meanwhile.
		if m.servers[lang] == srv && m.idle(srv) {
			toClose = append(toClose, srv)
			langs = append(langs, lang)
			delete(m.servers, lang)
		}
		m.mu.Unlock()
	}

	// Close outside the lock: Close can block waiting for the process to exit.
	for i, srv := range toClose {
		m.logger.Info("closing idle LSP server", "language", langs[i])
		_ = srv.client.Close()
	}
}

func (m *Manager) idle(srv *ManagedServer) bool {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	return srv.inflight == 0 && time.Since(srv.lastUsed) > m.idleTimeout
}

// Close shuts down all LSP servers. It is safe to call multiple times.
func (m *Manager) Close() error {
	m.closeOnce.Do(func() {
		close(m.stopReaper)

		m.mu.Lock()
		m.stopped = true
		servers := m.servers
		m.servers = make(map[protocol.Language]*ManagedServer)
		m.mu.Unlock()

		var wg sync.WaitGroup
		for lang, srv := range servers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				m.logger.Info("shutting down LSP server", "language", lang)
				ctx, cancel := context.WithTimeout(context.Background(), ShutdownTimeout)
				_, _ = srv.client.Call(ctx, "shutdown", nil)
				cancel()
				_ = srv.client.Notify("exit", nil)
				_ = srv.client.Close()
			}()
		}
		wg.Wait()
	})
	return nil
}

// IsAvailable checks if an LSP server is available for the given language.
func (m *Manager) IsAvailable(lang protocol.Language) bool {
	config, ok := DefaultServerConfigs[lang]
	if !ok {
		return false
	}

	_, err := exec.LookPath(config.Command[0])
	return err == nil
}

// fileToURI converts a file path to a properly percent-encoded file URI.
func fileToURI(file string) string {
	absPath, err := filepath.Abs(file)
	if err != nil {
		absPath = file
	}
	return (&url.URL{Scheme: "file", Path: absPath}).String()
}

// URIToFile converts a file URI to a percent-decoded file path. Other input is
// returned unchanged.
func URIToFile(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" {
		return uri
	}
	return u.Path
}

// languageToLSPID converts a language to LSP language ID.
func languageToLSPID(lang protocol.Language) string {
	switch lang {
	case protocol.LangGo:
		return "go"
	case protocol.LangTypeScript:
		return "typescript"
	case protocol.LangJavaScript:
		return "javascript"
	case protocol.LangPython:
		return "python"
	case protocol.LangC:
		return "c"
	case protocol.LangCpp:
		return "cpp"
	case protocol.LangRust:
		return "rust"
	default:
		return string(lang)
	}
}
