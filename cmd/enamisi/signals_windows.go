//go:build windows

package main

import (
	"os"
	"os/signal"
	"syscall"
	"time"
)

func watchResizeAndSignals(onResize func(cols, rows int), onShutdown func()) func() {
	// Windows gives a program some seconds after it has closed its window.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)

	done := make(chan struct{})
	lastC, lastR := terminalSize()
	go func() {
		ticker := time.NewTicker(time.Second) // for a console that does not tell of its size
		defer ticker.Stop()
		for {
			select {
			case <-terminalResized:
			case <-ticker.C:
			case <-signals:
				onShutdown()
				os.Exit(143)
			case <-done:
				return
			}
			if c, r := terminalSize(); c != lastC || r != lastR {
				lastC, lastR = c, r
				onResize(c, r)
			}
		}
	}()

	return func() {
		signal.Stop(signals)
		close(done)
	}
}
