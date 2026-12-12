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

// ProcessAlive reports whether a process with this pid exists.
func ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

// StopGracefully makes a cancelled command receive SIGTERM, so it can clean up, before it is killed.
// Call it after ConfigureProcessGroup.
func StopGracefully(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		}
		return nil
	}
	cmd.WaitDelay = 5 * time.Second
}

// ShellArgv is the command line that has the shell run a script.
func ShellArgv(script string) []string { return []string{ShellName(), "-c", script} }

// LowerPriority makes a process give way to the others: it is for work that can wait.
func LowerPriority(pid int) {
	_ = syscall.Setpriority(syscall.PRIO_PROCESS, pid, 10)
}
