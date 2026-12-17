# Enamisi

> **Disclaimer:** a vibe-coded project for personal use, written with an AI coding assistant. It
> does not pretend to be production-grade: it is the editor I study Go, C and assembly in, with
> my own hands and without AI. See [DISCLAIMER.md](DISCLAIMER.md).

![Enamisi: a Go file with its type hints, the project tree, the outline, and the tests that just passed](docs/images/screenshot.png)

A modal terminal IDE for **Go**, **C**, **Python**, and **assembly** (GNU, Go's and NASM), written in pure
Go. It builds to one static binary. Go code is understood by a type checker that runs inside the
editor, C by `clangd` and Python by Jedi if they are installed. The only modules it depends on are
`golang.org/x/tools`, `golang.org/x/mod` and `github.com/kisielk/errcheck`.

## Install

Needs Go 1.26 or newer.

```sh
make build                  # ./bin/enamisi
make install                # ~/.local/bin/enamisi (change with PREFIX=/usr/local)
go install ./cmd/enamisi    # or where Go puts programs, ~/go/bin
go install github.com/shabunin/enamisi/cmd/enamisi@latest
```

Where there is no `make`, as on Windows, `go install` does it.

```sh
enamisi              # open the current directory
enamisi path/to/dir  # open a project
enamisi main.go      # open a file of the project around it, or start a new one
enamisi doctor       # which compilers and debuggers were found
```

Linux is the main platform. The editor is tested on Windows 11 too, in a console and in the window of
Git Bash, and its tests have been run on macOS 15 with an Intel processor.
[docs/platforms.md](docs/platforms.md) tells what differs on both, and what is still to check.

Enamisi runs the real tools, those on your `PATH`, and says so when one is missing: `go`,
`gcc`/`clang`, `clangd`, `make`, `cmake`, `as`/`ld`, `python3` and its Jedi, `git`; `dlv`, `gdb`, or `lldb`
for debugging; `goimports`, `clang-format`, `ruff` or `black` for formatting; `nasm` or `yasm` and
`llvm-objdump` for assembly, if you write it for NASM or for another processor; `gopls` for more
findings in Go, and `govulncheck` for the vulnerabilities that Go code reaches.

## Keys

Modal editing as in Vim: motions, operators, text objects, visual modes (`v`, `V`, and `Ctrl+V`
for a block), registers, `.` repeat, macros, counts. No function keys or modifiers are needed. `:` opens the command menu, which lists every command.

| Key | Action |
|---|---|
| `Space` | Leader menu: files, symbols, buffers, run, debug, Git, settings… |
| `Space l` | Panels: `e` project, `o` outline, `g` Git, `p` problems, `d` debugger, `f` profiler, `t` tests, `T` terminal, `O` output, `j` tasks, `E` editor; `q` closes the pane, `w` window mode, `r` resets the layout |
| `g` | Go to: `gd` definition, `gy` type of the expression, `gr` references, `gI` implementations, `gh` call hierarchy, `g]`/`g[` next/previous reference or place found, `gb` back, `gt`/`gT` tabs |
| `Space /` | Find text in the files of the project; `Space R` replace it, `Space *` find the word under the cursor |
| `f` / `F` | Jump to any code token / any part of the UI by label |
| `K` | Documentation under the cursor |
| `Enter` | Quick actions for the symbol under the cursor: rename, extract, fixes |
| `u` / `U` | Undo / redo |
| `Tab`, `Ctrl+Space`, `Ctrl+N` | Autocomplete while inserting (`Tab` only after a word or a dot); in Go a dot, and in C also an arrow, opens the list by itself (`auto_complete`) |

**Mouse**: a click puts the cursor, a drag selects, a double click takes a word, the wheel scrolls.
The right button opens a menu for what it is pressed on: the quick actions on the text, the same
for a line of the outline or of the problems, on a file or a folder of the sidebar or on a tab
what is done with it, on a row of the Git panel what is done with a change, a branch, a
commit or a stash, and in the terminal Copy and Paste (what is dragged over there is copied as
it is). Rename and Delete type `:mv old new` or `:rm file` for you to read and run with `Enter`;
`:mv` and `:rm` can be typed as well, and take a folder too. A folder that they leave empty is
removed.

**The sidebar is a tree**: a folder is a row, with the number of files it holds while it is
closed, and one that holds nothing but one folder shares its row with it (`cmd/enamisi/`).
A click or `Enter` opens and closes a folder, `l` opens it, `h` closes it or goes up to the
folder of the row. Opening a file opens the folders it is in and puts the selection on it. The
right button on a folder gives New file in it, Rename or move, Delete, Copy its path, and Open
all or Close all folders.

**After `:mv`** the lines of other files that still name the old place are listed, each as it is
and as it would be: a `#include` of C, an `import` or `from … import` of Python (and the name
where the text uses it in full, as in `pkg.util.helper()`), and in Go the imports of a package
whose folder was moved. `Enter` rewrites them all, `Esc` leaves them, a line of the list goes to
its place, and `:moved` shows the list again. Lines are read, no compiler is asked: an
`#include` is looked for as the compiler does (beside the file, then in the `-I` folders), a
Python name from the project folder or its `src/`. Names of one import that go on over several
lines are not taken apart; the line is told instead.

**Find and replace in files** (`Space /`, `Space R`, or `:grep text`) leaves out what `.gitignore` does,
and looks at unsaved files as they are in the editor. Small letters also find capital ones. `Tab` goes to the next field, such as which files to look in (`*.go, !*_test.go`),
and then to the list, where `c`, `w` and `x` switch case, whole words and regular expressions. `Enter`
opens a place; `g]` and `g[` then go from one to the next. When replacing, the list shows what the
lines will be: `Space` leaves one out, `r` replaces it alone and `a` all.

**Terminal** (`Space T`): your login shell on a pseudo-terminal, so that `vim`, `htop` or `tmux` work
in it. `Esc` returns to the editor, or `Ctrl+\` when a full-screen program is running; `PgUp` scrolls
back, `m` in the other panels maximizes them. Programs started with `:run` can be typed into, too:
click Output.

**Debugging** (`Space d`): `n` next, `s` step in, `o` step out, `c` continue or pause, `b` breakpoint,
`p` print, `x` stop. The code is read-only meanwhile, and the program has a terminal in Output.
`:args one "two words"` sets what the program is started with, when it is run and when it is
debugged, and `:env NAME=value` adds to its environment; `:attach 1234` debugs a Go or C program
that runs already, and lets it go on when the debugger is stopped.

Breakpoints are kept with the project, for the next time it is opened, and move with their lines
as the file is edited. `B`, or `:cond i == 5`, gives the breakpoint of the line a condition, in the
language of the program: it stops there only when that holds. `:logpoint i is {i}` makes it tell
that in the console each time the program comes by, with the expressions in braces filled in, and
not stop. `:breakpoints`, or `L` while debugging, lists them all: `Space` turns one off and on
again, `d` removes it, `D` all. In the gutter `●` stops, `◉` stops on a condition, `◇` tells,
`○` is off. The debugger that runs checks them: a condition that it cannot make sense of is
refused, and one set before the program ran stops each time rather than never; a breakpoint on a
line where nothing runs is refused and not marked.

Values are read as far as they are looked at: a pointer in C, an object or a long list in Python
and what a Go pointer or interface holds open when their row is opened, down to any depth, and a
frame far up a deep stack shows its variables when it is chosen. `e` evaluates an expression, which
in Go may call the functions of the program; `Ctrl+W` there, `w` on a variable or `:watch total`
keeps it among the watches, which are shown anew at each stop and kept with the project, until
`:unwatch` or a click on its `✕`. `W`, or `:watchpoint n`, stops the program when a variable
changes, and says what it was and what it has become. After `o` the status line says what the
function returned. A Go program that panics or meets a fatal error stops in its own code, at the
line that brought it, with what it said; a Python program stops where an exception leaves it, and
with `:catch on` where its own code raises one, caught or not. The threads of a Python program are
listed like goroutines, each where it is in the project's code. If a file is changed after the
program was built, the next stop says that its lines may not match.

**Folding**, with the keys of Vim: `za` closes the block that the cursor is on or in, and opens it
again; `zc` closes and `zo` opens, `zM` closes every block of the file that is in no other, `zR`
opens all. A closed block is one line, which says how many lines it holds, and `j`, `k` and the
mouse take it as one; going into it, by a search, a jump or the debugger, opens it. Blocks are told
by their indentation, so it is the same in every language.

**Macros**, as in Vim: `qa` records what is typed into `a`, `q` ends it, `@a` types it again, `@@`
the last one, `5@a` five times; `qA` adds to it. **Coverage** (`:cover`) colours the line numbers
of what was measured in Go, C and Python: green ran, red did not, yellow in part, until the file
is edited or `:cover off`.

**Go** is read the way the compiler reads it. Definitions, references, implementations and the call
hierarchy follow the declaration a name refers to, not its spelling. Completion knows the fields and
methods of the value before the dot, puts what fits the expected type first, and offers packages that
are not imported yet, adding the import when you accept. While you type a call its signature is shown
above the cursor; the types that `:=` leaves out are shown after the line (`inlay_hints`), and names
are colored by what they are (`semantic_highlight`). The packages of a project are loaded in the
background when it is opened, which takes a second or so; until then these features fall back to an
index of names. The documentation of the Go, Python and C that are installed is read once, at the
first start, in the background: a second or two, with the progress in the status line.
`:rescan-docs` reads it again.

**Problems in Go** come from what knows, not from guesses. While you type, the errors are those of
the parser and of the type checker, which are the compiler's; `Enter` fixes the plain ones: a
variable or a label that is not used, a `:=` that declares nothing. When a file is opened or saved,
the analyzers run on its package in the background (`code_inspections`, or `:inspect`): those of
`go vet`, which find likely mistakes such as a nil that is dereferenced or a lock that is copied,
and one that finds functions, methods, types, constants and variables that nothing uses, counting
the uses in tests, in assembly and in files for other platforms. These are warnings. What could be
written in a newer way is a suggestion: a dot in the margin, told on the line the cursor is on,
listed last in Problems and not counted there. Matters of taste are suggested only if asked for
(`style_inspections`): a struct whose fields waste memory in their order (`K` on a struct says how
many bytes it takes and how many of them are padding, and on a field where it lies), a `context.Context` that
is not the first parameter, an error that `fmt.Errorf` formats without `%w`. Generated files and
lines that say `//nolint` are left alone.

**Where a problem is** shows in the code as well as in the margin: what is wrong is underlined in
red, what may be in yellow, and a suggestion on the line the cursor is on. The underline is wavy
in a terminal that is known to draw one (those on VTE, kitty, foot, WezTerm, Ghostty, Alacritty,
Konsole, Windows Terminal, and tmux) and straight in any other; `problem_underline` says `wavy`,
`straight` or `off` instead. The themes that are named after a palette, `tokyo-night`, `gruvbox`,
`catppuccin`, `monokai` and `nord`, have its colours as they are when the terminal says that it
draws 24-bit colour, and the nearest of the 256 otherwise (`true_color`).

**On electronic ink** use the theme `eink` (`:theme eink`): black on white, and grays for what other
themes have colours for. Keywords are bold, types and comments slanted. What stands out from a dark
screen by being bright is dark there, as much as it was bright, in dialogs, in the flame graph and for
the programs in the terminal, whose eight colours are eight different grays. The terminal has to draw
the 256 colours. The spinner and the memory in the status bar move less often, as each change has
the screen draw again.

**The window in focus** has a frame in the colour of the theme, and a thick one with `eink`.
`active_frame` says `thin`, `thick`, `double` or `block`, the boldest, for any theme
(`:set active_frame=thick`, or Settings).

**Errors that nothing looks at** are suggestions (`unhandled_errors`, on at first): a call whose
error is dropped, as `errcheck` finds them, with a fix that says it is left alone on purpose,
`_ = …`. What is ignored by custom is not told of: closing, `fmt.Fprint` to a writer, removing a
file, a deadline on a connection, an answer written to a request, and any call that is put off
with `defer`. Nor are tests. On 27 projects that leaves 905 calls, 795 of them in five projects
that drop the errors of their own functions as a habit: it is a suggestion, and never a problem.

**Functions that nothing reaches** are told of as problems (`unused_functions`, on at first;
`:unused` looks now). It is the algorithm of the Go team's `deadcode`: the whole program is walked
from where it starts, the programs and tests of the module, and what a function calls is reached,
through interfaces and reflection too. What another module can call is where the walk starts as
well: what the packages it can import show, the methods of every type they hand out, and what a
program shows, which may be a plugin. So is what a file names that is not built here, one for
another platform or in assembly. On 29 projects it finds 56 functions, in 13 of them, and each one
that was looked at is dead. It reads everything the module depends on, which takes a second or
two, five for the largest, and one to three gigabytes for that time, so it is done by a process
of its own at a low priority: when a file of the module is first opened and after one is saved, at most once in
fifteen seconds. `enamisi unused [dir]` prints them without the editor.

**Vulnerabilities that the code reaches** are told of as problems too (`vulnerabilities`, on at
first; `:vulncheck` asks now), if `govulncheck` is installed: where the code calls towards a
function that has one, with the version that is free of it, and in `go.mod` at what is required.
One that is in a required module but in no function the code reaches is not told of.
`govulncheck` fetches the list of vulnerabilities from vuln.go.dev, and sends nothing of the
project. It is asked when a module is opened and when its `go.mod` or `go.sum` changes.

**gopls**, if it is installed, adds what its own analyzers find, which are not ours to run:
the checks of staticcheck, parameters that are not used, calls of what is deprecated, each with its
fix. Of staticcheck it is asked for the deeper checks too, which it leaves off by itself: a regular
expression that does not parse, a call that never returns, a value passed to `json.Marshal` that
cannot be written. A value that nothing reads, and what could run faster, are suggestions. It is
asked for nothing else: what code means the editor knows by itself, and what both check
the editor tells. The setting `gopls` says how it is used. `save`, as it is at first: it is
started when a file is opened or saved, tells, and ends, so that it keeps no memory; a check takes
a few seconds, and longer the larger the project, which it reads each time. `live`: it is kept
running and answers in a fraction of a second, for some hundreds of megabytes: it holds a second
copy of what the project means. `off`: not at all.

**Refactorings for Go** (`Enter` lists those that apply): `:inline` a local variable, a call, or on
the declaration of a function all of its calls; `:extract-function name` and `:extract-variable name`
for selected code; `:signature` to change the parameters of a function together with its calls, and
with the methods that implement the same interface; `:implement io.Reader` to add the methods a type
lacks, `:extract-interface Name`, `:fillstruct` for the fields a struct literal leaves out, `:move
file.go` for a declaration with the imports it needs, `:safe-delete` for a declaration that nothing
uses (otherwise it shows what does). Each is checked before it is applied: a change after which the
program would not compile is refused.

**Rename** (`:rename`, or `Enter` on a name) changes what a name refers to and not its namesakes: Go
with the type checker, Python with its syntax tree, C by scope. A rename that would break the program
or change what it does is refused; for C the files are compiled before and after to make sure.

**Tests** (`:test`, `:bench`, `:race`, `:cover`, `:fuzz`, `:flame`): `go test`, pytest or unittest, the
exit status of a C program, `ctest`, `make test`.

**Profiles** (`:flame`, or the Profiler panel) measure CPU time, allocated memory, the waits for locks
or where goroutines wait. For Go there are three things to measure:

- *the program* (`:flame run`, `R`): it runs in Output as ever, with its arguments, and is measured
  in all four ways at once. `r` shows what there is so far while it goes on; the rest comes when it
  ends, is stopped (`x`) or gets Ctrl+C. Nothing has to be added to its source: the file that measures
  is given to `go build` only, with `-overlay`. Before Go 1.23 the last second of a program that ends
  by itself is missing. Measuring slows it down, by a quarter for one that allocates all the time;
- *the tests and benchmarks* of a package (`:flame tests`);
- *a service that runs already* and serves `net/http/pprof`: `:flame :6060`, or
  `:flame https://host/debug/pprof 30s` for another time than 10 seconds.

`:flame` alone takes the benchmarks, or the program if its package has none. C and Python programs are
run without a terminal. One measurement is shown in several ways, `v` goes to the next, and the
function that is selected stays selected:

- *Top*: a table of the functions, by what they take themselves or with all they call (`s`);
- *Graph*: each function once, with arrows to what it calls, as `go tool pprof` chooses them; nothing
  else has to be installed for it. An arrow is dashed where functions between the two are left out.
  `j` follows the most expensive call and `k` goes back, `<` and `>` show fewer functions or more,
  and the window moves with `H`/`L`, `d`/`u`, the wheel (with Shift: aside) or by dragging it.
  `:flame graph 40 1% 0.5%` sets it all: 40 functions at most, each with 1% of the total or more,
  and calls with 0.5%;
- *Flame*: each function below its caller, as wide as its share. `z` gives one the whole width;
- *Tree*: who calls whom, to fold and unfold (`h`/`l`). It is open along the most expensive calls.

`/` finds a function, and `Enter` goes to its source — in Go to the very line that took the most.
`:flame heap tree` chooses both at once, and `:flame tree` shows what was measured already.

**C** is read by `clangd` (Fedora: `dnf install clang-tools-extra`, Debian: `apt install clangd`).
Definitions, references and the call hierarchy then follow what a name stands for, across the
project; completion knows the members of the value before the dot or the arrow and adds the
`#include` that a function needs; signatures, colors and code that the preprocessor leaves out are
shown as in Go, and `K` on a macro shows what it expands to. `Enter` offers the fixes clangd knows
(a missing `;` or header, an unused `#include`) and its refactorings: `:extract-variable name`,
expanding a macro, the missing cases of a `switch`. Without `clangd` all of this falls back to an
index of names.

**Python** is read by Jedi (Fedora: `dnf install python3-jedi`, Debian: `apt install python3-jedi`),
from the project's `.venv` or `venv` too, and from `src`. It infers what a value is: definitions,
references and the call hierarchy follow the very method that is called, completion after a dot
offers what the value has, `K` shows its type and documentation, and calls show their parameters
while they are typed. `gI` on a class lists the classes it extends, nearest first, and those that
extend it, each under the one it extends, whatever name they import it by; on a method, the method
it overrides and those that override it. Without Jedi this falls back to an index of names.

`:extract-function name`, `:extract-variable name` and `:inline` work in Python without Jedi. They
find out what the code reads and changes, what it returns and where errors are handled, and refuse
what would change what the program does: a `break` of a loop outside, a variable that may have no
value yet, an expression evaluated only sometimes, a function inside that needs the old variable.

Python files are checked as they are typed, by Python's own syntax tree: names not defined, imports
and variables not used, a bare `except:`. The checks agree with pyflakes, and keep quiet where a
module gives names away (`__all__`, `import x as x`), where it binds them unseen (`globals()`,
`exec`), and on lines that say `# noqa` or `# pylint: disable=`. Removing an unused import takes
just that name, also from an import over several lines.

**Assembly** is read as what it is: GNU `as`, Go's assembler or NASM, and for the processor that a
name such as `_arm64.s`, a `//go:build` line, the folder or the instructions give. Comments, colors,
completion, `K` and formatting follow that. Each file is checked by its own assembler: `as` for this
machine, `clang --target` for another processor, `go tool asm` with the `go_asm.h` of its package,
and `nasm` or `yasm` if one is installed. `:disasm` shows the machine code.

In a Go package, `gd`, `K`, `gr` and `:rename` lead from `·Add`, `const_N` or `Pair_A` in the assembly
to the Go declaration, and renaming that in Go renames it in the assembly too. `gI` on a function
without a body lists its `TEXT` for each processor, and after a save the `asmdecl` analyzer compares
the arguments the assembly reads with the Go declaration.

**C projects**: with a `CMakeLists.txt` or a `Makefile`, `:make [target]` builds, `:run` and `:debug`
build and start the program that the file belongs to, and `:target` chooses another one. `:cmake
[args]` configures. Diagnostics use the flags that the project is built with.

**Git** (`Space G`): stage files or single hunks, commit, branches, log, stashes, push and pull.
Slow operations run in the background.

### Keys in popups

The keys are told in popups, as the menus of `Space` and `g` are, and not in the status bar:
those of window mode and of DEBUG mode for as long as you are in them, and those of a panel
(Project, Outline, Git, Problems, Tests, Profiler, Output, Debugger, Tasks, Terminal) when it is
given the focus, until the next key. `F1` hides them, or tells them again. Dialogs tell theirs
the same way when they open (Quick Actions, Breakpoints, Find in Files, Call Hierarchy, Local
History, Rename, Evaluate, About, the prompts of Git, the command line, Go to File, Go to
Symbol, Buffers, References, Targets, Search Everywhere, the prompt of `/` and `?`…), also when one opens late, after its
search, and again when what they are at changes their keys, as the list of Find does.

A message that has a key to go on with tells it the same way: "Recording @a" with `q` to stop,
"Move the window to a workspace" with `1-9`, "DEBUG mode is read-only" with `Esc` and `x`. The
popup lasts until the next key, and `F1` hides it at once. Only the jump hints of `f` are told in
the status bar, where they cover none of their labels.

The borders of the panes name no keys either. The editor, which is given the focus all the time,
tells its own only when `F1` is pressed: `Enter` for actions, `f` for hints, `g`, `gd`, `gr`, `K`.

A panel with nothing in it yet tells its keys the same way: the Terminal before its shell starts
(`Enter`), the Debugger before debugging (`Space d`), Git outside a repository (`I`). A workspace
where nothing is open tells the keys that open something for as long as it is empty.

### Notices

When something that ran by itself is done — a build, a program, tests, a profile, slow Git — a
notice says so at the top right: green when it went well, red when it did not. Its button goes
to what it did: Output, Tests, the Profiler, Git, or Problems when the compiler found errors.
`f` gives the button a hint, as it gives every button, so the keys of the hint follow it; `×`
closes it. A notice goes away by itself after 10 seconds, 20 if something failed; at most three
are shown.

### Your own shortcuts

Every key can be given another, or taken away, in `~/.config/enamisi/keys.json` (beside
`config.json`, on Windows in `%APPDATA%\enamisi`; `:keys` makes it and opens it, and it is read
again when it is saved). For each
mode, the keys pressed and what they do instead: other keys of the editor as it has them by
itself, or a command when it starts with `:`, or `<Nop>` for nothing.

```json
{
  "normal": { "H": "gT", "L": "gt", "<C-p>": "<Space>f", "<F5>": ":run" },
  "insert": { "jk": "<Esc>" },
  "window": { "<C-h>": "h", "<C-l>": "l" },
  "panel":  { "q": "<Esc>" },
  "global": { "<F2>": ":wm minimize", "<A-1>": ":ws 1" }
}
```

The modes are `normal`, `insert`, `visual`, `window` (`Space w`), `panel` (Project, Git, the
tools, Tasks), `debug`, `terminal` (before the key goes to the shell) and `global` (all of them
but insert and terminal, where the mode has no shortcut of the same keys). Keys are written as
in Vim: `<C-x>`, `<A-x>`, `<S-Tab>`, `<Space>`, `<CR>`, `<Esc>`, `<BS>`, `<Del>`, `<Up>`,
`<C-Up>`, `<PageUp>`, `<F1>`..`<F12>`, `<lt>` for `<`. Keys that start a longer shortcut wait a
second for the rest, and their menu is shown meanwhile. The menus of keys (`Space`, `g`,
`Space l`) show your shortcuts in them, their keys in blue: one that goes on from the menu's
keys (`<Space>z`), and after a key of the editor yours that do the same (`Find File  <C-p>`).
The popups of window mode, DEBUG mode and the panels have yours too. Where keys are text (a prompt, the character after `r` or `t`, a
register) no shortcut takes them. A project cannot give keys of its own: what a key runs is
yours to say.

### About

`:about` (or a click on the `◆` at the left of the header) tells the build that runs: its
version, the commit it was built from and when it was made, whether it had changes not
committed, the Go it was built with, and where the program, `config.json` and `keys.json` are.
`c` copies the version, `k` opens your shortcuts. `enamisi version` prints the same on one
line. `go build` stamps the commit by itself; a version of your own is given with
`-ldflags "-X github.com/shabunin/enamisi/internal/platform.Version=1.2"`.

## Workspaces

Every panel is a pane of the tiling tree, as an editor window is: Project, Git, Problems,
Debugger, Profiler, Tests, Terminal, Output and Tasks. By default Project and Git are a tabbed
group at the left, and the tools a tabbed group at the bottom; the tabs are drawn in the border
of the pane in front, so no row is lost to them. Click a tab, or `Space l` and its key, to bring
a panel to the front; `[` and `]` go through the tabs of a tool. In window mode (`Space w`)
`H` `J` `K` `L` move the panel out of its group, so that Terminal and Output, say, show side by
side; `q` closes it alone, and `Space l` opens it again in its group.

With the mouse, drag a window by its title or by its tab and drop it on another: in the middle
it becomes a tab of that group, at an edge it goes beside it (a frame shows where). The `▁` of a
title minimizes the box, a whole group of tabs or a window alone, to the header; click it there
to bring it back. A window that floats (`f`) or is minimized comes back exactly where it was:
the same group, the same place among its tabs, the same share.

| In window mode (`Space w`) | |
|---|---|
| `a`, `A` | choose the container above the window, and down again: the next key acts on all of it |
| `i`, `u` | minimize what is chosen; restore the last minimized |
| `x`, then `g` | mark windows (or Alt+click their titles), then unite them in a new tabbed container above them, where the first was; `e` changes its layout |
| `f` | float, and tile back in place |

The same are `:wm parent`, `:wm minimize`, `:wm restore`, `:wm mark` and `:wm unite [splith|splitv|stacked]`.

Every open file has an editor pane of its own too. A file is opened as a tab of the group of
the window that is worked in, or brought to the front where a pane shows it already; `gt` and
`gT` go through the tabs of the group, `3gt` to the third. A split (`:vsplit`, `Space w v`) is
a group of its own beside it, so files can be compared side by side. Closing a pane (`:q`, its
`×`, the menu of its tab) closes its file when no other pane shows it, and refuses while the
file has unsaved changes: `:w` saves, `:q!` loses them. `Space b` lists all the open files.

A workspace is a layout of its own: its panes, how they are tiled, which files its windows
show and where. The open files, the terminals and the debugger are the same in all of them, so
one workspace may be the code beside its tests and another the terminal alone. With more than
one, the header shows them as numbers to click.

| | |
|---|---|
| `:ws 2`, or `Space w` then `2` | show workspace 2; the next free number makes it |
| `:ws new [name]`, `Space w n` | make a workspace: it is empty, as in i3, until `:e` or `Space l` opens something in it |
| `:ws next`, `:ws prev`, `:ws last` (`Space w` then `]`, `[`, `Tab`) | the next, the one before, the one shown before |
| `:ws move 2`, `Space w M 2` | send the window there; this workspace stays shown, as in i3 |
| `:ws name code`, then `:ws code` | name it, and jump by the name |
| `:ws close` | close it: its files stay open |
| `:ws save` | write the layout into the project, as `.enamisi-layout.json`: the project opens with it |
| `:ws load`, `:ws forget` | take the saved layout up again; remove it |

The saved layout holds the workspaces, how the panes of each are tiled (splits with their
shares, tabbed and stacked groups, floating panes), and the file and the place of each editor
window, named from the project folder: it can be kept with the project or left out of it. It is
written only by `:ws save`: it is what the project is to open with, not the last state of the
editor (a session keeps that). A window whose file is gone shows the file that is worked in.

## Sessions: detach and attach

The editor can run as a session, with no terminal of its own, so that no tmux is needed to
leave it running:

```
enamisi -s [path]      start the session of a project, or come back to it
enamisi attach [name]  come back to a session: of this folder's project, or the one named
enamisi sessions       list them: name, attached or not, pid, since when, project
```

In the editor `:detach` gives the terminal back and leaves everything running: the files with
what is not saved, the shells with what runs in them, the debugger. Closing the terminal, or
losing an ssh connection, does the same. `:q` on the last file ends the session, as it ends
the editor. There is one session to a project and one terminal to a session: a second one
that attaches takes it over, and `enamisi -s file` in a project whose session runs opens
the file there. `enamisi config set sessions true` makes every start a session;
`--direct` starts once without one.

From inside a session, `:sessions` (or `Space w S`) lists the sessions that run, with the
one this terminal came from first: `Enter` gives the terminal to it, and the session that is
left runs on. `:session name` goes to one by its name, `:session folder` to the session of
another project, which is started if it does not run, and `:session -` back to where the
terminal came from. The terminal is not left in between.

The editor draws its own screen, so a session keeps no copy of a screen: a terminal that
attaches is drawn anew, at its own size. A key costs the same through a session (0.31 to
0.33 ms either way, measured). A session that is detached still runs its language servers:
`enamisi sessions` shows what is left running. The socket is in a folder of yours alone
(`$XDG_RUNTIME_DIR/enamisi`, on Windows in `%TEMP%`), as who can write to it types into your
shells. On Windows the sessions of a terminal that was started as an administrator are kept
apart from the others: programs without these rights cannot get at them.

## Your files are safe

- Saving replaces a file atomically, and a failed save is always reported.
- `:q` and `:qa` refuse to drop unsaved edits; add `!` to discard them.
- A file changed by another program is never silently overwritten: `:w!` keeps your version, `:e!`
  takes theirs. On Linux, macOS and Windows such changes are noticed at once, elsewhere within two seconds
  for open files and at the next save for the rest.
- Unsaved edits survive a crash or a closed terminal: reopen the file and run `:recover`.
- Every save is kept in local history (`Space H`): the last 30 of a file, and for a month after
  the file is gone. A file of another branch, or of a drive that is not plugged in, is not gone.
- `:rm` deletes only what is named in full and is in the project, and puts the text into local
  history first: `:e` that name and `Space H` bring it back. A folder with files in it takes
  `:rm!`, after the line has told how many they are. One with more than 500 files, or with a Git
  repository in it, is not deleted from here.
- `u` takes back up to 2,000 changes of a file; `U` or `Ctrl+R` redoes them.

## Development

```sh
make check   # gofmt, vet for Linux/macOS/Windows, tests
make race    # tests with the race detector
```

| Package | What is in it |
|---|---|
| `cmd/enamisi` | Terminal setup, input decoding, main loop |
| `internal/tui` | The application: windows, panels, commands, rendering |
| `internal/editor` | Text buffer and the modal (Vim) engine |
| `internal/analysis` | Indexing, diagnostics, completion, rename, refactorings; `Sem` is the one door to all of it |
| `internal/gosem` | The Go engine: packages type-checked in process, and everything asked of them |
| `internal/cbuild` | CMake and make projects |
| `internal/debugger` | Delve, GDB, LLDB, and Python sessions |
| `internal/platform` | Finding tools, processes, pseudo-terminals |
| `internal/term` | Terminal emulation |
| `internal/testrunner` | Tests, benchmarks, coverage, profiling |
| `internal/diagram` | Layout of boxes and arrows, for the graph of calls |
| `internal/vcs` | Git and local history |

All UI state belongs to the main loop. Other goroutines change it only through `App.PostAsync`.

The project index (symbols, run targets, the words of each file) is kept per file and stored in the
user cache directory, so a save re-reads one file and a restart re-reads none. `go list` is not run:
imports are resolved from `go.mod`, `go.work`, `vendor/` and the module cache.

## License

MIT, see [LICENSE](LICENSE). Use it as it is: see [DISCLAIMER.md](DISCLAIMER.md).
