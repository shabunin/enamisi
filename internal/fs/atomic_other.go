//go:build !unix

package fs

import (
	"errors"
	"os"
)

func mustWriteInPlace(os.FileInfo) bool { return false }

func preserveGroup(*os.File, os.FileInfo) bool { return true }

func canFallbackInPlace(err error) bool { return errors.Is(err, os.ErrPermission) }

func processUmask() os.FileMode { return 0 }
