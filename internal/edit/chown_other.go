//go:build !unix

package edit

import "os"

func chownLike(string, os.FileInfo) {}
