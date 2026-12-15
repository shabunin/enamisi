//go:build !windows

package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/shabunin/enamisi/internal/platform"
	"github.com/shabunin/enamisi/internal/tui"
)

const sessionsHere = true

// sessionStartWait is how long a session may take to answer after it is started.
const sessionStartWait = 20 * time.Second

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

// startSessionServer starts this program as the session of a project, with no terminal, and
// waits until it answers.
func startSessionServer(sock, root, file string, cols, rows int) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	logPath := strings.TrimSuffix(sock, ".sock") + ".log"
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, sessionServerArg, sock, root, file, strconv.Itoa(cols), strconv.Itoa(rows))
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // no terminal is its own: none ends it
	err = cmd.Start()
	_ = logFile.Close()
	if err != nil {
		return err
	}
	ended := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(ended)
	}()
	for until := time.Now().Add(sessionStartWait); time.Now().Before(until); {
		if _, err := askSession(sock); err == nil {
			return nil
		}
		select {
		case <-ended:
			said, _ := os.ReadFile(logPath)
			return fmt.Errorf("it ended at once: %s", strings.TrimSpace(string(said)))
		case <-time.After(20 * time.Millisecond):
		}
	}
	return errors.New("it did not answer in time")
}

// runSessionServer is the session: the editor of a project, with clients for a terminal.
func runSessionServer(args []string) int {
	if len(args) != 5 {
		fmt.Fprintln(os.Stderr, "enamisi: a session is started with enamisi -s")
		return 2
	}
	sock, root, file := args[0], args[1], args[2]
	cols, _ := strconv.Atoi(args[3])
	rows, _ := strconv.Atoi(args[4])
	old := syscall.Umask(0o077)
	ln, err := net.Listen("unix", sock)
	syscall.Umask(old)
	if err != nil {
		fmt.Fprintln(os.Stderr, "enamisi:", err)
		return 1
	}
	defer os.Remove(sock)
	defer ln.Close()

	s := &session{
		info:  sessionInfo{Name: sessionName(root), Root: root, PID: os.Getpid(), Since: time.Now()},
		input: make(chan []byte, 64),
		ready: make(chan struct{}),
		sock:  sock,
	}
	_ = os.Setenv(sessionEnv, s.info.Name) // its shells know that they are in a session
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(conn)
		}
	}()

	app, stop := startApp(cols, rows, tui.OutputCallbacks{
		Write: s.write,
		CopyClip: func(text string) {
			if text != "" {
				s.write(clipboardSequence(text))
			}
		},
		Detach: func() bool {
			return s.release("[detached: enamisi attach " + s.info.Name + " comes back to the session]")
		},
		Sessions: s.entries,
		SwitchSession: func(to string, failed func(why string)) {
			s.switchTo(to, s.app.Cols, s.app.Rows, failed)
		},
	}, root, file)
	s.app = app
	close(s.ready)

	signal.Ignore(syscall.SIGHUP)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sig
		// Buffers belong to the UI goroutine: it stores what is not saved, if it is not hung.
		stored := make(chan struct{})
		app.PostAsync(func() {
			app.WriteRecovery()
			close(stored)
		})
		select {
		case <-stored:
		case <-time.After(2 * time.Second):
		}
		s.release("[the session " + s.info.Name + " was ended]")
		_ = os.Remove(sock)
		dropEmptyLog(sock)
		platform.CleanupTemp()
		os.Exit(143)
	}()

	runLoop(app, s.input)
	stop()
	if app.FatalMsg != "" {
		fmt.Fprintln(os.Stderr, app.FatalMsg)
		s.release(app.FatalMsg)
	}
	s.release("")
	platform.CleanupTemp()
	dropEmptyLog(sock)
	return 0
}

// dropEmptyLog removes what a session wrote of its errors, if it wrote none.
func dropEmptyLog(sock string) {
	log := strings.TrimSuffix(sock, ".sock") + ".log"
	if info, err := os.Stat(log); err == nil && info.Size() == 0 {
		_ = os.Remove(log)
	}
}
