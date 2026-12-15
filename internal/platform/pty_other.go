//go:build !linux && !darwin && !windows

package platform

import (
	"errors"
	"os/exec"
)

// PTYSupported reports whether this system can run programs on a pseudo-terminal.
func PTYSupported() bool { return false }

var errNoPTY = errors.New("the built-in terminal works only on Linux, macOS and Windows so far")

// PTY is a pseudo-terminal. There is none on this system yet, and none of its methods is called.
type PTY struct{}

// OpenPTY is only implemented on Linux, macOS and Windows, as what follows is.
func OpenPTY(cols, rows int) (*PTY, error) { return nil, errNoPTY }

// Path is the name of the terminal's device.
func (*PTY) Path() string { return "" }

// Read reads what programs have written.
func (*PTY) Read([]byte) (int, error) { return 0, errNoPTY }

// Write types something in.
func (*PTY) Write([]byte) (int, error) { return 0, errNoPTY }

// Resize tells the programs on the terminal its size.
func (*PTY) Resize(cols, rows int) error { return errNoPTY }

// Start starts a program on the terminal.
func (*PTY) Start(*exec.Cmd) error { return errNoPTY }

// Release says that the editor starts no more programs on the terminal.
func (*PTY) Release() {}

// Drain waits until what programs have written has been read.
func (*PTY) Drain(<-chan struct{}) {}

// Close ends the terminal.
func (*PTY) Close() error { return errNoPTY }

// Foreground returns the process group that reads from the terminal, or 0.
func (*PTY) Foreground() int { return 0 }

// Raw reports whether the program on the terminal reads single keys.
func (*PTY) Raw() bool { return false }

// Interrupt asks the program in the foreground to stop.
func (*PTY) Interrupt(force, shell bool) bool { return false }

// HangUp tells the programs on the terminal that it is gone.
func (*PTY) HangUp(int, bool) (stop func()) { return func() {} }

// ProcessName returns the name of a running program, or "".
func ProcessName(int) string { return "" }
