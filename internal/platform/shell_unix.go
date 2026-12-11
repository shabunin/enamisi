//go:build !windows

package platform

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// UserShell returns the user's interactive shell: $SHELL, else the one in the password database.
func UserShell() string {
	if sh := os.Getenv("SHELL"); sh != "" {
		if p, err := exec.LookPath(sh); err == nil {
			return p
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
