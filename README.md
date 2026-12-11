# CharmIDE (100% Pure Go · ASM / C / Go / Python)

CharmIDE is a zero-modifier, zero-F-key terminal IDE written completely in pure Go (zero external dependencies) supporting **Assembly (x86-64/ARM64)**, **C**, **Go**, and **Python**. It compiles to:
1. A **single static native Linux x86-64 ELF binary** (`./bin/charm-ide`, also mounted at `/usr/local/bin/charm-ide` in the in-browser shell).
2. A **WebAssembly binary** (`charm-ide.wasm`) running the exact same Go engine inside the browser `xterm.js` terminal.

## Keybindings (Zero F1–F12, Zero Ctrl/Alt/Meta)

- `:` — Unified Command Menu (`:w`, `:q`, `:qa`, `:vsplit`, `:hsplit`, `:only`, `:buffers`, `:debug`, `:run`, `:fmt`, `:zen`, `:font 16`, `:<line#>`)
- `f` / `F` — Goto-Definition Hints (`f`) and Full UI + Split + Code Jump Hints (`F`)
- `Space` — Leader Menu (`Space w` Helix Split Windows, `Space b` Buffer Picker, `Space f` Files, `Space s` Symbols, `Space d` Read-Only DEBUG Mode, `Space r` Run, `Space Z` Zen Mode, `Space +`/`-`/`0` Font Size)
- `g` — Navigation (`gd` Go to Definition, `gr` References, `gb` Jump Back, `gj`/`gk` Page Down/Up, `gn`/`gp` Next/Prev Buffer, `gt`/`gT` Tabs, `gg`/`G` Top/Bottom)
- `u` / `U` — Undo / Redo · `K` Hover Docs · `gc` Toggle Comment · **Hold `a`** (`350ms`) = Autocomplete · **Hold `q`** (`350ms`) = Escape (phone keyboard friendly)
- **DEBUG Mode** (strictly read-only): `n` Next, `s` Step Into, `o` Out, `c` Continue, `r` Reverse Step, `b` Breakpoint, `u`/`d` Stack Up/Down, `p` Print Var/Register, `w`/`v`/`t`/`S` Views, `x` Stop, **Hold `q`** / `Esc` Exit to Normal
