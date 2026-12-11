//go:build !windows

package platform

import (
	"context"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// ShellName returns the active OS shell executable used for running commands.
func ShellName() string {
	if _, err := os.Stat("/bin/sh"); err == nil {
		return "/bin/sh"
	}
	if sh := os.Getenv("SHELL"); sh != "" {
		return sh
	}
	return "sh"
}

// ShellCommand builds a context-aware OS shell command (`/bin/sh -c <script>`).
func ShellCommand(ctx context.Context, script string) *exec.Cmd {
	return exec.CommandContext(ctx, ShellName(), "-c", script)
}

// ConfigureProcessGroup isolates the subprocess in its own POSIX process group
// so timeouts cleanly kill the entire process tree without leaving orphans.
func ConfigureProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
}
