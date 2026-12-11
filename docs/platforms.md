# macOS and Windows: what to check

CharmIDE is developed and tested on Linux. For macOS and Windows it is only known to compile
(`make cross`); nothing below has been run there yet.

## Known not to work

| What | Where | What it takes |
|---|---|---|
| Built-in terminal, typing into a program that runs | macOS | `posix_openpt` and the `TIOCPTY*` ioctls in a `pty_darwin.go` |
| The same | Windows | ConPTY: `CreatePseudoConsole`, `ResizePseudoConsole`; a `pty_windows.go` |
| A terminal for the debugged program | both | follows from the two above; LLDB and `dlv --tty` then need a check |
| `:bench` and profiles of assembly programs | both | they count instructions with `ptrace` on Linux (`trace_linux.go`) |
| Heap and mutex profiles of C programs | both | they wrap functions with the linker's `--wrap` (`native.go`) |
| Noticing at once what other programs change | both | `platform.Watch` uses inotify (`watch_linux.go`); FSEvents or kqueue, `ReadDirectoryChangesW` |

Until then `platform.PTYSupported` is false there, programs run without input, and the terminal says
that it works only on Linux.

## To check on macOS

- [ ] `make test`
- [ ] Raw mode, resizing, mouse, paste in Terminal.app and iTerm2
- [ ] `charm-ide doctor` finds the tools of Xcode and Homebrew; they must be on `PATH`
- [ ] LLDB: start, step, pause (SIGINT), watchpoints, variables; code signing prompts of `debugserver`
- [ ] Which program a C file belongs to (`cbuild/exe.go`): the debug information of Mach-O is in `.o`
      files or a `.dSYM`, which are not read yet. A CMake project does not need it.
- [ ] Coverage of C: `gcov` there is LLVM's
- [ ] The sanitizers of Apple's clang; `-fsanitize=fuzzer` needs the one of Homebrew
- [ ] Assembly: Mach-O syntax, entry point and system calls differ
- [ ] C rename: compiling before and after with Apple's clang
- [ ] The login shell: there are no real users in `/etc/passwd`, so `$SHELL` must be set

## To check on Windows

- [ ] `go test ./...`
- [ ] Raw mode, mouse, paste and resizing in Windows Terminal; resizing is noticed by polling
- [ ] Which shell to start: `UserShell` takes `%COMSPEC%` or `cmd.exe`
- [ ] Stopping a program kills its whole tree (`proc_windows.go`)
- [ ] Pausing the debuggers: they get SIGINT, which Windows does not have
- [ ] Saving: files are replaced without keeping hard links or owners (`atomic_other.go`)
- [ ] Paths: drive letters, backslashes, `CRLF`
- [ ] C: MinGW's `gcc` and `mingw32-make` must be on `PATH`; MSVC is not supported. `cbuild/exe.go`
      reads the DWARF of PE files.
- [ ] Python may be called `py`
