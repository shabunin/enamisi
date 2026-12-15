//go:build !windows

package main

import (
	"io"
	"os"
	"os/signal"
	"syscall"
)

// noTerminal says why the editor cannot be used in the window that it is started from, or "".
func noTerminal() string { return "" }

// terminalInput is what is typed, as the terminal sends it.
var terminalInput io.Reader = os.Stdin

func watchResizeAndSignals(onResize func(cols, rows int), onShutdown func()) func() {
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)

	sigTerm := make(chan os.Signal, 1)
	signal.Notify(sigTerm, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT)

	done := make(chan struct{})
	go func() {
		for {
			select {
			case <-winch:
				c, r := terminalSize()
				onResize(c, r)
			case <-sigTerm:
				onShutdown()
				os.Exit(143)
			case <-done:
				return
			}
		}
	}()

	return func() {
		signal.Stop(winch)
		signal.Stop(sigTerm)
		close(done)
	}
}
