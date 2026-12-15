//go:build !windows

package platform

import (
	"context"
	"os"
	"os/exec"
	"strconv"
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

// ShellArgv is the command line that has a shell run a script. Command makes it run.
func ShellArgv(shell, script string) []string { return []string{shell, "-c", script} }

// Command is exec.CommandContext for a command line.
func Command(ctx context.Context, argv []string) *exec.Cmd {
	return exec.CommandContext(ctx, argv[0], argv[1:]...)
}

// KillTree ends a program, and what is in its process group if it has one of its own.
func KillTree(pid int) {
	if pid > 1 { // these stand for more than one program
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// Pause has a program that is debugged stop where it is, which its debugger then sees.
func Pause(pid int) error {
	if pid <= 1 { // these stand for more than one program
		return os.ErrProcessDone
	}
	return syscall.Kill(pid, syscall.SIGINT)
}

// StartHeld has a program wait before its first instruction, until LetGo. That is for terminals that a
// debugger cannot be given the name of, of which there are none here.
func StartHeld(*exec.Cmd) {}

// LetGo has a program run that was started held.
func LetGo(int) error { return nil }

// LowerPriority makes a process give way to the others: it is for work that can wait.
func LowerPriority(pid int) {
	_ = syscall.Setpriority(syscall.PRIO_PROCESS, pid, 10)
}

// HideConsole keeps a program that is started away from the editor's console. Only on Windows do
// programs have to be told.
func HideConsole(*exec.Cmd) {}

// ExitText says how a program ended, by its exit code.
func ExitText(code int) string { return "exit status " + strconv.Itoa(code) }
