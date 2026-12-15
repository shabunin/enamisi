//go:build !windows

package platform

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// UserShell returns the user's interactive shell: $SHELL, else the one in the password database, which
// macOS keeps in its directory service.
func UserShell() string {
	if sh := os.Getenv("SHELL"); sh != "" {
		if p, err := exec.LookPath(sh); err == nil {
			return p
		}
	}
	if runtime.GOOS == "darwin" {
		if sh := directoryShell(); sh != "" {
			return sh
		}
	}
	if data, err := os.ReadFile("/etc/passwd"); err == nil {
		uid := strconv.Itoa(os.Getuid())
		for _, ln := range strings.Split(string(data), "\n") {
			f := strings.Split(ln, ":")
			if len(f) == 7 && f[2] == uid {
				if p, err := exec.LookPath(f[6]); err == nil {
					return p
				}
			}
		}
	}
	return ShellName()
}

// directoryShell asks the directory service of macOS for the user's shell.
func directoryShell() string {
	u, err := user.Current()
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/dscl", ".", "-read", "/Users/"+u.Username, "UserShell").Output()
	if err != nil {
		return ""
	}
	_, sh, _ := strings.Cut(string(out), "UserShell:")
	if p, err := exec.LookPath(strings.TrimSpace(sh)); err == nil {
		return p
	}
	return ""
}
