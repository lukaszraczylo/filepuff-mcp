package edit

import (
	stderrors "errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	xxhash "github.com/cespare/xxhash/v2"
	"github.com/lukaszraczylo/mcp-filepuff/pkg/errors"
)

const (
	binaryProbeBytes = 8000
	minHashLen       = 8
	configFileName   = ".mcp-filepuff.json"
	gitDirName       = ".git"
	newDirPerm       = 0o755
	newFilePerm      = 0o644
	preservedBits    = os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky
)

// fileLock is a per-path mutex with a reference count so idle entries are deleted.
type fileLock struct {
	refs int
	mu   sync.Mutex
}

// lockKey names the file by device and inode when it exists, so case variants and
// hard links share one lock. A file that does not exist yet falls back to its path.
func lockKey(target string) string {
	if info, err := os.Stat(target); err == nil {
		if id, ok := fileIdentity(info); ok {
			return id
		}
	}
	return target
}

// lockFile serialises edits per file key and returns the unlock function.
func (e *Engine) lockFile(key string) func() {
	e.locksMu.Lock()
	fl := e.locks[key]
	if fl == nil {
		fl = &fileLock{}
		e.locks[key] = fl
	}
	fl.refs++
	e.locksMu.Unlock()

	fl.mu.Lock()
	return func() {
		fl.mu.Unlock()
		e.locksMu.Lock()
		fl.refs--
		if fl.refs == 0 {
			delete(e.locks, key)
		}
		e.locksMu.Unlock()
	}
}

// resolveTarget returns the absolute path with symlinks resolved. Missing trailing
// components are kept, so it also works for files that do not exist yet.
func resolveTarget(p string) (string, error) {
	if p == "" {
		return "", nil
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	cur, rest := abs, ""
	for {
		r, err := filepath.EvalSymlinks(cur)
		if err == nil {
			return filepath.Join(r, rest), nil
		}
		if !stderrors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

// isProtectedPath reports whether writes to p are denied: anything under a .git
// directory, and the workspace config file. Names compare case-insensitively
// because the filesystem may fold case, and existing files are matched by identity.
func isProtectedPath(p string) bool {
	if strings.EqualFold(filepath.Base(p), configFileName) {
		return true
	}
	for _, part := range strings.Split(filepath.ToSlash(filepath.Clean(p)), "/") {
		if strings.EqualFold(part, gitDirName) {
			return true
		}
	}
	return protectedOnDisk(p)
}

// protectedOnDisk reports whether p, or an existing ancestor of p, is the same
// file as a sibling .git entry, or p is the same file as a sibling config file.
// It catches aliases that differ from the real name only by case or encoding.
func protectedOnDisk(p string) bool {
	cur := filepath.Clean(p)
	for first := true; ; first = false {
		parent := filepath.Dir(cur)
		if parent == cur {
			return false
		}
		if info, err := os.Stat(cur); err == nil {
			if sameAsSibling(info, parent, gitDirName) || (first && sameAsSibling(info, parent, configFileName)) {
				return true
			}
		}
		cur = parent
	}
}

func sameAsSibling(info os.FileInfo, dir, name string) bool {
	sib, err := os.Stat(filepath.Join(dir, name))
	return err == nil && os.SameFile(info, sib)
}

func contentEtag(content []byte) string {
	return fmt.Sprintf("%016x", xxhash.Sum64(content))
}

// checkExpectedHash compares the etag returned by file_read with the current content.
func checkExpectedHash(expected string, content []byte) error {
	expected = strings.TrimSpace(expected)
	if expected == "" {
		return nil
	}
	if len(expected) < minHashLen {
		return errors.NewInvalidEditError(fmt.Sprintf("expected_hash must have at least %d hex characters", minHashLen))
	}
	if !strings.HasPrefix(contentEtag(content), strings.ToLower(expected)) {
		return errors.New(errors.ErrEditFailed, "file changed on disk: expected_hash does not match current content").
			WithRemediation("Re-read the file with file_read and retry the edit")
	}
	return nil
}

func looksBinary(content []byte) bool {
	probe := content
	if len(probe) > binaryProbeBytes {
		probe = probe[:binaryProbeBytes]
	}
	for _, b := range probe {
		if b == 0 {
			return true
		}
	}
	return false
}

// readForEdit stats and reads target, enforcing the regular-file, size and binary guards.
func readForEdit(file, target string, maxSize int64) ([]byte, os.FileInfo, error) {
	info, err := os.Stat(target)
	if err != nil {
		if stderrors.Is(err, fs.ErrNotExist) {
			return nil, nil, errors.NewFileNotFoundError(file)
		}
		return nil, nil, errors.NewFileNotReadableError(file, err)
	}
	if !info.Mode().IsRegular() {
		return nil, nil, errors.NewInvalidEditError("target is not a regular file")
	}
	if maxSize > 0 && info.Size() > maxSize {
		return nil, nil, errors.NewFileTooLarge(file, info.Size(), maxSize)
	}
	content, err := os.ReadFile(target)
	if err != nil {
		return nil, nil, errors.NewFileNotReadableError(file, err)
	}
	if looksBinary(content) {
		return nil, nil, errors.NewInvalidEditError("file appears to be binary and cannot be edited")
	}
	return content, info, nil
}

// describeWriteError maps common errno values to distinct messages.
func describeWriteError(err error) error {
	switch {
	case stderrors.Is(err, syscall.ENOSPC):
		return fmt.Errorf("no space left on device: %w", err)
	case stderrors.Is(err, syscall.EROFS):
		return fmt.Errorf("read-only file system: %w", err)
	case stderrors.Is(err, syscall.EACCES), stderrors.Is(err, fs.ErrPermission):
		return fmt.Errorf("permission denied: %w", err)
	default:
		return err
	}
}

func (e *Engine) checkWritable(file, target string) error {
	if isProtectedPath(file) || isProtectedPath(target) {
		return errors.New(errors.ErrPathNotAllowed, "writes to .git and .mcp-filepuff.json are not allowed").
			WithContext("path", file)
	}
	if e.pathAllowed != nil && !e.pathAllowed(target) {
		return errors.New(errors.ErrPathNotAllowed, "path is outside the workspace root").
			WithContext("path", file)
	}
	return nil
}

// writeAtomic replaces target with content through a temp file in the same
// directory and a rename. It aborts when the file changed since before was taken.
func (e *Engine) writeAtomic(file, target string, content []byte, before os.FileInfo) error {
	if err := e.checkWritable(file, target); err != nil {
		return err
	}
	now, err := os.Stat(target)
	if err != nil {
		return describeWriteError(err)
	}
	if !os.SameFile(before, now) || before.Size() != now.Size() || !before.ModTime().Equal(now.ModTime()) {
		return errors.New(errors.ErrEditFailed, "file changed on disk since it was read").
			WithRemediation("Re-read the file and retry the edit")
	}

	if linkCount(now) > 1 {
		return writeInPlace(target, content, before)
	}
	tmp, err := os.CreateTemp(filepath.Dir(target), ".filepuff-*.tmp")
	if err != nil {
		if stderrors.Is(err, fs.ErrPermission) || stderrors.Is(err, syscall.EROFS) {
			return writeInPlace(target, content, before)
		}
		return describeWriteError(err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) } // temp may already be gone; nothing to report
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close() // write error is the one reported
		cleanup()
		return describeWriteError(err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close() // sync error is the one reported
		cleanup()
		return describeWriteError(err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return describeWriteError(err)
	}
	chownLike(tmpName, now)
	if err := os.Chmod(tmpName, now.Mode()&preservedBits); err != nil {
		cleanup()
		return describeWriteError(err)
	}
	// Re-stat right before the rename to narrow the stale window.
	if again, err := os.Stat(target); err != nil || !os.SameFile(before, again) ||
		again.Size() != before.Size() || !again.ModTime().Equal(before.ModTime()) {
		cleanup()
		return errors.New(errors.ErrEditFailed, "file changed on disk since it was read").
			WithRemediation("Re-read the file and retry the edit")
	}
	if err := os.Rename(tmpName, target); err != nil {
		cleanup()
		return describeWriteError(err)
	}
	return nil
}

// writeInPlace truncates and rewrites target. It keeps hard links and works where
// the directory is read-only but the file is writable.
func writeInPlace(target string, content []byte, before os.FileInfo) error {
	if again, err := os.Stat(target); err != nil || !os.SameFile(before, again) ||
		again.Size() != before.Size() || !again.ModTime().Equal(before.ModTime()) {
		return errors.New(errors.ErrEditFailed, "file changed on disk since it was read").
			WithRemediation("Re-read the file and retry the edit")
	}
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return describeWriteError(err)
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close() // write error is the one reported
		return describeWriteError(err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close() // sync error is the one reported
		return describeWriteError(err)
	}
	if err := f.Close(); err != nil {
		return describeWriteError(err)
	}
	return nil
}

// createNew writes a new file that must not exist yet.
func (e *Engine) createNew(file, target string, content []byte) error {
	if err := e.checkWritable(file, target); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(target), newDirPerm); err != nil {
		return describeWriteError(err)
	}
	f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, newFilePerm)
	if err != nil {
		return describeWriteError(err)
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close() // write error is the one reported
		_ = os.Remove(target)
		return describeWriteError(err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close() // sync error is the one reported
		_ = os.Remove(target)
		return describeWriteError(err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(target)
		return describeWriteError(err)
	}
	return nil
}
