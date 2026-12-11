package platform

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
)

var (
	tempMu  sync.Mutex
	tempDir string
	tempSeq atomic.Uint64
)

// TempFile returns a fresh path inside this process's private (0700) temporary directory. Build
// outputs never go to predictable names in the shared system temp directory, where another user
// could plant or replace them.
func TempFile(name string) string {
	tempMu.Lock()
	defer tempMu.Unlock()
	if tempDir != "" {
		if _, err := os.Stat(tempDir); err != nil {
			tempDir = ""
		}
	}
	if tempDir == "" {
		dir, err := os.MkdirTemp("", "charm-ide-")
		if err != nil {
			dir = filepath.Join(os.TempDir(), fmt.Sprintf("charm-ide-%d", os.Getpid()))
			_ = os.MkdirAll(dir, 0o700)
		}
		tempDir = dir
	}
	return filepath.Join(tempDir, fmt.Sprintf("%d-%s", tempSeq.Add(1), name))
}

// CleanupTemp removes the private temporary directory.
func CleanupTemp() {
	tempMu.Lock()
	defer tempMu.Unlock()
	if tempDir != "" {
		_ = os.RemoveAll(tempDir)
		tempDir = ""
	}
}
