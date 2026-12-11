//go:build windows

package main

import (
	"os"
	"syscall"
	"unsafe"
)

var (
	kernel32                       = syscall.NewLazyDLL("kernel32.dll")
	procGetConsoleMode             = kernel32.NewProc("GetConsoleMode")
	procSetConsoleMode             = kernel32.NewProc("SetConsoleMode")
	procGetConsoleScreenBufferInfo = kernel32.NewProc("GetConsoleScreenBufferInfo")
)

const (
	winEnableProcessedInput         = 0x0001
	winEnableLineInput              = 0x0002
	winEnableEchoInput              = 0x0004
	winEnableWindowInput            = 0x0008
	winEnableVirtualTerminalInput   = 0x0200
	winEnableProcessedOutput        = 0x0001
	winEnableVirtualTerminalProcess = 0x0004
	winDisableNewlineAutoReturn     = 0x0008
)

type winCoord struct {
	X int16
	Y int16
}

type winSmallRect struct {
	Left   int16
	Top    int16
	Right  int16
	Bottom int16
}

type winConsoleScreenBufferInfo struct {
	Size              winCoord
	CursorPosition    winCoord
	Attributes        uint16
	Window            winSmallRect
	MaximumWindowSize winCoord
}

func terminalSize() (int, int) {
	var info winConsoleScreenBufferInfo
	h := os.Stdout.Fd()
	r1, _, _ := procGetConsoleScreenBufferInfo.Call(h, uintptr(unsafe.Pointer(&info)))
	if r1 != 0 {
		cols := int(info.Window.Right - info.Window.Left + 1)
		rows := int(info.Window.Bottom - info.Window.Top + 1)
		if cols >= 20 && rows >= 10 {
			return cols, rows
		}
	}
	return 120, 36
}

func enableRawMode() func() {
	inH := os.Stdin.Fd()
	outH := os.Stdout.Fd()

	var origIn, origOut uint32
	inOK, _, _ := procGetConsoleMode.Call(inH, uintptr(unsafe.Pointer(&origIn)))
	outOK, _, _ := procGetConsoleMode.Call(outH, uintptr(unsafe.Pointer(&origOut)))

	if inOK != 0 {
		rawIn := origIn
		rawIn &^= winEnableEchoInput | winEnableLineInput | winEnableProcessedInput
		rawIn |= winEnableVirtualTerminalInput | winEnableWindowInput
		_, _, _ = procSetConsoleMode.Call(inH, uintptr(rawIn))
	}
	if outOK != 0 {
		rawOut := origOut | winEnableProcessedOutput | winEnableVirtualTerminalProcess | winDisableNewlineAutoReturn
		_, _, _ = procSetConsoleMode.Call(outH, uintptr(rawOut))
	}

	return func() {
		if inOK != 0 {
			_, _, _ = procSetConsoleMode.Call(inH, uintptr(origIn))
		}
		if outOK != 0 {
			_, _, _ = procSetConsoleMode.Call(outH, uintptr(origOut))
		}
	}
}
