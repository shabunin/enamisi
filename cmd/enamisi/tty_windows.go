//go:build windows

package main

import (
	"io"
	"os"
	"strings"
	"syscall"
	"unicode/utf16"
	"unicode/utf8"
	"unsafe"
)

var (
	kernel32                       = syscall.NewLazyDLL("kernel32.dll")
	procGetConsoleMode             = kernel32.NewProc("GetConsoleMode")
	procSetConsoleMode             = kernel32.NewProc("SetConsoleMode")
	procGetConsoleScreenBufferInfo = kernel32.NewProc("GetConsoleScreenBufferInfo")
	procReadConsoleInput           = kernel32.NewProc("ReadConsoleInputW")

	procGetFileInformationByHandleEx = kernel32.NewProc("GetFileInformationByHandleEx")
)

const (
	winEnableProcessedInput         = 0x0001
	winEnableLineInput              = 0x0002
	winEnableEchoInput              = 0x0004
	winEnableWindowInput            = 0x0008
	winEnableQuickEdit              = 0x0040
	winEnableExtendedFlags          = 0x0080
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

// noTerminal says why the editor cannot be used in the window that it is started from, or "". The window
// of Git Bash may be one that gives a program whole lines, by way of a pipe, and no keys.
func noTerminal() string {
	const fileNameInfo = 2
	var mode uint32
	if ok, _, _ := procGetConsoleMode.Call(os.Stdin.Fd(), uintptr(unsafe.Pointer(&mode))); ok != 0 {
		return ""
	}
	if kind, _ := syscall.GetFileType(syscall.Handle(os.Stdin.Fd())); kind != syscall.FILE_TYPE_PIPE {
		return ""
	}
	var name struct {
		bytes uint32
		text  [syscall.MAX_PATH]uint16
	}
	_, _, _ = procGetFileInformationByHandleEx.Call(os.Stdin.Fd(), fileNameInfo, uintptr(unsafe.Pointer(&name)), unsafe.Sizeof(name))
	if s := syscall.UTF16ToString(name.text[:]); !strings.Contains(s, "-pty") || !strings.HasPrefix(s, `\msys-`) && !strings.HasPrefix(s, `\cygwin-`) {
		return ""
	}
	return "this window is not a console of Windows, and keeps the keys to itself: start winpty enamisi, or start it in Windows Terminal"
}

func terminalSize() (int, int) {
	var info winConsoleScreenBufferInfo
	h := os.Stdout.Fd()
	r1, _, _ := procGetConsoleScreenBufferInfo.Call(h, uintptr(unsafe.Pointer(&info)))
	if r1 != 0 {
		cols := int(info.Window.Right - info.Window.Left + 1)
		rows := int(info.Window.Bottom - info.Window.Top + 1)
		if cols > 0 && rows > 0 {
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
		// Quick edit would have the mouse mark text of the window rather than tell us of it.
		rawIn &^= winEnableEchoInput | winEnableLineInput | winEnableProcessedInput | winEnableQuickEdit
		rawIn |= winEnableVirtualTerminalInput | winEnableWindowInput | winEnableExtendedFlags
		_, _, _ = procSetConsoleMode.Call(inH, uintptr(rawIn))
	}
	if outOK != 0 {
		rawOut := origOut | winEnableProcessedOutput | winEnableVirtualTerminalProcess | winDisableNewlineAutoReturn
		_, _, _ = procSetConsoleMode.Call(outH, uintptr(rawOut))
	}

	return func() {
		if inOK != 0 {
			_, _, _ = procSetConsoleMode.Call(inH, uintptr(origIn|winEnableExtendedFlags))
		}
		if outOK != 0 {
			_, _, _ = procSetConsoleMode.Call(outH, uintptr(origOut))
		}
	}
}

// terminalInput is what is typed, as a terminal sends it.
var terminalInput io.Reader = &consoleInput{}

// terminalResized tells that the console has said that its size is another.
var terminalResized = make(chan struct{}, 1)

// consoleInput reads the events of the console rather than its text: among them are the changes of its
// size, and in its text Ctrl+Z is the end.
type consoleInput struct {
	events [512]winInputRecord
	rest   []byte // what was typed and is not read yet
	half   rune   // the first half of a character that comes in two
}

// winInputRecord is an event of the console. What it holds besides its kind is that of a key, which
// is the longest.
type winInputRecord struct {
	kind       uint16
	_          uint16
	keyDown    int32 // of the size of a window it is the size
	repeat     uint16
	virtualKey uint16
	scanCode   uint16
	char       uint16
	modifiers  uint32
}

const (
	winKeyEvent        = 1
	winBufferSizeEvent = 4
	winKeyAlt          = 0x12
)

func (c *consoleInput) Read(buf []byte) (int, error) {
	for len(c.rest) == 0 {
		var n uint32
		ok, _, _ := procReadConsoleInput.Call(os.Stdin.Fd(), uintptr(unsafe.Pointer(&c.events[0])), uintptr(len(c.events)), uintptr(unsafe.Pointer(&n)))
		if ok == 0 {
			return os.Stdin.Read(buf) // it is no console, or it is gone
		}
		for _, e := range c.events[:n] {
			switch e.kind {
			case winBufferSizeEvent:
				select {
				case terminalResized <- struct{}{}:
				default:
				}
			case winKeyEvent:
				c.key(e)
			}
		}
	}
	n := copy(buf, c.rest)
	c.rest = c.rest[n:]
	return n, nil
}

// key adds what a key has typed. A key that stands for no character comes as an escape sequence, each
// character of which is an event with no key.
func (c *consoleInput) key(e winInputRecord) {
	switch {
	case e.keyDown != 0 && (e.char != 0 || e.virtualKey == 0): // Ctrl+Space types a zero
	case e.keyDown == 0 && e.virtualKey == winKeyAlt && e.char != 0: // Alt let go after the number of a character
	default:
		return
	}
	r := rune(e.char)
	if utf16.IsSurrogate(r) {
		if c.half == 0 {
			c.half = r
			return
		}
		r = utf16.DecodeRune(c.half, r)
	}
	c.half = 0
	for range max(1, e.repeat) {
		c.rest = utf8.AppendRune(c.rest, r)
	}
}
