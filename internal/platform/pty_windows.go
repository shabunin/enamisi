package platform

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"
)

var (
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procCreatePseudoConsole               = kernel32.NewProc("CreatePseudoConsole")
	procResizePseudoConsole               = kernel32.NewProc("ResizePseudoConsole")
	procClosePseudoConsole                = kernel32.NewProc("ClosePseudoConsole")
	procCreateNamedPipe                   = kernel32.NewProc("CreateNamedPipeW")
	procInitializeProcThreadAttributeList = kernel32.NewProc("InitializeProcThreadAttributeList")
	procUpdateProcThreadAttribute         = kernel32.NewProc("UpdateProcThreadAttribute")
	procDeleteProcThreadAttributeList     = kernel32.NewProc("DeleteProcThreadAttributeList")
	procSetConsoleCtrlHandler             = kernel32.NewProc("SetConsoleCtrlHandler")
)

// PTYSupported reports whether this system can run programs on a pseudo-terminal: Windows 10 has
// pseudo-consoles since version 1809.
func PTYSupported() bool { return procCreatePseudoConsole.Find() == nil }

// PTY is a console without a window, whose screen is drawn by the editor. The programs on it are in
// a job, by which they are found.
type PTY struct {
	in, out *os.File // what is typed, and what the console draws
	job     syscall.Handle

	mu      sync.Mutex
	console uintptr // 0 once it is closed
	root    int     // the program that was started on it last
}

// OpenPTY makes a pseudo-terminal of a size.
func OpenPTY(cols, rows int) (*PTY, error) {
	if !PTYSupported() {
		return nil, errors.New("the built-in terminal needs Windows 10 version 1809 or later")
	}
	in, theirIn, err := consolePipe(true)
	if err != nil {
		return nil, err
	}
	defer syscall.CloseHandle(theirIn) // the console has its own copies
	out, theirOut, err := consolePipe(false)
	if err != nil {
		in.Close()
		return nil, err
	}
	defer syscall.CloseHandle(theirOut)
	p := &PTY{in: in, out: out}
	if p.job, err = newJob(); err == nil {
		if hr, _, _ := procCreatePseudoConsole.Call(coord(cols, rows), uintptr(theirIn), uintptr(theirOut), 0, uintptr(unsafe.Pointer(&p.console))); hr != 0 {
			err = fmt.Errorf("CreatePseudoConsole: %w", syscall.Errno(hr&0xffff))
		}
	}
	if err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}

// coord is a COORD, which is passed by value.
func coord(cols, rows int) uintptr {
	return uintptr(uint32(uint16(min(cols, 0x7fff))) | uint32(uint16(min(rows, 0x7fff)))<<16)
}

const (
	pipeAccessInbound         = 1
	pipeAccessOutbound        = 2
	pipeRejectRemoteClients   = 8
	fileFlagFirstPipeInstance = 0x00080000
)

// consolePipe makes a pipe between the editor and a console. The editor's end is for overlapped
// use, so that a read that waits ends when it is closed; the console's end must not be.
func consolePipe(toConsole bool) (ours *os.File, theirs syscall.Handle, err error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, 0, err
	}
	name, err := syscall.UTF16PtrFromString(fmt.Sprintf(`\\.\pipe\enamisi-%x`, id))
	if err != nil {
		return nil, 0, err
	}
	mode, access := uintptr(pipeAccessInbound), uint32(syscall.GENERIC_WRITE)
	if toConsole {
		mode, access = pipeAccessOutbound, syscall.GENERIC_READ
	}
	h, _, err := procCreateNamedPipe.Call(uintptr(unsafe.Pointer(name)), mode|syscall.FILE_FLAG_OVERLAPPED|fileFlagFirstPipeInstance,
		pipeRejectRemoteClients, 1, 64<<10, 64<<10, 0, 0)
	if syscall.Handle(h) == syscall.InvalidHandle {
		return nil, 0, os.NewSyscallError("CreateNamedPipe", err)
	}
	theirs, err = syscall.CreateFile(name, access, 0, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		_ = syscall.CloseHandle(syscall.Handle(h))
		return nil, 0, os.NewSyscallError("CreateFile", err)
	}
	return os.NewFile(h, "console"), theirs, nil
}

// Path is the name of the terminal's device. A console has none: what is to run on it must be
// started on it.
func (p *PTY) Path() string { return "" }

// Read reads what programs have written. It ends when the terminal is closed.
func (p *PTY) Read(b []byte) (int, error) { return p.out.Read(b) }

// Write types something in.
func (p *PTY) Write(b []byte) (int, error) { return p.in.Write(b) }

// Resize tells the programs on the terminal its size.
func (p *PTY) Resize(cols, rows int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.console == 0 {
		return os.ErrClosed
	}
	if hr, _, _ := procResizePseudoConsole.Call(p.console, coord(cols, rows)); hr != 0 {
		return syscall.Errno(hr & 0xffff)
	}
	return nil
}

type startupInfoEx struct {
	syscall.StartupInfo
	attributes *byte
}

const (
	extendedStartupInfoPresent = 0x00080000
	attributePseudoConsole     = 0x00020016
	attributeHandleList        = 0x00020002
	attributeJobList           = 0x0002000D
)

// Start starts a program on the terminal. Its standard input, output and error are the terminal,
// unless they are set, to files. Go cannot give a program a pseudo-console, so this does what
// os/exec would; waiting for the program is up to cmd.
func (p *PTY) Start(cmd *exec.Cmd) error {
	if cmd.Err != nil {
		return cmd.Err
	}
	path := cmd.Path
	if !filepath.IsAbs(path) && cmd.Dir != "" {
		path = filepath.Join(cmd.Dir, path)
	}
	path, err := exec.LookPath(path) // with its extension
	if err != nil {
		return err
	}
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	line, flags := "", uint32(extendedStartupInfoPresent|syscall.CREATE_UNICODE_ENVIRONMENT)
	if cmd.SysProcAttr != nil {
		line = cmd.SysProcAttr.CmdLine
		flags |= cmd.SysProcAttr.CreationFlags
	}
	if line == "" {
		words := make([]string, len(cmd.Args))
		for i, arg := range cmd.Args {
			words[i] = syscall.EscapeArg(arg)
		}
		line = strings.Join(words, " ")
	}
	commandLine, err := syscall.UTF16PtrFromString(line)
	if err != nil {
		return err
	}
	var dir *uint16
	if cmd.Dir != "" {
		if dir, err = syscall.UTF16PtrFromString(cmd.Dir); err != nil {
			return err
		}
	}
	env, err := environmentBlock(cmd.Environ())
	if err != nil {
		return err
	}

	si := &startupInfoEx{}
	si.Cb = uint32(unsafe.Sizeof(*si))
	// Without this flag the program would get the editor's own standard handles where those are not
	// a console. Where none is given the console fills them in.
	si.Flags = syscall.STARTF_USESTDHANDLES
	self, _ := syscall.GetCurrentProcess()
	var inherited []syscall.Handle
	for i, stream := range []any{cmd.Stdin, cmd.Stdout, cmd.Stderr} {
		f, ok := stream.(*os.File)
		if !ok {
			if stream != nil {
				return errors.New("a program on a terminal takes its standard streams from files only")
			}
			continue
		}
		var h syscall.Handle
		if err := syscall.DuplicateHandle(self, syscall.Handle(f.Fd()), self, &h, 0, true, syscall.DUPLICATE_SAME_ACCESS); err != nil {
			return os.NewSyscallError("DuplicateHandle", err)
		}
		defer syscall.CloseHandle(h)
		inherited = append(inherited, h)
		*[]*syscall.Handle{&si.StdInput, &si.StdOutput, &si.StdErr}[i] = h
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.console == 0 {
		return os.ErrClosed
	}
	attributes, err := newAttributeList(3)
	if err != nil {
		return err
	}
	defer procDeleteProcThreadAttributeList.Call(uintptr(unsafe.Pointer(&attributes[0])))
	jobs := []syscall.Handle{p.job}
	err = setAttribute(attributes, attributePseudoConsole, p.console, unsafe.Sizeof(p.console))
	if err == nil {
		err = setAttribute(attributes, attributeJobList, uintptr(unsafe.Pointer(&jobs[0])), unsafe.Sizeof(jobs[0]))
	}
	if err == nil && len(inherited) > 0 {
		err = setAttribute(attributes, attributeHandleList, uintptr(unsafe.Pointer(&inherited[0])), uintptr(len(inherited))*unsafe.Sizeof(inherited[0]))
	}
	if err != nil {
		return err
	}
	si.attributes = &attributes[0]

	// Whether Ctrl+C is ignored is passed on to programs that are started, and who started the
	// editor may have had it ignored.
	_, _, _ = procSetConsoleCtrlHandler.Call(0, 0)
	var pi syscall.ProcessInformation
	err = syscall.CreateProcess(name, commandLine, nil, nil, len(inherited) > 0, flags, &env[0], dir, &si.StartupInfo, &pi)
	runtime.KeepAlive(jobs)
	runtime.KeepAlive(inherited)
	if err != nil {
		return &os.PathError{Op: "start", Path: path, Err: err}
	}
	defer syscall.CloseHandle(pi.Thread)
	defer syscall.CloseHandle(pi.Process) // cmd.Process has a handle of its own by then
	if cmd.Process, err = os.FindProcess(int(pi.ProcessId)); err != nil {
		_ = syscall.TerminateProcess(pi.Process, 1)
		return err
	}
	p.root = int(pi.ProcessId)
	return nil
}

func newAttributeList(n uintptr) ([]byte, error) {
	var size uintptr
	_, _, _ = procInitializeProcThreadAttributeList.Call(0, n, 0, uintptr(unsafe.Pointer(&size))) // says how much it takes
	list := make([]byte, max(size, 1))
	if ok, _, err := procInitializeProcThreadAttributeList.Call(uintptr(unsafe.Pointer(&list[0])), n, 0, uintptr(unsafe.Pointer(&size))); ok == 0 {
		return nil, os.NewSyscallError("InitializeProcThreadAttributeList", err)
	}
	return list, nil
}

func setAttribute(list []byte, attribute, value, size uintptr) error {
	if ok, _, err := procUpdateProcThreadAttribute.Call(uintptr(unsafe.Pointer(&list[0])), 0, attribute, value, size, 0, 0); ok == 0 {
		return os.NewSyscallError("UpdateProcThreadAttribute", err)
	}
	return nil
}

// environmentBlock is an environment as CreateProcess takes it: sorted by name.
func environmentBlock(env []string) ([]uint16, error) {
	name := func(kv string) string {
		if i := strings.IndexByte(kv[min(1, len(kv)):], '='); i >= 0 { // names may begin with one
			kv = kv[:i+1]
		}
		return strings.ToUpper(kv)
	}
	env = slices.Clone(env)
	slices.SortStableFunc(env, func(a, b string) int { return strings.Compare(name(a), name(b)) })
	var block []uint16
	for _, kv := range env {
		if strings.IndexByte(kv, 0) >= 0 {
			return nil, syscall.EINVAL
		}
		block = append(append(block, utf16.Encode([]rune(kv))...), 0)
	}
	if len(block) == 0 {
		block = append(block, 0)
	}
	return append(block, 0), nil
}

// Release says that the editor starts no more programs on the terminal. It has nothing to let go of
// here.
func (p *PTY) Release() {}

// Drain waits until what programs have written has been read, when none of those that matter is
// left: done is closed when reading has ended. Programs that still run on the terminal are told
// that it is closed, and end.
func (p *PTY) Drain(done <-chan struct{}) {
	p.closeConsole()
	select {
	case <-done:
	case <-time.After(5 * time.Second): // how long Windows gives a program
	}
}

// closeConsole has the console draw what it has not drawn yet, and end. On some versions of Windows
// this waits until the programs on it have ended.
func (p *PTY) closeConsole() {
	p.mu.Lock()
	console := p.console
	p.console = 0
	p.mu.Unlock()
	if console != 0 {
		go func() { _, _, _ = procClosePseudoConsole.Call(console) }()
	}
}

// Close ends the terminal. A read that waits ends too.
func (p *PTY) Close() error {
	p.closeConsole()
	p.in.Close()
	p.mu.Lock()
	job := p.job
	p.job = 0
	p.mu.Unlock()
	if job != 0 {
		_ = syscall.CloseHandle(job)
	}
	return p.out.Close()
}

// Foreground returns the program that the terminal is busy with: what the one that the editor has
// started, a shell, has itself started last, or that one if there is none. It is 0 if that has ended.
func (p *PTY) Foreground() int {
	p.mu.Lock()
	job, root := p.job, p.root
	p.mu.Unlock()
	ids := jobProcesses(job)
	if len(ids) < 2 && slices.Contains(ids, root) {
		return root // the usual case, at a prompt
	}
	all := make(map[int]process, len(ids))
	for _, id := range ids {
		if one, ok := look(id); ok {
			all[id] = one
		}
	}
	shell, ok := all[root]
	if !ok {
		return 0
	}
	shellName := ProcessName(root)
	for program := shell; ; {
		var newest process
		for id, one := range all {
			if _, ok := all[one.parent]; !ok {
				one.parent = root // who started it has ended: bash starts programs by way of a copy of itself
			}
			// Programs with windows run by themselves: they are not on the console of the shell.
			if id != root && one.parent == program.id && one.console == shell.console && one.started >= max(program.started, newest.started) {
				newest = one
			}
		}
		name := ProcessName(program.id)
		switch {
		case newest.id == 0 && strings.EqualFold(name, shellName):
			return root // a shell in the shell waits at its prompt
		case newest.id == 0:
			return program.id
		case program.id != root && !strings.EqualFold(name, shellName) && !strings.EqualFold(name, "cmd"):
			return program.id // what it starts is its own matter, unless it is there to run a script
		}
		program = newest
	}
}

// Raw reports whether the program on the terminal reads single keys rather than whole lines. A
// console does not tell that to others than the programs on it.
func (p *PTY) Raw() bool { return false }

// Interrupt asks the program in the foreground to stop, or with force ends it, if that is not the
// shell. It returns false where that is up to the key, Ctrl+C, which the console makes a signal of.
func (p *PTY) Interrupt(force, shell bool) bool {
	p.mu.Lock()
	root := p.root
	p.mu.Unlock()
	if pid := p.Foreground(); force && pid != 0 && (pid != root || !shell) {
		KillTree(pid)
		return true
	}
	return false
}

// HangUp closes the terminal, which Windows tells the programs on it. It returns what ends them for
// good, for when they go on. What has no use for the terminal, as it has windows, is not told: it
// goes on when a shell has started it, and is ended when not.
func (p *PTY) HangUp(pid int, shell bool) (stop func()) {
	p.mu.Lock()
	job := p.job
	p.mu.Unlock()
	if root, ok := look(pid); ok && !shell {
		for _, id := range jobProcesses(job) {
			if one, ok := look(id); ok && id != pid && one.console != root.console {
				kill(id)
			}
		}
	}
	p.closeConsole()
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		switch {
		case p.job == 0: // all is over
		case shell:
			kill(pid)
		default:
			_, _, _ = procTerminateJobObject.Call(uintptr(p.job), 1)
		}
	}
}
