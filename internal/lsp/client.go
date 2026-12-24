// Package lsp provides a generic LSP client implementation.
package lsp

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	json "github.com/goccy/go-json"
)

// ProcessKillTimeout is the timeout for waiting for a process to exit before force killing.
const ProcessKillTimeout = 5 * time.Second

// StderrBufferSize is the buffer size for draining stderr.
const StderrBufferSize = 1024

// StderrCaptureMax is the maximum number of recent stderr bytes retained for
// diagnostics (e.g. to explain an init failure). Older bytes are dropped.
const StderrCaptureMax = 4096

// MaxMessageSize is the largest message body the client accepts.
const MaxMessageSize = 64 << 20

// maxDiagnosticURIs bounds the per-URI diagnostics cache.
const maxDiagnosticURIs = 1024

// Client represents an LSP client connection.
type Client struct {
	stdin         io.WriteCloser
	stdout        io.ReadCloser
	stderr        io.ReadCloser
	cmd           *exec.Cmd
	pending       map[int64]chan *Response
	done          chan struct{}
	notifications chan *Notification
	requestID     atomic.Int64
	runningMu     sync.RWMutex
	stopOnce      sync.Once
	mu            sync.Mutex
	stderrMu      sync.Mutex
	stderrTail    []byte // most recent stderr, capped at StderrCaptureMax (diagnostics)
	running       bool

	writeMu  sync.Mutex
	readers  sync.WaitGroup
	diagMu   sync.Mutex
	diags    map[string]diagState
	diagGen  uint64
	diagWake chan struct{}
}

type diagState struct {
	items      []Diagnostic
	gen        uint64
	version    int
	hasVersion bool
}

// Request represents a JSON-RPC request.
type Request struct {
	Params  interface{} `json:"params,omitempty"`
	JSONRPC string      `json:"jsonrpc"`
	Method  string      `json:"method"`
	ID      int64       `json:"id"`
}

// Response represents a JSON-RPC response.
type Response struct {
	Error   *ResponseError  `json:"error,omitempty"`
	JSONRPC string          `json:"jsonrpc"`
	Result  json.RawMessage `json:"result,omitempty"`
	ID      int64           `json:"id"`
}

// envelope decodes any incoming message. ID stays raw because servers may use
// string ids for their own requests.
type envelope struct {
	ID     json.RawMessage `json:"id"`
	Error  *ResponseError  `json:"error"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
}

func (e *envelope) hasID() bool {
	id := bytes.TrimSpace(e.ID)
	return len(id) > 0 && !bytes.Equal(id, []byte("null"))
}

// ResponseError represents a JSON-RPC error.
type ResponseError struct {
	Data    interface{} `json:"data,omitempty"`
	Message string      `json:"message"`
	Code    int         `json:"code"`
}

func (e *ResponseError) Error() string {
	return fmt.Sprintf("LSP error %d: %s", e.Code, e.Message)
}

// Notification represents a JSON-RPC notification.
type Notification struct {
	JSONRPC string          `json:"jsonrpc"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// NewClient creates a new LSP client from a command.
func NewClient(cmd *exec.Cmd) (*Client, error) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("failed to get stdin pipe: %w", err)
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("failed to get stdout pipe: %w", err)
	}

	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("failed to get stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, fmt.Errorf("failed to start LSP server: %w", err)
	}

	c := &Client{
		cmd:           cmd,
		stdin:         stdin,
		stdout:        stdout,
		stderr:        stderr,
		pending:       make(map[int64]chan *Response),
		done:          make(chan struct{}),
		running:       true,
		notifications: make(chan *Notification, 100),
		diags:         make(map[string]diagState),
		diagWake:      make(chan struct{}),
	}

	c.readers.Add(2)
	go func() {
		defer c.readers.Done()
		c.readLoop()
	}()

	// Drain stderr so the server never blocks on a full pipe.
	go func() {
		defer c.readers.Done()
		c.drainStderr()
	}()

	return c, nil
}

// drainStderr consumes stderr output to prevent the LSP server from blocking.
// LSP servers may write diagnostic messages to stderr which we discard.
//
// Cancellation note: the goroutine parks in the blocking stderr.Read below, so
// closing c.done does not interrupt it directly — termination relies on the
// read returning an error when the pipe reaches EOF (the process is killed on
// Close). The c.done check is only a best-effort fast path for the case where
// done is already closed between reads.
func (c *Client) drainStderr() {
	buf := make([]byte, StderrBufferSize)
	for {
		select {
		case <-c.done:
			return
		default:
		}
		n, err := c.stderr.Read(buf)
		if n > 0 {
			c.captureStderr(buf[:n])
		}
		if err != nil {
			return
		}
	}
}

// captureStderr appends p to the retained stderr tail, keeping at most
// StderrCaptureMax bytes (dropping the oldest).
func (c *Client) captureStderr(p []byte) {
	c.stderrMu.Lock()
	defer c.stderrMu.Unlock()
	c.stderrTail = append(c.stderrTail, p...)
	if len(c.stderrTail) > StderrCaptureMax {
		c.stderrTail = c.stderrTail[len(c.stderrTail)-StderrCaptureMax:]
	}
}

// RecentStderr returns the retained tail of the server's stderr, trimmed. Useful
// for surfacing why an LSP server failed to start.
func (c *Client) RecentStderr() string {
	c.stderrMu.Lock()
	defer c.stderrMu.Unlock()
	return strings.TrimSpace(string(c.stderrTail))
}

// Call sends a request and waits for a response.
func (c *Client) Call(ctx context.Context, method string, params interface{}) (*Response, error) {
	c.runningMu.RLock()
	if !c.running {
		c.runningMu.RUnlock()
		return nil, fmt.Errorf("client is not running")
	}
	c.runningMu.RUnlock()

	id := c.requestID.Add(1)
	req := &Request{
		JSONRPC: "2.0",
		ID:      id,
		Method:  method,
		Params:  params,
	}

	// Create response channel
	respChan := make(chan *Response, 1)
	c.mu.Lock()
	c.pending[id] = respChan
	c.mu.Unlock()

	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	// Send request
	if err := c.send(req); err != nil {
		return nil, fmt.Errorf("failed to send request: %w", err)
	}

	// Wait for response
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.done:
		return nil, fmt.Errorf("client closed")
	case resp := <-respChan:
		if resp.Error != nil {
			return nil, resp.Error
		}
		return resp, nil
	}
}

// Notify sends a notification (no response expected).
func (c *Client) Notify(method string, params interface{}) error {
	return c.NotifyCtx(context.Background(), method, params)
}

// NotifyCtx sends a notification. When ctx ends before the server accepts the
// write, the client is closed and ctx's error is returned.
func (c *Client) NotifyCtx(ctx context.Context, method string, params interface{}) error {
	c.runningMu.RLock()
	if !c.running {
		c.runningMu.RUnlock()
		return fmt.Errorf("client is not running")
	}
	c.runningMu.RUnlock()

	notif := struct {
		Params  interface{} `json:"params,omitempty"`
		JSONRPC string      `json:"jsonrpc"`
		Method  string      `json:"method"`
	}{
		JSONRPC: "2.0",
		Method:  method,
		Params:  params,
	}

	return c.sendCtx(ctx, notif)
}

// Notifications returns a channel for receiving server notifications.
func (c *Client) Notifications() <-chan *Notification {
	return c.notifications
}

// Close shuts down the client and the LSP server. It does not close the
// Notifications channel; select on Done to detect shutdown.
func (c *Client) Close() error {
	c.stopOnce.Do(func() {
		c.runningMu.Lock()
		c.running = false
		c.runningMu.Unlock()

		close(c.done)

		// Close stdin to signal the server
		_ = c.stdin.Close()

		// Cmd.Wait closes the pipes, so the readers must finish first.
		readersDone := make(chan struct{})
		go func() {
			c.readers.Wait()
			close(readersDone)
		}()

		select {
		case <-readersDone:
		case <-time.After(ProcessKillTimeout):
			_ = c.cmd.Process.Kill()
			select {
			case <-readersDone:
			case <-time.After(ProcessKillTimeout):
			}
		}
		_ = c.cmd.Wait()
	})
	return nil
}

// Done is closed when the client shuts down.
func (c *Client) Done() <-chan struct{} {
	return c.done
}

// send writes one JSON-RPC message to the server as a single write.
func (c *Client) send(msg interface{}) error {
	return c.sendCtx(context.Background(), msg)
}

// sendCtx is send bounded by ctx. A server that stops reading stdin blocks the
// write forever, so an abandoned write closes the client to unblock it.
func (c *Client) sendCtx(ctx context.Context, msg interface{}) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("failed to marshal message: %w", err)
	}

	frame := make([]byte, 0, len(data)+32)
	frame = append(frame, fmt.Sprintf("Content-Length: %d\r\n\r\n", len(data))...)
	frame = append(frame, data...)

	if ctx.Done() == nil {
		return c.writeFrame(frame)
	}
	errc := make(chan error, 1)
	go func() { errc <- c.writeFrame(frame) }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		go func() { _ = c.Close() }()
		return fmt.Errorf("write abandoned: %w", ctx.Err())
	}
}

func (c *Client) writeFrame(frame []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := c.stdin.Write(frame); err != nil {
		return fmt.Errorf("failed to write message: %w", err)
	}
	return nil
}

// readLoop reads and dispatches messages from the server.
// On exit (for any reason), it drains all pending Call waiters with a
// synthetic error so that goroutines blocked in Call are unblocked.
func (c *Client) readLoop() {
	// On exit (EOF/error from a crashed or closed server) mark the client not
	// running so subsequent Calls fail fast — otherwise they pass the running
	// guard, send to a dead stdin, and block until their own timeout. Then
	// unblock any already-in-flight waiters. LIFO: setRunning(false) runs first.
	defer c.drainPending()
	defer c.setRunning(false)

	reader := bufio.NewReader(c.stdout)

	for {
		select {
		case <-c.done:
			return
		default:
		}

		body, err := readMessage(reader)
		if err != nil {
			return
		}
		if len(body) == 0 {
			continue
		}

		var env envelope
		if err := json.Unmarshal(body, &env); err != nil {
			continue
		}

		switch {
		case env.Method != "" && env.hasID():
			go c.replyToServerRequest(env.ID, env.Method, env.Params)
		case env.Method != "":
			c.handleNotification(&Notification{JSONRPC: "2.0", Method: env.Method, Params: env.Params})
		case env.hasID():
			c.dispatchResponse(&env)
		}
	}
}

// readMessage reads one Content-Length framed body. A malformed or oversized
// header is an error because the stream cannot be resynchronised.
func readMessage(reader *bufio.Reader) ([]byte, error) {
	contentLength := -1
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return nil, err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			break
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok || !strings.EqualFold(strings.TrimSpace(name), "content-length") {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil || n < 0 {
			return nil, fmt.Errorf("invalid Content-Length %q", value)
		}
		if n > MaxMessageSize {
			return nil, fmt.Errorf("message of %d bytes exceeds the %d byte limit", n, MaxMessageSize)
		}
		contentLength = n
	}
	if contentLength < 0 {
		return nil, fmt.Errorf("message without Content-Length")
	}

	body := make([]byte, contentLength)
	if _, err := io.ReadFull(reader, body); err != nil {
		return nil, err
	}
	return body, nil
}

func (c *Client) dispatchResponse(env *envelope) {
	id, ok := parseRequestID(env.ID)
	if !ok {
		return
	}
	resp := &Response{JSONRPC: "2.0", ID: id, Result: env.Result, Error: env.Error}

	c.mu.Lock()
	defer c.mu.Unlock()
	if ch, ok := c.pending[id]; ok {
		// Non-blocking: the channel is buffered(1) and read once, so a
		// duplicate response must not block while c.mu is held.
		select {
		case ch <- resp:
		default:
		}
	}
}

func parseRequestID(raw json.RawMessage) (int64, bool) {
	t := bytes.Trim(bytes.TrimSpace(raw), `"`)
	id, err := strconv.ParseInt(string(t), 10, 64)
	return id, err == nil
}

func (c *Client) handleNotification(n *Notification) {
	if n.Method == "textDocument/publishDiagnostics" {
		var p PublishDiagnosticsParams
		if err := json.Unmarshal(n.Params, &p); err == nil && p.URI != "" {
			c.storeDiagnostics(p)
		}
	}
	select {
	case c.notifications <- n:
	default:
		// Drop notification if channel is full
	}
}

type serverReply struct {
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *ResponseError  `json:"error,omitempty"`
	JSONRPC string          `json:"jsonrpc"`
}

// replyToServerRequest answers a request the server sends to the client so the
// server never waits on a reply that does not come.
func (c *Client) replyToServerRequest(id json.RawMessage, method string, params json.RawMessage) {
	reply := serverReply{ID: id, JSONRPC: "2.0"}
	switch method {
	case "window/workDoneProgress/create", "client/registerCapability", "client/unregisterCapability":
		reply.Result = json.RawMessage("null")
	case "workspace/configuration":
		var p struct {
			Items []json.RawMessage `json:"items"`
		}
		_ = json.Unmarshal(params, &p)
		nulls := make([]json.RawMessage, len(p.Items))
		for i := range nulls {
			nulls[i] = json.RawMessage("null")
		}
		data, err := json.Marshal(nulls)
		if err != nil {
			return
		}
		reply.Result = data
	default:
		reply.Error = &ResponseError{Code: -32601, Message: "method not found: " + method}
	}
	_ = c.send(reply)
}

func (c *Client) storeDiagnostics(p PublishDiagnosticsParams) {
	c.diagMu.Lock()
	defer c.diagMu.Unlock()
	if _, known := c.diags[p.URI]; !known && len(c.diags) >= maxDiagnosticURIs {
		for k := range c.diags {
			delete(c.diags, k)
			break
		}
	}
	c.diagGen++
	st := diagState{items: p.Diagnostics, gen: c.diagGen}
	if p.Version != nil {
		st.version, st.hasVersion = *p.Version, true
	}
	c.diags[p.URI] = st
	close(c.diagWake)
	c.diagWake = make(chan struct{})
}

// Diagnostics returns the latest diagnostics the server published for uri and
// a generation that grows with every publish (0 when none was published).
func (c *Client) Diagnostics(uri string) ([]Diagnostic, uint64) {
	c.diagMu.Lock()
	defer c.diagMu.Unlock()
	st := c.diags[uri]
	return st.items, st.gen
}

// WaitDiagnostics waits until diagnostics for uri newer than generation after
// exist and, when the server tags them with a version, belong to minVersion or
// later. It returns false when ctx ends or the client closes first.
func (c *Client) WaitDiagnostics(ctx context.Context, uri string, after uint64, minVersion int) ([]Diagnostic, bool) {
	for {
		c.diagMu.Lock()
		st := c.diags[uri]
		wake := c.diagWake
		c.diagMu.Unlock()
		// A late publish for an older version must not pass for the current text.
		if st.gen > after && (!st.hasVersion || st.version >= minVersion) {
			return st.items, true
		}
		select {
		case <-wake:
		case <-ctx.Done():
			return nil, false
		case <-c.done:
			return nil, false
		}
	}
}

// drainPending sends a synthetic error response to every pending Call waiter
// so that goroutines blocked in Call are unblocked when readLoop exits.
func (c *Client) drainPending() {
	c.mu.Lock()
	defer c.mu.Unlock()

	for id, ch := range c.pending {
		// Non-blocking, matching the dispatch path: the channel is buffered(1)
		// and read once, but a duplicate-id race could have already filled it —
		// never block here while holding c.mu.
		select {
		case ch <- &Response{
			JSONRPC: "2.0",
			ID:      id,
			Error: &ResponseError{
				Code:    -32603, // InternalError
				Message: "LSP client readLoop terminated",
			},
		}:
		default:
		}
		delete(c.pending, id)
	}
}

// IsRunning returns whether the client is running.
func (c *Client) IsRunning() bool {
	c.runningMu.RLock()
	defer c.runningMu.RUnlock()
	return c.running
}

// setRunning sets the running flag under its lock.
func (c *Client) setRunning(v bool) {
	c.runningMu.Lock()
	c.running = v
	c.runningMu.Unlock()
}
