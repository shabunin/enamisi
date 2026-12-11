//go:build !js && !linux && !windows

package main

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
)

func terminalSize() (int, int) {
	cmd := exec.Command("stty", "size")
	cmd.Stdin = os.Stdin
	out, err := cmd.Output()
	if err == nil {
		parts := strings.Fields(strings.TrimSpace(string(out)))
		if len(parts) == 2 {
			r, err1 := strconv.Atoi(parts[0])
			c, err2 := strconv.Atoi(parts[1])
			if err1 == nil && err2 == nil && c >= 20 && r >= 10 {
				return c, r
			}
		}
	}
	return 120, 36
}

func enableRawMode() func() {
	cmdGet := exec.Command("stty", "-g")
	cmdGet.Stdin = os.Stdin
	saved, err := cmdGet.Output()
	if err != nil {
		return func() {}
	}
	state := strings.TrimSpace(string(saved))
	cmdRaw := exec.Command("stty", "raw", "-echo")
	cmdRaw.Stdin = os.Stdin
	_ = cmdRaw.Run()
	return func() {
		cmdRestore := exec.Command("stty", state)
		cmdRestore.Stdin = os.Stdin
		_ = cmdRestore.Run()
	}
}
