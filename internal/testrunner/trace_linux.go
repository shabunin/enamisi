//go:build linux && (amd64 || arm64)

package testrunner

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

const ptraceExitKill = 0x100000 // PTRACE_O_EXITKILL

// countInstructions single-steps a program to its end.
func countInstructions(ctx context.Context, bin, dir string) (counts instructionCounts, exit string, err error) {
	runtime.LockOSThread() // only the thread that started a traced program may control it
	defer runtime.UnlockOSThread()
	counts.at = make(map[uint64]uint64)

	null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return counts, "", err
	}
	defer null.Close()
	cmd := exec.Command(bin)
	cmd.Dir = dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = null, null, null
	cmd.SysProcAttr = &syscall.SysProcAttr{Ptrace: true}
	if err := cmd.Start(); err != nil {
		return counts, "", err
	}
	pid := cmd.Process.Pid
	defer func() { _ = cmd.Process.Release() }()
	stop := context.AfterFunc(ctx, func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	defer stop()

	var ws syscall.WaitStatus
	wait := func() error {
		for {
			_, err := syscall.Wait4(pid, &ws, 0, nil)
			if err != syscall.EINTR {
				return err
			}
		}
	}
	if err := wait(); err != nil {
		return counts, "", err
	}
	_ = syscall.PtraceSetOptions(pid, ptraceExitKill)
	counts.base = loadAddress(pid, bin)

	signal := 0
	for !ws.Exited() && !ws.Signaled() {
		var regs syscall.PtraceRegs
		if err := syscall.PtraceGetRegs(pid, &regs); err == nil {
			counts.at[regs.PC()]++
		}
		if _, _, errno := syscall.RawSyscall6(syscall.SYS_PTRACE, syscall.PTRACE_SINGLESTEP, uintptr(pid), 0, uintptr(signal), 0, 0); errno != 0 && errno != syscall.ESRCH {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			_ = wait()
			return counts, "", errno
		}
		if err := wait(); err != nil {
			return counts, "", err
		}
		signal = 0
		if ws.Stopped() && ws.StopSignal() != syscall.SIGTRAP {
			signal = int(ws.StopSignal())
		}
	}
	if err := ctx.Err(); err != nil {
		return counts, "", err
	}
	if ws.Signaled() {
		return counts, ws.Signal().String(), nil
	}
	return counts, fmt.Sprintf("exit status %d", ws.ExitStatus()), nil
}

// loadAddress returns the lowest address a program's file is mapped at.
func loadAddress(pid int, bin string) uint64 {
	f, err := os.Open(fmt.Sprintf("/proc/%d/maps", pid))
	if err != nil {
		return 0
	}
	defer f.Close()
	for sc := bufio.NewScanner(f); sc.Scan(); {
		if strings.HasSuffix(sc.Text(), bin) {
			from, _, _ := strings.Cut(sc.Text(), "-")
			addr, _ := strconv.ParseUint(from, 16, 64)
			return addr
		}
	}
	return 0
}
