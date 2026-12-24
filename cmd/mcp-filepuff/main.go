// Package main is the entry point for the MCP file operations server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/lukaszraczylo/mcp-filepuff/internal/config"
	"github.com/lukaszraczylo/mcp-filepuff/internal/server"
	telemetry "github.com/lukaszraczylo/oss-telemetry"
)

// Set by goreleaser via -X flags.
var (
	version = "dev"
	commit  = "none"
	date    = "unknown"
)

func main() {
	// Parse command line flags
	var (
		workspaceRoot = flag.String("workspace", "", "Workspace root directory (default: current directory)")
		logLevel      = flag.String("log-level", "info", "Log level (debug, info, warn, error)")
		logFile       = flag.String("log-file", "", "Log file path (default: stderr)")
		showVersion   = flag.Bool("version", false, "Print version, commit and build date, then exit")
	)
	flag.Parse()

	if *showVersion {
		fmt.Printf("mcp-filepuff %s (commit %s, built %s)\n", version, commit, date)
		return
	}

	telemetry.Send("mcp-filepuff", version)

	// Set up logging
	logger := setupLogger(*logLevel, *logFile)

	// Load configuration
	cfg, err := config.Load(*workspaceRoot)
	if err != nil {
		logger.Error("failed to load configuration", "error", err)
		os.Exit(1)
	}

	logger.Info("configuration loaded",
		"workspace_root", cfg.WorkspaceRoot,
		"lsp_enabled", cfg.EnableLSP,
	)

	// Create and run server
	srv, err := server.New(cfg, logger, server.WithVersion(version))
	if err != nil {
		logger.Error("failed to create server", "error", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := srv.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		stop()
		logger.Error("server error", "error", err)
		os.Exit(1)
	}
}

// levelFromName maps a -log-level value to a slog level. ok is false for unknown names.
func levelFromName(name string) (level slog.Level, ok bool) {
	switch name {
	case "debug":
		return slog.LevelDebug, true
	case "info":
		return slog.LevelInfo, true
	case "warn":
		return slog.LevelWarn, true
	case "error":
		return slog.LevelError, true
	default:
		return slog.LevelInfo, false
	}
}

func setupLogger(level string, logFile string) *slog.Logger {
	logLevel, levelKnown := levelFromName(level)

	opts := &slog.HandlerOptions{
		Level: logLevel,
	}

	var handler slog.Handler
	var logFileErr error
	if logFile != "" {
		f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			logFileErr = err
			// Fallback to stderr
			handler = slog.NewJSONHandler(os.Stderr, opts)
		} else {
			handler = slog.NewJSONHandler(f, opts)
		}
	} else {
		// Use stderr for MCP servers (stdout is for protocol messages)
		handler = slog.NewJSONHandler(os.Stderr, opts)
	}

	logger := slog.New(handler)

	// Warn if log file couldn't be opened
	if logFileErr != nil {
		logger.Warn("failed to open log file, using stderr",
			"file", logFile,
			"error", logFileErr,
		)
	}

	if !levelKnown {
		logger.Warn("unknown log level, using info", "level", level)
	}

	return logger
}
