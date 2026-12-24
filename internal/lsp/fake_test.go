package lsp

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	json "github.com/goccy/go-json"
)

const goplsInitResult = `{"capabilities":{"textDocumentSync":{"openClose":true,"change":2,"save":{}},` +
	`"hoverProvider":true,"definitionProvider":true,"referencesProvider":true,` +
	`"renameProvider":{"prepareProvider":true},"documentSymbolProvider":true}}`

func TestMain(m *testing.M) {
	if os.Getenv("FAKE_LSP") == "1" {
		runFakeServer()
		return
	}
	os.Exit(m.Run())
}

// runFakeServer is a scripted LSP server speaking over stdin/stdout. It logs
// every message it receives, one per line, to $FAKE_LSP_LOG.
func runFakeServer() {
	reader := bufio.NewReader(os.Stdin)
	var writeMu sync.Mutex
	write := func(v any) {
		data, _ := json.Marshal(v)
		writeMu.Lock()
		defer writeMu.Unlock()
		fmt.Fprintf(os.Stdout, "Content-Length: %d\r\n\r\n%s", len(data), data)
	}
	logf, _ := os.OpenFile(os.Getenv("FAKE_LSP_LOG"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)

	for {
		body, err := readMessage(reader)
		if err != nil {
			return
		}
		if logf != nil {
			_, _ = logf.Write(append(append([]byte{}, body...), '\n'))
		}
		var env envelope
		if json.Unmarshal(body, &env) != nil {
			continue
		}
		if env.Method == "" {
			continue
		}
		var params struct {
			TextDocument struct {
				URI  string `json:"uri"`
				Text string `json:"text"`
			} `json:"textDocument"`
			ContentChanges []struct {
				Text string `json:"text"`
			} `json:"contentChanges"`
		}
		_ = json.Unmarshal(env.Params, &params)

		switch env.Method {
		case "initialize":
			if d, err := time.ParseDuration(os.Getenv("FAKE_INIT_DELAY")); err == nil {
				time.Sleep(d)
			}
			write(map[string]any{"jsonrpc": "2.0", "id": "s1", "method": "window/workDoneProgress/create", "params": map[string]any{"token": "t"}})
			write(map[string]any{"jsonrpc": "2.0", "id": 42, "method": "workspace/configuration", "params": map[string]any{"items": []any{map[string]any{}, map[string]any{}}}})
			write(map[string]any{"jsonrpc": "2.0", "id": "s3", "method": "unknown/thing"})
			write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(env.ID), "result": json.RawMessage(goplsInitResult)})
			if os.Getenv("FAKE_LSP_STALL") == "1" {
				time.Sleep(time.Hour) // stop reading stdin so client writes block
			}
		case "textDocument/didOpen":
			publishFake(write, params.TextDocument.URI, params.TextDocument.Text)
		case "textDocument/didChange":
			if len(params.ContentChanges) > 0 {
				publishFake(write, params.TextDocument.URI, params.ContentChanges[0].Text)
			}
		case "textDocument/hover":
			reply(write, env.ID, `{"contents":{"kind":"markdown","value":"hover!"}}`)
		case "textDocument/rename":
			reply(write, env.ID, `{"documentChanges":[{"textDocument":{"uri":"file:///x.go","version":1},"edits":[{"range":{"start":{"line":0,"character":1},"end":{"line":0,"character":4}},"newText":"bar"}]}]}`)
		case "textDocument/definition":
			reply(write, env.ID, `[]`)
		default:
			if len(env.ID) > 0 {
				reply(write, env.ID, `null`)
			}
		}
	}
}

func reply(write func(any), id json.RawMessage, result string) {
	write(map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id), "result": json.RawMessage(result)})
}

func publishFake(write func(any), uri, text string) {
	write(map[string]any{"jsonrpc": "2.0", "method": "textDocument/publishDiagnostics", "params": map[string]any{
		"uri": uri,
		"diagnostics": []any{map[string]any{
			"range":    map[string]any{"start": map[string]int{"line": 0, "character": 0}, "end": map[string]int{"line": 0, "character": 1}},
			"severity": 1,
			"message":  fmt.Sprintf("len=%d", len(text)),
		}},
	}})
}

// fakeServerCmd returns a command that runs the fake server in this test binary.
func fakeServerCmd(t *testing.T) (*exec.Cmd, string) {
	t.Helper()
	logPath := filepath.Join(t.TempDir(), "fake.log")
	t.Setenv("FAKE_LSP", "1")
	t.Setenv("FAKE_LSP_LOG", logPath)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exec.Command(exe), logPath
}

func newFakeClient(t *testing.T) (*Client, string) {
	t.Helper()
	cmd, logPath := fakeServerCmd(t)
	c, err := NewClient(cmd)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, logPath
}

// fakeLog returns the logged messages that contain substr.
func fakeLog(t *testing.T, logPath, substr string) []string {
	t.Helper()
	data, _ := os.ReadFile(logPath)
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if line != "" && strings.Contains(line, substr) {
			out = append(out, line)
		}
	}
	return out
}

// waitLog polls until at least n logged messages contain substr.
func waitLog(t *testing.T, logPath, substr string, n int) []string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		got := fakeLog(t, logPath, substr)
		if len(got) >= n || time.Now().After(deadline) {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
}
