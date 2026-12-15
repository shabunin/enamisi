package platform

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

const ioctlGetTermios = syscall.TCGETS

// OpenPTY makes a pseudo-terminal of a size.
func OpenPTY(cols, rows int) (*PTY, error) {
	fd, err := syscall.Open("/dev/ptmx", syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: "/dev/ptmx", Err: err}
	}
	p := &PTY{master: os.NewFile(uintptr(fd), "/dev/ptmx")}
	var unlock, num int32
	if err = p.ioctl(syscall.TIOCSPTLCK, unsafe.Pointer(&unlock)); err == nil {
		err = p.ioctl(syscall.TIOCGPTN, unsafe.Pointer(&num))
	}
	if err == nil {
		p.slave, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", num), os.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	}
	if err != nil {
		p.master.Close()
		return nil, err
	}
	_ = p.Resize(cols, rows)
	return p, nil
}

// ProcessName returns the name of a running program, or "".
func ProcessName(pid int) string {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/comm")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}
