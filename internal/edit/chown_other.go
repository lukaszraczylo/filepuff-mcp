//go:build !unix

package edit

import "os"

func chownLike(string, os.FileInfo) {}

func fileIdentity(os.FileInfo) (string, bool) { return "", false }

func linkCount(os.FileInfo) uint64 { return 1 }
