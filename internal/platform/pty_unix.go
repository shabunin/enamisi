//go:build linux || darwin

package platform

import (
	"os"
	"os/exec"
	"syscall"
	"time"
	"unsafe"
)

// PTYSupported reports whether this system can run programs on a pseudo-terminal.
func PTYSupported() bool { return true }

// PTY is a pseudo-terminal.
type PTY struct {
	master *os.File
	slave  *os.File // the end of the programs, until Release
}

// ioctl uses SyscallConn because Fd would put the file in blocking mode.
func (p *PTY) ioctl(req uintptr, arg unsafe.Pointer) error {
	c, err := p.master.SyscallConn()
	if err != nil {
		return err
	}
	var errno syscall.Errno
	if err := c.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg))
	}); err != nil {
		return err
	}
	if errno != 0 {
		return errno
	}
	return nil
}

// Path is the name of the terminal's device, for who starts a program on it by itself.
func (p *PTY) Path() string { return p.slave.Name() }

// Read reads what programs have written. It ends once every program has closed the terminal, or
// when it is closed here.
func (p *PTY) Read(b []byte) (int, error) { return p.master.Read(b) }

// Write types something in.
func (p *PTY) Write(b []byte) (int, error) { return p.master.Write(b) }

// Resize tells the programs on the terminal its size.
func (p *PTY) Resize(cols, rows int) error {
	size := struct{ rows, cols, x, y uint16 }{uint16(rows), uint16(cols), 0, 0}
	return p.ioctl(syscall.TIOCSWINSZ, unsafe.Pointer(&size))
}

// Start starts a program in a session of its own on the terminal.
func (p *PTY) Start(cmd *exec.Cmd) error {
	cmd.Stdin, cmd.Stdout, cmd.Stderr = p.slave, p.slave, p.slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	return cmd.Start()
}

// Release says that the editor starts no more programs on the terminal: reading ends once those
// that run have closed it.
func (p *PTY) Release() { p.slave.Close() }

// Drain waits until what programs have written has been read, when none of those that matter is
// left: done is closed when reading has ended. A background program may hold the terminal open
// forever.
func (p *PTY) Drain(done <-chan struct{}) {
	select {
	case <-done:
	case <-time.After(300 * time.Millisecond):
	}
}

// Close ends the terminal. A read that waits ends too.
func (p *PTY) Close() error {
	p.slave.Close()
	return p.master.Close()
}

// Foreground returns the process group that reads from the terminal, or 0.
func (p *PTY) Foreground() int {
	var pgid int32
	if p.ioctl(syscall.TIOCGPGRP, unsafe.Pointer(&pgid)) != nil {
		return 0
	}
	return int(pgid)
}

// Raw reports whether the program on the terminal reads single keys rather than whole lines.
func (p *PTY) Raw() bool {
	var t syscall.Termios
	return p.ioctl(ioctlGetTermios, unsafe.Pointer(&t)) == nil && t.Lflag&syscall.ICANON == 0
}

// Interrupt asks the program in the foreground to stop, or with force tells it to. It returns false
// where that is up to the key, Ctrl+C.
func (p *PTY) Interrupt(force, _ bool) bool {
	sig := syscall.SIGINT
	if force {
		sig = syscall.SIGTERM
	}
	signalGroup(p.Foreground(), sig)
	return true
}

// HangUp tells the program that was started on the terminal, and the one in the foreground, that it
// is gone. It returns what ends them for good, for when they go on.
func (p *PTY) HangUp(pid int, _ bool) (stop func()) {
	groups := []int{pid}
	if fg := p.Foreground(); fg != pid {
		groups = append(groups, fg)
	}
	for _, pgid := range groups {
		signalGroup(pgid, syscall.SIGHUP)
	}
	return func() {
		for _, pgid := range groups {
			signalGroup(pgid, syscall.SIGKILL)
		}
	}
}

// signalGroup sends a signal to every process in a process group.
func signalGroup(pgid int, sig syscall.Signal) {
	if pgid > 1 {
		_ = syscall.Kill(-pgid, sig)
	}
}
