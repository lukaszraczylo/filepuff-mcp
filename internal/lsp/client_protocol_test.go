package lsp

import (
	"bufio"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	json "github.com/goccy/go-json"
)

func TestInitializeResultDecode(t *testing.T) {
	tests := []struct {
		name       string
		raw        string
		wantChange int
		wantHover  bool
		wantRename bool
	}{
		{"gopls object sync", goplsInitResult, 2, true, true},
		{"integer sync", `{"capabilities":{"textDocumentSync":1,"hoverProvider":false}}`, 1, false, false},
		{"provider options objects", `{"capabilities":{"hoverProvider":{"workDoneProgress":true},"renameProvider":{}}}`, 0, true, true},
		{"null sync", `{"capabilities":{"textDocumentSync":null}}`, 0, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var res InitializeResult
			if err := json.Unmarshal([]byte(tt.raw), &res); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if got := res.Capabilities.TextDocumentSync.Change; got != tt.wantChange {
				t.Errorf("change = %d, want %d", got, tt.wantChange)
			}
			if bool(res.Capabilities.HoverProvider) != tt.wantHover {
				t.Errorf("hover = %v, want %v", res.Capabilities.HoverProvider, tt.wantHover)
			}
			if bool(res.Capabilities.RenameProvider) != tt.wantRename {
				t.Errorf("rename = %v, want %v", res.Capabilities.RenameProvider, tt.wantRename)
			}
		})
	}
}

func TestHoverContentsShapes(t *testing.T) {
	tests := []struct{ name, raw, want string }{
		{"markup", `{"contents":{"kind":"markdown","value":"a"}}`, "a"},
		{"string", `{"contents":"b"}`, "b"},
		{"marked string", `{"contents":{"language":"go","value":"c"}}`, "c"},
		{"array", `{"contents":["d",{"language":"go","value":"e"}]}`, "d\n\ne"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var h HoverResult
			if err := json.Unmarshal([]byte(tt.raw), &h); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if h.Contents.Value != tt.want {
				t.Errorf("value = %q, want %q", h.Contents.Value, tt.want)
			}
		})
	}
}

func TestClientRepliesToServerRequests(t *testing.T) {
	c, logPath := newFakeClient(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.Call(ctx, "initialize", struct{}{}); err != nil {
		t.Fatalf("initialize: %v", err)
	}

	tests := []struct{ name, id, want string }{
		{"progress create, string id", `"id":"s1"`, `"result":null`},
		{"configuration, one null per item", `"id":42`, `"result":[null,null]`},
		{"unknown method", `"id":"s3"`, `"code":-32601`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			deadline := time.Now().Add(3 * time.Second)
			for {
				var found bool
				for _, line := range fakeLog(t, logPath, tt.id) {
					if !strings.Contains(line, `"method"`) && strings.Contains(line, tt.want) {
						found = true
					}
				}
				if found {
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("no reply with %s for %s; log: %v", tt.want, tt.id, fakeLog(t, logPath, ""))
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

func TestClientConcurrentWritesStayFramed(t *testing.T) {
	c, _ := newFakeClient(t)
	big := strings.Repeat("x", 200_000)

	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, err := c.Call(ctx, "custom/echo", map[string]string{"data": big})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("call failed, framing likely corrupted: %v", err)
		}
	}
}

func TestReadMessage(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{"canonical", "Content-Length: 2\r\n\r\n{}", "{}", false},
		{"lowercase header", "content-length: 2\r\n\r\n{}", "{}", false},
		{"extra header", "Content-Type: x\r\nContent-Length: 2\r\n\r\n{}", "{}", false},
		{"bad length", "Content-Length: abc\r\n\r\n{}", "", true},
		{"negative length", "Content-Length: -5\r\n\r\n", "", true},
		{"over cap", "Content-Length: 99999999999\r\n\r\n", "", true},
		{"missing length", "Foo: bar\r\n\r\n{}", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := readMessage(bufio.NewReader(strings.NewReader(tt.in)))
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if string(got) != tt.want {
				t.Errorf("body = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCloseDoesNotPanicWithNotifications(t *testing.T) {
	c, _ := newFakeClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.Call(ctx, "initialize", struct{}{}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		_ = c.Notify("textDocument/didOpen", map[string]any{"textDocument": map[string]string{"uri": "file:///a.go", "text": "x"}})
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	// A late dispatch after Close must not panic on a closed channel.
	c.handleNotification(&Notification{Method: "late"})
}

func TestUTF16Columns(t *testing.T) {
	line := "x := \"héllo😀\"; y"
	tests := []struct {
		name     string
		byteCol  int
		utf16Col int
	}{
		{"start", 1, 1},
		{"ascii", 5, 5},
		{"after é (2 bytes)", 11, 10},
		{"after emoji (4 bytes, 2 units)", 19, 16},
		{"past end", 40, 40 - (len(line) - 17)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ByteColToUTF16(line, tt.byteCol); got != tt.utf16Col {
				t.Errorf("ByteColToUTF16 = %d, want %d", got, tt.utf16Col)
			}
			if tt.byteCol <= len(line)+1 {
				if got := UTF16ToByteCol(line, tt.utf16Col); got != tt.byteCol {
					t.Errorf("UTF16ToByteCol = %d, want %d", got, tt.byteCol)
				}
			}
		})
	}
}
