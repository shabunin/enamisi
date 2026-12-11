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
