//go:build !windows

package main

import (
	"os"
	"os/signal"
	"syscall"
)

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
