package platform

import (
	"bytes"
	"os"
	"syscall"
	"unsafe"
)

const ioctlGetTermios = syscall.TIOCGETA

// OpenPTY makes a pseudo-terminal of a size.
func OpenPTY(cols, rows int) (*PTY, error) {
	fd, err := syscall.Open("/dev/ptmx", syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: "/dev/ptmx", Err: err}
	}
	p := &PTY{master: os.NewFile(uintptr(fd), "/dev/ptmx")}
	// What grantpt, unlockpt and ptsname do.
	var name [128]byte
	if err = p.ioctl(syscall.TIOCPTYGRANT, nil); err == nil {
		err = p.ioctl(syscall.TIOCPTYUNLK, nil)
	}
	if err == nil {
		err = p.ioctl(syscall.TIOCPTYGNAME, unsafe.Pointer(&name))
	}
	if err == nil {
		path, _, _ := bytes.Cut(name[:], []byte{0})
		p.slave, err = os.OpenFile(string(path), os.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	}
	if err != nil {
		p.master.Close()
		return nil, err
	}
	_ = p.Resize(cols, rows) // which takes a terminal that is open at its other end
	return p, nil
}

// What sysctl is asked for a process, and where its answer, a struct kinfo_proc, has the name.
const (
	ctlKern          = 1
	kernProc         = 14
	kernProcPID      = 1
	kinfoProcSize    = 648
	kinfoProcComm    = 243
	kinfoProcCommLen = 17
)

// ProcessName returns the name of a running program, or "". The system keeps 16 bytes of it.
func ProcessName(pid int) string {
	if pid <= 0 {
		return ""
	}
	mib := [4]int32{ctlKern, kernProc, kernProcPID, int32(pid)}
	var info [kinfoProcSize]byte
	size := uintptr(len(info))
	_, _, errno := syscall.Syscall6(syscall.SYS___SYSCTL, uintptr(unsafe.Pointer(&mib)), uintptr(len(mib)),
		uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&size)), 0, 0)
	if errno != 0 || size < kinfoProcComm+kinfoProcCommLen { // nothing is written of a process that is not there
		return ""
	}
	name, _, _ := bytes.Cut(info[kinfoProcComm:kinfoProcComm+kinfoProcCommLen], []byte{0})
	return string(name)
}
