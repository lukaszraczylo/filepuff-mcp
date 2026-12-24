//go:build unix

package edit

import (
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
