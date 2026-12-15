package platform

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	procCreateJobObject           = kernel32.NewProc("CreateJobObjectW")
	procQueryInformationJobObject = kernel32.NewProc("QueryInformationJobObject")
	procTerminateJobObject        = kernel32.NewProc("TerminateJobObject")
	procQueryFullProcessImageName = kernel32.NewProc("QueryFullProcessImageNameW")
	procSetPriorityClass          = kernel32.NewProc("SetPriorityClass")
	procDebugBreakProcess         = kernel32.NewProc("DebugBreakProcess")

	ntdll                       = syscall.NewLazyDLL("ntdll.dll")
	procQueryInformationProcess = ntdll.NewProc("NtQueryInformationProcess")
	procResumeProcess           = ntdll.NewProc("NtResumeProcess")
)

const (
	createSuspended             = 0x00000004
	createNoWindow              = 0x08000000
	processQueryLimitedInfo     = 0x1000
	processSetInformation       = 0x0200
	belowNormalPriorityClass    = 0x4000
	jobObjectBasicProcessIDList = 3
	processBasicInformation     = 0
	processConsoleHostProcess   = 49
)

// ShellName returns the active Windows command interpreter (`cmd.exe` or COMSPEC).
func ShellName() string {
	if comspec := os.Getenv("COMSPEC"); comspec != "" {
		return comspec
	}
	return "cmd.exe"
}

// HideConsole keeps a program that is started away from the editor's console: it gets one of its
// own, without a window. A program that shares the console could change how keys come in, or ask
// something there.
func HideConsole(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= createNoWindow
}

// ConfigureProcessGroup has a cancelled command end together with all that it has started.
func ConfigureProcessGroup(cmd *exec.Cmd) {
	HideConsole(cmd)
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			KillTree(cmd.Process.Pid)
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
}

// process is what is known of a program that runs.
type process struct {
	id, parent int
	started    int64 // in units of 100 ns
	console    uintptr
}

// look reads what is known of a process; false if there is none, or it is not for us to see.
func look(pid int) (process, bool) {
	h, err := syscall.OpenProcess(processQueryLimitedInfo, false, uint32(pid))
	if err != nil {
		return process{}, false
	}
	defer syscall.CloseHandle(h)
	p := process{id: pid}
	var created, exited, kernel, user syscall.Filetime
	if syscall.GetProcessTimes(h, &created, &exited, &kernel, &user) != nil || exited.HighDateTime != 0 {
		return process{}, false // one that has ended is there while somebody has a handle to it
	}
	p.started = int64(created.HighDateTime)<<32 | int64(created.LowDateTime)
	var basic struct {
		exitStatus, peb, affinity, priority, id, parent uintptr
	}
	if st, _, _ := procQueryInformationProcess.Call(uintptr(h), processBasicInformation, uintptr(unsafe.Pointer(&basic)), unsafe.Sizeof(basic), 0); st == 0 {
		p.parent = int(basic.parent)
	}
	// The process that serves its console; none for a program with windows.
	_, _, _ = procQueryInformationProcess.Call(uintptr(h), processConsoleHostProcess, uintptr(unsafe.Pointer(&p.console)), unsafe.Sizeof(p.console), 0)
	p.console &^= 3 // the lowest bits say what kind of console it is
	return p, true
}

// children returns the processes that those in a list have started, and those that they have
// started, of all that run.
func children(of []process) []process {
	snapshot, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil
	}
	defer syscall.CloseHandle(snapshot)
	all := make(map[int][]int) // by parent
	entry := syscall.ProcessEntry32{Size: uint32(unsafe.Sizeof(syscall.ProcessEntry32{}))}
	for err = syscall.Process32First(snapshot, &entry); err == nil; err = syscall.Process32Next(snapshot, &entry) {
		all[int(entry.ParentProcessID)] = append(all[int(entry.ParentProcessID)], int(entry.ProcessID))
	}
	var out []process
	seen := make(map[int]bool)
	for todo := of; len(todo) > 0; todo = todo[1:] {
		parent := todo[0]
		seen[parent.id] = true
		for _, id := range all[parent.id] {
			// The number of a parent that has ended may be that of another process by now.
			if p, ok := look(id); ok && !seen[id] && p.started >= parent.started {
				seen[id] = true
				out, todo = append(out, p), append(todo, p)
			}
		}
	}
	return out
}

// KillTree ends a program and all that it has started, as far as those who started it still run.
func KillTree(pid int) {
	root, ok := look(pid)
	if !ok {
		return
	}
	killed := []process{root}
	for range 10 { // what is killed may have started another program just before
		list := children(killed)
		if len(killed) == 1 {
			kill(pid) // first, or it would go on with its next command
		}
		if len(list) == 0 {
			break
		}
		for _, p := range list {
			kill(p.id)
		}
		killed = append(killed, list...)
	}
}

func kill(pid int) {
	if h, err := syscall.OpenProcess(syscall.PROCESS_TERMINATE, false, uint32(pid)); err == nil {
		_ = syscall.TerminateProcess(h, 1)
		_ = syscall.CloseHandle(h)
	}
}

// ProcessAlive reports whether a process with this pid exists.
func ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := syscall.OpenProcess(syscall.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return err == syscall.ERROR_ACCESS_DENIED // it is somebody else's
	}
	defer syscall.CloseHandle(h)
	ended, _ := syscall.WaitForSingleObject(h, 0)
	return ended == syscall.WAIT_TIMEOUT
}

// ProcessName returns the name of a running program, or "".
func ProcessName(pid int) string {
	path := processImage(pid)
	if path == "" {
		return ""
	}
	name := filepath.Base(path)
	if ext := filepath.Ext(name); strings.EqualFold(ext, ".exe") {
		name = strings.TrimSuffix(name, ext)
	}
	return name
}

// processImage returns the file of a running program, or "".
func processImage(pid int) string {
	h, err := syscall.OpenProcess(processQueryLimitedInfo, false, uint32(pid))
	if err != nil {
		return ""
	}
	defer syscall.CloseHandle(h)
	buf := make([]uint16, 32<<10)
	n := uint32(len(buf))
	if ok, _, _ := procQueryFullProcessImageName.Call(uintptr(h), 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n))); ok == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}

// StopGracefully has no Windows equivalent of SIGTERM to use; the process group is killed on cancel.
func StopGracefully(*exec.Cmd) {}

// ShellEnv names the shell to a program that is started to go on when whoever has started it is gone.
const ShellEnv = "ENAMISI_SHELL"

// UserShell returns the user's interactive shell: the one that the editor was started from, else
// PowerShell, else the command interpreter.
func UserShell() string { return userShell() }

// userShell looks for it once, at the first time: that shell may end before the editor does.
var userShell = sync.OnceValue(func() string {
	if shell := os.Getenv(ShellEnv); shell != "" {
		_ = os.Unsetenv(ShellEnv) // what is started here may be started from another one
		return shell
	}
	self, ok := look(os.Getpid())
	for ok {
		var parent process
		if parent, ok = look(self.parent); ok && parent.started <= self.started {
			if path := processImage(parent.id); slices.Contains(shells, programName(path)) {
				if strings.Contains(path, `\WindowsApps\`) { // it is started by way of the Store's stand-in
					path = programName(path)
				}
				if path, err := exec.LookPath(path); err == nil {
					return path
				}
			}
			self = parent
			continue
		}
		break
	}
	for _, name := range []string{"pwsh", "powershell"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	return ShellName()
})

// shells are the programs that people type commands into.
var shells = []string{"pwsh", "powershell", "cmd", "bash", "zsh", "fish", "nu"}

// programName is the name of a program without its directory and extension, in lower case.
func programName(path string) string {
	name := strings.ToLower(filepath.Base(path))
	return strings.TrimSuffix(name, ".exe")
}

// ShellArgv is the command line that has a shell run a script. Command makes it run.
func ShellArgv(shell, script string) []string {
	switch programName(shell) {
	case "cmd":
		return []string{shell, "/S", "/C", script}
	case "powershell", "pwsh":
		return []string{shell, "-Command", script}
	}
	return []string{shell, "-c", script}
}

// Command is exec.CommandContext for a command line. The command interpreter gets its script as it
// is: it knows nothing of how words are quoted for other programs.
func Command(ctx context.Context, argv []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	if len(argv) == 4 && programName(argv[0]) == "cmd" && argv[1] == "/S" && argv[2] == "/C" {
		cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: syscall.EscapeArg(argv[0]) + ` /S /C "` + argv[3] + `"`}
	}
	return cmd
}

// Pause has a program that is debugged stop where it is, which its debugger then sees. Windows starts
// a thread in the program for that, which stops at a breakpoint.
func Pause(pid int) error {
	const rights = 0x0002 | 0x0008 | 0x0010 | 0x0020 | 0x0400 // to create a thread, its memory, and to ask about it
	h, err := syscall.OpenProcess(rights, false, uint32(pid))
	if err != nil {
		return os.NewSyscallError("OpenProcess", err)
	}
	defer syscall.CloseHandle(h)
	if ok, _, err := procDebugBreakProcess.Call(uintptr(h)); ok == 0 {
		return os.NewSyscallError("DebugBreakProcess", err)
	}
	return nil
}

// StartHeld has a program wait before its first instruction, until LetGo: a debugger can take hold of
// it by then.
func StartHeld(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= createSuspended
}

// LetGo has a program run that was started held.
func LetGo(pid int) error {
	const suspendResume = 0x0800
	h, err := syscall.OpenProcess(suspendResume, false, uint32(pid))
	if err != nil {
		return os.NewSyscallError("OpenProcess", err)
	}
	defer syscall.CloseHandle(h)
	if st, _, _ := procResumeProcess.Call(uintptr(h)); st != 0 {
		return fmt.Errorf("NtResumeProcess: status %#x", uint32(st))
	}
	return nil
}

// LowerPriority makes a process give way to the others, and those that it starts: it is for work
// that can wait.
func LowerPriority(pid int) {
	if h, err := syscall.OpenProcess(processSetInformation, false, uint32(pid)); err == nil {
		_, _, _ = procSetPriorityClass.Call(uintptr(h), belowNormalPriorityClass)
		_ = syscall.CloseHandle(h)
	}
}

// newJob makes a job: Windows puts in it all that the programs in it start.
func newJob() (syscall.Handle, error) {
	h, _, err := procCreateJobObject.Call(0, 0)
	if h == 0 {
		return 0, os.NewSyscallError("CreateJobObject", err)
	}
	return syscall.Handle(h), nil
}

// jobProcesses lists the processes in a job.
func jobProcesses(job syscall.Handle) []int {
	var list struct {
		assigned, listed uint32
		ids              [1000]uintptr
	}
	// It fills in as many as there is room for, also where it says that this was not enough.
	_, _, _ = procQueryInformationJobObject.Call(uintptr(job), jobObjectBasicProcessIDList, uintptr(unsafe.Pointer(&list)), unsafe.Sizeof(list), 0)
	ids := make([]int, 0, list.listed)
	for _, id := range list.ids[:min(int(list.listed), len(list.ids))] {
		ids = append(ids, int(id))
	}
	return ids
}

// ExitText says how a program ended, by its exit code. Where Windows ended it, the code is the
// reason.
func ExitText(code int) string {
	status := uint32(code)
	if n := int(int32(status)); n > -0x10000 { // a program's own
		return "exit status " + strconv.Itoa(n)
	}
	reason := map[uint32]string{
		0x80000003: "a breakpoint",
		0xc0000005: "access violation",
		0xc000001d: "illegal instruction",
		0xc0000094: "integer division by zero",
		0xc0000095: "integer overflow",
		0xc00000fd: "stack overflow",
		0xc0000135: "a DLL was not found",
		0xc0000139: "a function was not found in a DLL",
		0xc000013a: "ended by Ctrl+C, or with its terminal",
		0xc0000142: "a DLL could not be started",
		0xc0000374: "heap corruption",
		0xc0000409: "stack buffer overrun, or abort",
		0xe06d7363: "a C++ exception",
	}[status]
	if reason == "" {
		return fmt.Sprintf("exit status %#x", status)
	}
	return fmt.Sprintf("%s (%#x)", reason, status)
}
