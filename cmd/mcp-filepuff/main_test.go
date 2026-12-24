package main

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetupLoggerLevels(t *testing.T) {
	cases := []struct {
		name     string
		level    string
		want     slog.Level
		wantWarn bool
	}{
		{"debug", "debug", slog.LevelDebug, false},
		{"info", "info", slog.LevelInfo, false},
		{"warn", "warn", slog.LevelWarn, false},
		{"error", "error", slog.LevelError, false},
		{"unknown falls back to info with warning", "verbose", slog.LevelInfo, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			logPath := filepath.Join(t.TempDir(), "log.json")
			logger := setupLogger(c.level, logPath)
			if !logger.Enabled(t.Context(), c.want) {
				t.Errorf("level %v not enabled", c.want)
			}
			if c.want > slog.LevelDebug && logger.Enabled(t.Context(), c.want-1) {
				t.Errorf("level below %v unexpectedly enabled", c.want)
			}
			data, err := os.ReadFile(logPath)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if got := strings.Contains(string(data), "unknown log level"); got != c.wantWarn {
				t.Errorf("warning present = %v, want %v (log %q)", got, c.wantWarn, data)
			}
		})
	}
}
