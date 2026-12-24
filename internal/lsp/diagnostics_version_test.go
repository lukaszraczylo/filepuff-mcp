package lsp

import (
	"context"
	"testing"
	"time"
)

func newDiagClient() *Client {
	return &Client{
		diags:    make(map[string]diagState),
		diagWake: make(chan struct{}),
		done:     make(chan struct{}),
	}
}

func intPtr(v int) *int { return &v }

func TestWaitDiagnosticsSkipsStaleVersion(t *testing.T) {
	const uri = "file:///w/main.go"
	tests := []struct {
		name       string
		publishes  []PublishDiagnosticsParams
		minVersion int
		wantItems  int
		wantFresh  bool
	}{
		{
			name: "late publish for older version is ignored",
			publishes: []PublishDiagnosticsParams{
				{URI: uri, Version: intPtr(1)},
				{URI: uri, Version: intPtr(2), Diagnostics: []Diagnostic{{Message: "type error"}}},
			},
			minVersion: 2,
			wantItems:  1,
			wantFresh:  true,
		},
		{
			name:       "unversioned publish is accepted",
			publishes:  []PublishDiagnosticsParams{{URI: uri, Diagnostics: []Diagnostic{{Message: "x"}}}},
			minVersion: 2,
			wantItems:  1,
			wantFresh:  true,
		},
		{
			name:       "only stale publishes times out",
			publishes:  []PublishDiagnosticsParams{{URI: uri, Version: intPtr(1)}},
			minVersion: 2,
			wantFresh:  false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newDiagClient()
			go func() {
				for _, p := range tt.publishes {
					time.Sleep(10 * time.Millisecond)
					c.storeDiagnostics(p)
				}
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			items, fresh := c.WaitDiagnostics(ctx, uri, 0, tt.minVersion)
			if fresh != tt.wantFresh || len(items) != tt.wantItems {
				t.Fatalf("fresh=%v items=%d, want fresh=%v items=%d", fresh, len(items), tt.wantFresh, tt.wantItems)
			}
		})
	}
}
