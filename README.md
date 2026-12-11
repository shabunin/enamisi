# CharmIDE

A modal terminal IDE for **Go**, **C**, **Python**, and **assembly** (x86-64/ARM64), written in pure
Go with no third-party dependencies. It builds to one static binary.

## Install

Needs Go 1.24 or newer.

```sh
make build      # ./bin/charm-ide
make install    # ~/.local/bin/charm-ide (change with PREFIX=/usr/local)
```

```sh
charm-ide              # open the current directory
charm-ide path/to/dir  # open a project
charm-ide main.go      # open a file of the project around it, or start a new one
charm-ide doctor       # which compilers and debuggers were found
```

Linux is the main platform. The code also compiles for macOS and Windows, but is not tested there:
[docs/platforms.md](docs/platforms.md) lists what to check.

CharmIDE runs the real tools, those on your `PATH`, and says so when one is missing: `go`,
`gcc`/`clang`, `make`, `cmake`, `as`/`ld`, `python3`, `git`; `dlv`, `gdb`, or `lldb` for debugging;
`goimports`, `clang-format`, `ruff` or `black` for formatting.

## Keys

Modal editing as in Vim: motions, operators, text objects, visual modes, registers, `.` repeat,
counts. No function keys or modifiers are needed. `:` opens the command menu, which lists every command.

| Key | Action |
|---|---|
| `Space` | Leader menu: files, symbols, buffers, run, debug, Git, settings… |
| `g` | Go to: `gd` definition, `gr` references, `gb` back, `gt`/`gT` tabs |
| `f` / `F` | Jump to any code token / any part of the UI by label |
| `K` | Documentation under the cursor |
| `Enter` | Quick actions for the symbol under the cursor: rename, extract, fixes |
| `u` / `U` | Undo / redo |
| `Tab`, `Ctrl+Space`, `Ctrl+N` | Autocomplete while inserting (`Tab` only after a word or a dot) |

**Terminal** (`Space T`): your login shell on a pseudo-terminal, so that `vim`, `htop` or `tmux` work
in it. `Esc` returns to the editor, or `Ctrl+\` when a full-screen program is running; `PgUp` scrolls
back, `m` in the other panels maximizes them. Programs started with `:run` can be typed into, too:
click Output.

**Debugging** (`Space d`): `n` next, `s` step in, `o` step out, `c` continue or pause, `b` breakpoint,
`p` print, `x` stop. The code is read-only meanwhile, and the program has a terminal in Output.

**Rename** (`:rename`, or `Enter` on a name) changes what a name refers to and not its namesakes: Go
with the type checker, Python with its syntax tree, C by scope. A rename that would break the program
or change what it does is refused; for C the files are compiled before and after to make sure.

**Tests** (`:test`, `:bench`, `:race`, `:cover`, `:fuzz`, `:flame`): `go test`, pytest or unittest, the
exit status of a C program, `ctest`, `make test`.

**C projects**: with a `CMakeLists.txt` or a `Makefile`, `:make [target]` builds, `:run` and `:debug`
build and start the program that the file belongs to, and `:target` chooses another one. `:cmake
[args]` configures. Diagnostics use the flags that the project is built with.

**Git** (`Space G`): stage files or single hunks, commit, branches, log, stashes, push and pull.
Slow operations run in the background.

## Your files are safe

- Saving replaces a file atomically, and a failed save is always reported.
- `:q` and `:qa` refuse to drop unsaved edits; add `!` to discard them.
- A file changed by another program is never silently overwritten: `:w!` keeps your version, `:e!`
  takes theirs.
- Unsaved edits survive a crash or a closed terminal: reopen the file and run `:recover`.
- Every save is kept in local history (`Space H`).

## Development

```sh
make check   # gofmt, vet for Linux/macOS/Windows, tests
make race    # tests with the race detector
```

| Package | What is in it |
|---|---|
| `cmd/charm-ide` | Terminal setup, input decoding, main loop |
| `internal/tui` | The application: windows, panels, commands, rendering |
| `internal/editor` | Text buffer and the modal (Vim) engine |
| `internal/analysis` | Indexing, diagnostics, completion, rename, refactorings |
| `internal/cbuild` | CMake and make projects |
| `internal/debugger` | Delve, GDB, LLDB, and Python sessions |
| `internal/platform` | Finding tools, processes, pseudo-terminals |
| `internal/term` | Terminal emulation |
| `internal/testrunner` | Tests, benchmarks, coverage, profiling |
| `internal/vcs` | Git and local history |

All UI state belongs to the main loop. Other goroutines change it only through `App.PostAsync`.
