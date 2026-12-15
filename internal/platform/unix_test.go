//go:build linux || darwin

package platform

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestProcessName(t *testing.T) {
	// The system keeps only the beginning of a long name.
	if got := ProcessName(os.Getpid()); got == "" || !strings.HasPrefix(filepath.Base(os.Args[0]), got) {
		t.Errorf("this is %q, not %q", os.Args[0], got)
	}
	if got := ProcessName(-1); got != "" {
		t.Errorf("no program is called %q", got)
	}
}

func TestUserShell(t *testing.T) {
	t.Setenv("SHELL", "")
	if _, err := exec.LookPath(UserShell()); err != nil {
		t.Error(err)
	}
}
