# Windows and macOS

Enamisi is developed and tested on Linux. On Windows 11 its tests have been run as well, with the tools
that were there, and on macOS 15 with an Intel processor, with the tools of Xcode: what differs on each,
and what is still to check, is told below.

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

It needs the command line tools of Xcode (`xcode-select --install`) for C and assembly. What comes from
Homebrew must be on `PATH`; `enamisi doctor` tells what was found.

### What differs

| What | How it is on macOS |
|---|---|
| Changes by other programs | are told by `kqueue`, which needs every watched file and folder held open: at most 8192, folders first. Of files beyond that, a change written in place is noticed within two seconds |
| Folders behind a link | as `/tmp` and `/var` are: compilers and `clangd` name files by where they are, and the editor gives them back the name the project was opened by |
| Names that differ in small and capital letters only | are of one file on most disks: `:mv` gives it the other spelling |
| The login shell | comes from `$SHELL`, else from the directory service (`dscl`) |
| Which program a C file belongs to | is read from what the linker notes for debuggers, or from a `.dSYM` next to the program |
| Coverage of C | works with the `gcov` of Xcode, which is LLVM's |
| Heap and mutex profiles of C | the program is compiled to call the functions that measure, as the linker has no `--wrap`: calls from assembly are not counted |
| Callees in the call hierarchy of C | are found by the names in a function, as `clangd` tells of them only since version 20: a function that is only mentioned counts too |
| Crashes in LLDB | are told as `EXC_BAD_ACCESS at 0x0`, and not as a signal |
| Assembly | a name of C has one more underscore: a program begins at `_main`, or at `_start` without the C library. The system calls differ too |
| Missing and unused headers of C | the headers of the system bring in more than elsewhere: `<stdlib.h>` has `uint8_t` too, and an unused `<string.h>` is not told of |

### Known not to work

| What | What it takes |
|---|---|
| `:bench` and profiles of assembly programs | they count instructions with `ptrace` on Linux (`trace_linux.go`) and the debugging interface of Windows (`trace_windows.go`); here a program needs an entitlement for that |

### To check

None of these was installed where the rest was tested: Jedi, `ruff`, `black`, `clang-format`, NASM, `gdb`.
Nor have these been tried:

- [ ] Macs with an Apple processor: for them it is only known to compile
- [ ] Mouse and paste in Terminal.app and iTerm2, looked at by a person
- [ ] `-fsanitize=fuzzer`, which Apple's clang does not have: it takes the one of Homebrew
- [ ] Code signing prompts of `debugserver`, where developer mode is off
