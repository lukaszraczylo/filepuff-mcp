// Package format runs external code formatters over edited content.
package format

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/lukaszraczylo/mcp-filepuff/pkg/protocol"
)

const (
	filePlaceholder = "{file}"
	maxStderrBytes  = 4096
	maxWarningBytes = 200
	waitDelay       = time.Second
)

// Runner formats content with the external command configured for the file's language.
type Runner struct {
	commands    map[protocol.Language][]string
	root        string
	timeout     time.Duration
	maxEditSize int64
}

// New builds a Runner. commands maps a language name to a command line, which is split on
// whitespace and never passed to a shell. root is the working directory of every run.
func New(commands map[string]string, root string, timeout time.Duration, maxEditSize int64) *Runner {
	r := &Runner{commands: make(map[protocol.Language][]string), root: root, timeout: timeout, maxEditSize: maxEditSize}
	for name, line := range commands {
		lang := protocol.ParseLanguage(name)
		if argv := strings.Fields(line); lang != protocol.LangUnknown && len(argv) > 0 {
			r.commands[lang] = argv
		}
	}
	return r
}

// Format returns content formatted for file. ran is true when a formatter produced the
// returned content. On any failure it returns the input unchanged and a warning.
func (r *Runner) Format(ctx context.Context, file string, content []byte) (out []byte, ran bool, warning string) {
	argv, ok := r.commands[protocol.DetectLanguage(file)]
	if !ok {
		return content, false, ""
	}
	abs, err := filepath.Abs(file)
	if err != nil {
		abs = file
	}
	args := make([]string, len(argv)-1)
	for i, a := range argv[1:] {
		args[i] = strings.ReplaceAll(a, filePlaceholder, abs)
	}

	// The output may exceed the edit limit when the file already did.
	limit := r.maxEditSize + int64(len(content))
	runCtx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	stdout := &capWriter{limit: limit, cancel: cancel}
	stderr := &capWriter{limit: maxStderrBytes}
	cmd := exec.CommandContext(runCtx, argv[0], args...)
	cmd.Dir = r.root
	cmd.Stdin = bytes.NewReader(content)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.WaitDelay = waitDelay

	runErr := cmd.Run()
	switch {
	case stdout.exceeded:
		return content, false, r.warn(argv[0], fmt.Sprintf("output exceeds %d bytes", limit), stderr)
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		return content, false, r.warn(argv[0], fmt.Sprintf("timed out after %s", r.timeout), stderr)
	case runErr != nil:
		return content, false, r.warn(argv[0], runErr.Error(), stderr)
	case stdout.buf.Len() == 0 && len(content) > 0:
		return content, false, r.warn(argv[0], "empty output", stderr)
	}
	return stdout.buf.Bytes(), true, ""
}

func (r *Runner) warn(name, reason string, stderr *capWriter) string {
	msg := fmt.Sprintf("formatter %s failed: %s", name, reason)
	if line := firstLine(stderr.buf.String()); line != "" {
		msg += ": " + line
	}
	return msg
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexAny(s, "\r\n"); i >= 0 {
		s = s[:i]
	}
	if len(s) > maxWarningBytes {
		s = strings.ToValidUTF8(s[:maxWarningBytes], "") + "..."
	}
	return s
}

// capWriter buffers up to limit bytes. Stderr (no cancel) drops the excess. Stdout
// (with cancel) records the overflow and kills the process.
type capWriter struct {
	cancel   context.CancelFunc
	buf      bytes.Buffer
	limit    int64
	exceeded bool
}

func (w *capWriter) Write(p []byte) (int, error) {
	if room := w.limit - int64(w.buf.Len()); int64(len(p)) > room {
		if w.cancel == nil {
			w.buf.Write(p[:max(room, 0)])
			return len(p), nil
		}
		w.exceeded = true
		w.cancel()
		return 0, errors.New("formatter output over limit")
	}
	return w.buf.Write(p)
}
