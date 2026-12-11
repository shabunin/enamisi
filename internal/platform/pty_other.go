//go:build !linux

package platform

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// PTYSupported reports whether this platform can run programs on a pseudo-terminal.
const PTYSupported = false

var errNoPTY = errors.New("the built-in terminal works only on Linux so far")

// OpenPTY is only implemented on Linux, like the functions below.
func OpenPTY() (master, slave *os.File, err error) { return nil, nil, errNoPTY }

// SetPTYSize is only implemented on Linux.
func SetPTYSize(*os.File, int, int) error { return errNoPTY }

// StartOnPTY is only implemented on Linux.
func StartOnPTY(*exec.Cmd, *os.File) error { return errNoPTY }

// PTYForeground is only implemented on Linux.
func PTYForeground(*os.File) int { return 0 }

// PTYRaw is only implemented on Linux.
func PTYRaw(*os.File) bool { return false }

// SignalGroup is only implemented on Linux.
func SignalGroup(int, syscall.Signal) {}

// ProcessName is only implemented on Linux.
func ProcessName(int) string { return "" }
