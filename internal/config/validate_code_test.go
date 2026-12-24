package config

import (
	stderrors "errors"
	"os"
	"path/filepath"
	"testing"

	ferrors "github.com/lukaszraczylo/mcp-filepuff/pkg/errors"
)

func TestLoadRejectsInvalidConfigWithCode(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T) string
	}{
		{
			name: "missing workspace root",
			setup: func(t *testing.T) string {
				return filepath.Join(t.TempDir(), "does-not-exist")
			},
		},
		{
			name: "workspace root is a file",
			setup: func(t *testing.T) string {
				p := filepath.Join(t.TempDir(), "file")
				if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
				return p
			},
		},
		{
			name: "negative max_file_size in config file",
			setup: func(t *testing.T) string {
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, ".mcp-filepuff.json"), []byte(`{"max_file_size": -1}`), 0o644); err != nil {
					t.Fatal(err)
				}
				return dir
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(tt.setup(t))
			if err == nil {
				t.Fatal("Load succeeded, want an error")
			}
			var se *ferrors.StructuredError
			if !stderrors.As(err, &se) || se.Code != ferrors.ErrInvalidConfig {
				t.Fatalf("Load error = %v, want code %d", err, ferrors.ErrInvalidConfig)
			}
		})
	}
}

func TestLoadAcceptsValidWorkspace(t *testing.T) {
	if _, err := Load(t.TempDir()); err != nil {
		t.Fatalf("Load: %v", err)
	}
}
