//go:build windows && amd64

package testrunner

import (
	"context"
	"debug/pe"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"syscall"
	"unsafe"

	"github.com/shabunin/enamisi/internal/platform"
)

var (
	kernel32                      = syscall.NewLazyDLL("kernel32.dll")
	procWaitForDebugEvent         = kernel32.NewProc("WaitForDebugEvent")
	procContinueDebugEvent        = kernel32.NewProc("ContinueDebugEvent")
	procGetThreadContext          = kernel32.NewProc("GetThreadContext")
	procSetThreadContext          = kernel32.NewProc("SetThreadContext")
	procReadProcessMemory         = kernel32.NewProc("ReadProcessMemory")
	procWriteProcessMemory        = kernel32.NewProc("WriteProcessMemory")
	procFlushInstructionCache     = kernel32.NewProc("FlushInstructionCache")
	procSuspendThread             = kernel32.NewProc("SuspendThread")
	procResumeThread              = kernel32.NewProc("ResumeThread")
	procSetThreadAffinityMask     = kernel32.NewProc("SetThreadAffinityMask")
	procGetCurrentProcessorNumber = kernel32.NewProc("GetCurrentProcessorNumber")
	procGetCurrentThread          = kernel32.NewProc("GetCurrentThread")
)

const (
	debugOnlyThisProcess = 0x00000002

	debugException     = 1
	debugCreateThread  = 2
	debugCreateProcess = 3
	debugExitThread    = 4
	debugExitProcess   = 5
	debugLoadDLL       = 6

	exceptionBreakpoint = 0x80000003
	exceptionSingleStep = 0x80000004

	debugContinue   = 0x00010002
	debugNotHandled = 0x80010001

	contextControl = 0x00100001 // the instruction, the stack and the flags
	trapFlag       = 0x100      // the processor stops after the next instruction
	trap           = 0xcc       // an instruction that stops the program
)

// debugEvent is what has happened in a program that is debugged.
type debugEvent struct {
	code, process, thread uint32
	_                     uint32
	info                  [20]uint64
}

// eventInfo reads what an event holds, as its kind says.
func eventInfo[T any](e *debugEvent) *T { return (*T)(unsafe.Pointer(&e.info)) }

type (
	exceptionInfo struct {
		code, flags uint32
		next        uint64
		address     uint64
	}
	createProcessInfo struct {
		file, process, thread syscall.Handle
		base                  uint64
		debugInfo             [2]uint32
		local, start          uint64
	}
	createThreadInfo struct{ thread syscall.Handle }
	loadDLLInfo      struct{ file syscall.Handle }
	exitProcessInfo  struct{ code uint32 }
)

// registers are those of a thread, as the system lays them out: it wants them at an address that can
// be divided by 16.
type registers [1232/8 + 1]uint64

func (r *registers) at(offset uintptr) unsafe.Pointer {
	start := unsafe.Pointer(r)
	return unsafe.Add(start, uintptr(start)&8+offset)
}
func (r *registers) flags() *uint32       { return (*uint32)(r.at(0x44)) }
func (r *registers) stack() *uint64       { return (*uint64)(r.at(0x98)) }
func (r *registers) instruction() *uint64 { return (*uint64)(r.at(0xf8)) }

// tracer follows the first thread of a program, one instruction after the other, as long as it is in
// the code of the program itself. What it calls in the libraries of the system runs at full speed,
// until it comes back.
type tracer struct {
	counts  *instructionCounts
	size    uint64 // of the program in memory
	process syscall.Handle
	threads map[uint32]syscall.Handle
	first   uint32 // the thread that is followed
	stepped bool   // it stops after its next instruction
	loaded  bool   // the system has loaded the program
	regs    registers

	// The program stops at trapAt, if that is not 0: where it begins, or where it comes back to from
	// a library. under is what is there. It is not there yet while its stack is not shorter than
	// depth, such as when the library has called it meanwhile.
	trapAt, depth uint64
	under         byte
	passing       uint32 // the thread that the trap is not for, and that goes over it just now
}

func (t *tracer) call(proc *syscall.LazyProc, args ...uintptr) error {
	if ok, _, err := proc.Call(args...); ok == 0 {
		return os.NewSyscallError(proc.Name, err)
	}
	return nil
}

func (t *tracer) read(at uint64, to unsafe.Pointer, size uintptr) error {
	return t.call(procReadProcessMemory, uintptr(t.process), uintptr(at), uintptr(to), size, 0)
}

func (t *tracer) write(at uint64, b byte) error {
	if err := t.call(procWriteProcessMemory, uintptr(t.process), uintptr(at), uintptr(unsafe.Pointer(&b)), 1, 0); err != nil {
		return err
	}
	return t.call(procFlushInstructionCache, uintptr(t.process), uintptr(at), 1)
}

func (t *tracer) setTrap(at, depth uint64) error {
	t.trapAt, t.depth, t.stepped = at, depth, false
	if err := t.read(at, unsafe.Pointer(&t.under), 1); err != nil {
		return err
	}
	return t.write(at, trap)
}

func (t *tracer) load(thread uint32) error {
	*(*uint32)(t.regs.at(0x30)) = contextControl
	return t.call(procGetThreadContext, uintptr(t.threads[thread]), uintptr(t.regs.at(0)))
}

// step has a thread, the registers of which are loaded, stop after its next instruction.
func (t *tracer) step(thread uint32) error {
	*t.regs.flags() |= trapFlag
	return t.call(procSetThreadContext, uintptr(t.threads[thread]), uintptr(t.regs.at(0)))
}

func (t *tracer) own(at uint64) bool { return at-t.counts.base < t.size }

// follow counts the instruction that comes next in the thread that is followed.
func (t *tracer) follow() error {
	at := *t.regs.instruction()
	if t.own(at) {
		t.counts.at[at]++
		t.stepped = true
		return t.step(t.first)
	}
	depth, back := *t.regs.stack(), uint64(0)
	if err := t.read(depth, unsafe.Pointer(&back), 8); err != nil || !t.own(back) {
		t.stepped = false // it does not come back: this is what started the program
		return nil
	}
	return t.setTrap(back, depth)
}

// trapped takes what there was before a thread came to the trap, and sends it on.
func (t *tracer) trapped(thread uint32) error {
	if err := t.write(t.trapAt, t.under); err != nil {
		return err
	}
	if err := t.load(thread); err != nil {
		return err
	}
	*t.regs.instruction() = t.trapAt
	if thread == t.first && *t.regs.stack() > t.depth {
		t.trapAt = 0
		return t.follow()
	}
	if thread != t.first { // it must not come by while the trap is away
		_, _, _ = procSuspendThread.Call(uintptr(t.threads[t.first]))
	}
	t.passing = thread
	return t.step(thread)
}

// passed sets the trap again, once the thread that it was not for has gone over it.
func (t *tracer) passed() error {
	if t.passing != t.first {
		_, _, _ = procResumeThread.Call(uintptr(t.threads[t.first]))
	}
	t.passing = 0
	return t.write(t.trapAt, trap)
}

// exception says what to answer to an exception, and goes on from it if it is one of ours.
func (t *tracer) exception(thread uint32, x *exceptionInfo) (answer uintptr, err error) {
	switch {
	case x.code == exceptionBreakpoint && t.trapAt != 0 && x.address == t.trapAt:
		return debugContinue, t.trapped(thread)
	case x.code == exceptionBreakpoint && !t.loaded: // the system stops every program, for its debugger
		t.loaded = true
		return debugContinue, nil
	case x.code == exceptionSingleStep && t.passing == thread:
		return debugContinue, t.passed()
	case x.code == exceptionSingleStep && thread == t.first && t.stepped:
		if err := t.load(thread); err != nil {
			return debugContinue, err
		}
		return debugContinue, t.follow()
	}
	if thread == t.first && t.stepped { // the program's own affair; it may go on after it
		if err := t.load(thread); err == nil {
			_ = t.step(thread)
		}
	}
	return debugNotHandled, nil
}

// onOneProcessor keeps this thread and one of the program on the processor that this one is on, until
// the function that it returns is called. They take turns, and one that sleeps wakes up slowly.
func onOneProcessor(thread syscall.Handle) func() {
	n, _, _ := procGetCurrentProcessorNumber.Call()
	if n >= 64 {
		return func() {}
	}
	this, _, _ := procGetCurrentThread.Call()
	_, _, _ = procSetThreadAffinityMask.Call(uintptr(thread), 1<<n)
	was, _, _ := procSetThreadAffinityMask.Call(this, 1<<n)
	return func() {
		if was != 0 {
			_, _, _ = procSetThreadAffinityMask.Call(this, was)
		}
	}
}

// countInstructions single-steps a program to its end. What the libraries of the system do for it is
// not counted.
func countInstructions(ctx context.Context, bin, dir string) (counts instructionCounts, exit string, err error) {
	f, err := pe.Open(bin)
	if err != nil {
		return counts, "", err
	}
	header, ok := f.OptionalHeader.(*pe.OptionalHeader64)
	f.Close()
	if !ok || f.Machine != pe.IMAGE_FILE_MACHINE_AMD64 {
		return counts, "", errors.New("only 64-bit programs can be traced")
	}
	runtime.LockOSThread() // only the thread that started a program may debug it
	defer runtime.UnlockOSThread()
	counts.at = make(map[uint64]uint64)

	cmd := exec.Command(bin)
	cmd.Dir = dir
	platform.HideConsole(cmd)
	cmd.SysProcAttr.CreationFlags |= debugOnlyThisProcess
	if err := cmd.Start(); err != nil {
		return counts, "", err
	}
	stop := context.AfterFunc(ctx, func() { _ = cmd.Process.Kill() })
	defer stop()

	t := &tracer{counts: &counts, size: uint64(header.SizeOfImage), threads: make(map[uint32]syscall.Handle)}
	e := new(debugEvent)
	for err == nil && exit == "" {
		if err = t.call(procWaitForDebugEvent, uintptr(unsafe.Pointer(e)), syscall.INFINITE); err != nil {
			break
		}
		answer := uintptr(debugContinue)
		switch e.code {
		case debugCreateProcess:
			info := *eventInfo[createProcessInfo](e)
			_ = syscall.CloseHandle(info.file)
			t.process, t.first, counts.base = info.process, e.thread, info.base
			t.threads[e.thread] = info.thread
			defer onOneProcessor(info.thread)()
			err = t.setTrap(info.start, 0)
		case debugCreateThread:
			t.threads[e.thread] = eventInfo[createThreadInfo](e).thread
		case debugExitThread:
			if e.thread == t.passing {
				err = t.passed()
			}
			delete(t.threads, e.thread)
		case debugLoadDLL:
			_ = syscall.CloseHandle(eventInfo[loadDLLInfo](e).file)
		case debugException:
			answer, err = t.exception(e.thread, eventInfo[exceptionInfo](e))
		case debugExitProcess:
			exit = platform.ExitText(int(eventInfo[exitProcessInfo](e).code))
		}
		if err == nil {
			err = t.call(procContinueDebugEvent, uintptr(e.process), uintptr(e.thread), answer)
		}
	}
	if err != nil {
		_ = cmd.Process.Kill()
	}
	_ = cmd.Wait()
	if ctx.Err() != nil {
		return counts, "", ctx.Err()
	}
	return counts, exit, err
}
