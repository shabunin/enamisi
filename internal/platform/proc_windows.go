//go:build windows

package platform

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"time"
)

// ShellName returns the active Windows command interpreter (`cmd.exe` or COMSPEC).
func ShellName() string {
	if comspec := os.Getenv("COMSPEC"); comspec != "" {
		return comspec
	}
	return "cmd.exe"
}

// ShellCommand builds a context-aware Windows shell command (`cmd.exe /C <script>`).
func ShellCommand(ctx context.Context, script string) *exec.Cmd {
	return exec.CommandContext(ctx, ShellName(), "/C", script)
}

// ConfigureProcessGroup sets up clean process-tree cancellation on Windows via taskkill /T /F.
func ConfigureProcessGroup(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			_ = exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)).Run()
			return cmd.Process.Kill()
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
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	_ = p.Release()
	return true
}

// StopGracefully has no Windows equivalent of SIGTERM to use; the process group is killed on cancel.
func StopGracefully(*exec.Cmd) {}

// UserShell returns the user's interactive shell.
func UserShell() string { return ShellName() }

// ShellArgv is the command line that has the command interpreter run a script.
func ShellArgv(script string) []string { return []string{ShellName(), "/C", script} }

// LowerPriority makes a process give way to the others. Not done on Windows.
func LowerPriority(int) {}
