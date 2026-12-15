# Windows and macOS

Enamisi is developed and tested on Linux. On Windows 11 its tests have been run as well, with the tools
that were there: what differs on Windows, and what is still to check, is told below. For macOS it is only
known to compile (`make cross`): nothing has been run there yet.

## Windows

It needs pseudo-consoles, which Windows has since Windows 10 version 1809. It runs in anything that is a
console to programs: Windows Terminal, the plain window of `cmd`, and the window of Git Bash, unless that
has been told to do without one (`MSYS=disable_pcon`): there start `winpty enamisi`.

### What differs

| What | How it is on Windows |
|---|---|
| The C compiler | MinGW's `gcc`, or LLVM's `clang` with the C library and the linker of Visual Studio. `cl.exe` is not used |
| `pthread.h`, `unistd.h` | only MinGW has them |
| Heap and mutex profiles of C | with `clang` the second is of the locks of Windows (`CRITICAL_SECTION`, `SRWLOCK`) and of `mtx_lock` |
| Coverage of C | needs `gcc` and `gcov`, as everywhere |
| Data races | C has no ThreadSanitizer there, and `go test -race` needs `gcc` |
| `:bench` and profiles of assembly | count the program's own instructions, and not those of the libraries that it calls: these run at full speed meanwhile |
| Assembly | has no system calls: it calls `ExitProcess` and the like. Without `as` and `ld`, `clang` does their work |
| LLDB | uses the Python that the editor has found, and does not start without one |
| The shell | the one that the editor was started from, else PowerShell, else `cmd`; the setting `terminal_shell` names another |
| `Esc` in the terminal | goes to a program only if it has taken the whole screen, as `vim` does: whether another reads single keys cannot be seen from outside |
| Stopping a program | ends it and all that it has started at once: there is no signal to ask for it first |
| Saving | a file with hard links, other owners or permissions, or streams is written in place, so that they stay |
| Line ends | a file keeps its `CRLF`, and a new one gets `LF`, as everywhere |
| A session | outlives an ssh connection only if the ssh server lets programs leave its job. From outside it can only be ended by force (`taskkill /F`); `:recover` brings back what was not saved |

### What has not been run there

None of these was installed where the rest was tested:

- [ ] MinGW: `gcc`, `gdb`, `gcov` and `mingw32-make`, which must be on `PATH`. Which program a C file
      belongs to (`cbuild/exe.go`) is read from the DWARF of PE files.
- [ ] CMake projects
- [ ] Jedi, pytest, `ruff` and `black`
- [ ] NASM

Nor have these been tried:

- [ ] Windows Terminal, looked at by a person: the tests use the pseudo-console that it is built on
- [ ] Windows 10
- [ ] Sessions of an administrator, and over ssh
- [ ] Windows on ARM, where instructions are not counted (`trace_other.go`)

## macOS

### Known not to work

| What | What it takes |
|---|---|
| Built-in terminal, typing into a program that runs | `posix_openpt` and the `TIOCPTY*` ioctls in a `pty_darwin.go` |
| A terminal for the debugged program | follows from that; LLDB and `dlv --tty` then need a check |
| `:bench` and profiles of assembly programs | they count instructions with `ptrace` on Linux (`trace_linux.go`) and the debugging interface of Windows (`trace_windows.go`) |
| Heap and mutex profiles of C programs | they wrap functions with the linker's `--wrap` (`native.go`) |
| Noticing at once what other programs change | `platform.Watch` uses inotify (`watch_linux.go`) and `ReadDirectoryChangesW` (`watch_windows.go`); here FSEvents or kqueue |

Until then `platform.PTYSupported` is false there, programs run without input, and the terminal says
that it does not work there.

### To check

- [ ] `make test`
- [ ] Raw mode, resizing, mouse, paste in Terminal.app and iTerm2
- [ ] `enamisi doctor` finds the tools of Xcode and Homebrew; they must be on `PATH`
- [ ] LLDB: start, step, pause (SIGINT), watchpoints, variables; code signing prompts of `debugserver`
- [ ] Which program a C file belongs to (`cbuild/exe.go`): the debug information of Mach-O is in `.o`
      files or a `.dSYM`, which are not read yet. A CMake project does not need it.
- [ ] Coverage of C: `gcov` there is LLVM's
- [ ] The sanitizers of Apple's clang; `-fsanitize=fuzzer` needs the one of Homebrew
- [ ] Assembly: Mach-O syntax, entry point and system calls differ
- [ ] C rename: compiling before and after with Apple's clang
- [ ] The login shell: there are no real users in `/etc/passwd`, so `$SHELL` must be set
