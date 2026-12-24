//go:build unix

package edit

import (
	"fmt"
	"os"
	"syscall"
)

// chownLike copies the owner of info onto name. Failure is ignored: only root can
// give a file to another owner, and the edit still succeeds without it.
func chownLike(name string, info os.FileInfo) {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		_ = os.Chown(name, int(st.Uid), int(st.Gid))
	}
}

// fileIdentity returns a device and inode key that names the file independent of its path.
func fileIdentity(info os.FileInfo) (string, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", false
	}
	return fmt.Sprintf("dev:%d/ino:%d", st.Dev, st.Ino), true
}

// linkCount returns the number of hard links to the file.
func linkCount(info os.FileInfo) uint64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(st.Nlink)
	}
	return 1
}
