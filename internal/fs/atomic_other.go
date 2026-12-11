//go:build !unix

package fs

import "os"

func mustWriteInPlace(os.FileInfo) bool { return false }

func processUmask() os.FileMode { return 0 }
