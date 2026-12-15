//go:build !windows

package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// userNumber tells the user from the others on this system.
func userNumber() (string, error) { return strconv.Itoa(os.Getuid()), nil }

// makeAlone makes a folder that only the user may enter, if it is not there.
func makeAlone(dir string) error { return os.MkdirAll(dir, 0o700) }

// ownedAlone tells what is wrong with the folder of the sockets, if another user could have
// made it or can enter it.
func ownedAlone(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(st.Uid) != os.Getuid() || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s is not a folder of yours alone", dir)
	}
	return nil
}

// refused tells whether nothing listens on a socket that was dialled.
func refused(err error) bool { return errors.Is(err, syscall.ECONNREFUSED) }

// listenAlone makes a socket that only the user can write to.
func listenAlone(sock string) (net.Listener, error) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	return net.Listen("unix", sock)
}

// startAlone starts a program that goes on when the terminal is gone that this one has.
func startAlone(out *os.File, _ string, argv ...string) (*exec.Cmd, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // no terminal is its own: none ends it
	return cmd, cmd.Start()
}
