//go:build windows

package main

import (
	"os"
	"os/signal"
	"time"
)

func watchResizeAndSignals(onResize func(cols, rows int), onShutdown func()) func() {
	sigInt := make(chan os.Signal, 1)
	signal.Notify(sigInt, os.Interrupt)

	done := make(chan struct{})
	lastC, lastR := terminalSize()
	go func() {
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				c, r := terminalSize()
				if c != lastC || r != lastR {
					lastC, lastR = c, r
					onResize(c, r)
				}
			case <-sigInt:
				onShutdown()
				os.Exit(0)
			case <-done:
				return
			}
		}
	}()

	return func() {
		signal.Stop(sigInt)
		close(done)
	}
}
