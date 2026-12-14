package tui

import (
	"fmt"
	"strings"

	"charm-ide/internal/analysis"
	"charm-ide/internal/editor"
)

func (a *App) isDebugMode() bool {
	if a.Vim != nil && a.Vim.Mode == editor.VimDebug {
		return true
	}
	return a.VimMode == editor.VimDebug
}

// EnterDebugMode switches the editor into strictly read-only GDB-style DEBUG mode.
// If no debug session is active yet, it starts one on main() / current target.
func (a *App) EnterDebugMode(targetName string) {
	if a.Debug == nil {
		a.StartDebugger(targetName)
		return
	}
	if a.Vim == nil {
		a.Vim = editor.NewVimState()
	}
	a.Vim.ClearPending()
	a.Vim.Mode = editor.VimDebug
	a.VimMode = editor.VimDebug
	a.HelixLeader = ""
	a.Overlay = OverlayNone
	a.BottomVisible = true
	a.BottomTab = "debugger"
	a.Focus = "editor"
	if buf := a.ActiveBuffer(); buf != nil {
		buf.Anchor = nil
	}
	a.StatusMsg = "DEBUG MODE (read-only) — n:Next · s:Step · o:Out · c:Cont · C:ToCursor · r:Back · b:Brk · m:SetVar · W:Watch · u/d:Stack · p:Print · x:Stop · Hold q:Normal"
}

// ExitDebugMode leaves read-only DEBUG mode back to NORMAL editing mode.
func (a *App) ExitDebugMode(stopSession bool) {
	if a.Vim == nil {
		a.Vim = editor.NewVimState()
	}
	a.Vim.ClearPending()
	a.Vim.Mode = editor.VimNormal
	a.VimMode = editor.VimNormal
	a.HelixLeader = ""
	if stopSession {
		a.closeDebugger()
		a.StatusMsg = "Debugger stopped — returned to NORMAL mode"
	} else {
		a.StatusMsg = "Exited DEBUG mode -> NORMAL (session paused; :dbg or Space d to re-enter)"
	}
}

// syncEditorToActiveDebugFrame jumps the active window to the currently selected debugger stack frame
// while preserving the caller's panel focus (e.g. keeping focus inside the debugger console or variable list).
func (a *App) syncEditorToActiveDebugFrame() {
	if a.Debug == nil {
		return
	}
	prevFocus := a.Focus
	if fr := a.Debug.ActiveFrame(); fr != nil && a.FS.Exists(fr.FilePath) {
		a.OpenFile(fr.FilePath)
		if buf := a.ActiveBuffer(); buf != nil {
			buf.Cursor = editor.Pos{Line: maxInt(0, fr.Line-1), Col: 0}
			buf.Clamp()
			buf.EnsureVisible(a.editorViewportHeight())
			a.syncActiveWindowFromBuffer()
		}
		if prevFocus != "" {
			a.Focus = prevFocus
		}
	}
}

// DebugPrintExpr evaluates an expression or the symbol under the cursor in the active debugger frame (GDB `p`).
func (a *App) DebugPrintExpr(expr string) {
	buf := a.ActiveBuffer()
	expr = strings.TrimSpace(expr)
	if expr == "" && buf != nil {
		expr = analysis.WordAt(buf.Content(), buf.Cursor.Line, buf.Cursor.Col)
	}
	if expr == "" {
		a.StatusMsg = "DEBUG p: move cursor onto a variable or run :print <var>"
		return
	}
	if a.Debug != nil {
		val, typ := a.Debug.EvaluateWatch(expr)
		if val != "<not in scope>" && val != "<no frame>" {
			a.StatusMsg = fmt.Sprintf("(%s) p %s = %s  (%s)", a.Debug.BackendName, expr, val, typ)
			return
		}
		// Also check all frames in the current step for convenient inspection
		if st := a.Debug.CurrentStep(); st != nil {
			for _, fr := range st.Frames {
				for _, v := range fr.Vars {
					if v.Name == expr {
						a.StatusMsg = fmt.Sprintf("(%s) p %s = %s  (%s · frame #%d %s)", a.Debug.BackendName, v.Name, v.Value, v.Type, fr.Index, fr.FuncName)
						return
					}
				}
			}
		}
	}
	if doc := analysis.HoverSymbol(expr, a.Index); doc != nil {
		if a.Debug != nil {
			a.StatusMsg = fmt.Sprintf("(%s) p %s :: %s", a.Debug.BackendName, doc.Name, doc.Signature)
		} else {
			a.StatusMsg = fmt.Sprintf("p %s :: %s", doc.Name, doc.Signature)
		}
		return
	}
	if a.Debug == nil {
		a.StatusMsg = "No debugger is running (Space d starts one)"
		return
	}
	a.StatusMsg = fmt.Sprintf("(%s) p %s = <not in current frame>", a.Debug.BackendName, expr)
}

// handleDebugModeKey handles all keyboard input when VimMode == VimDebug.
// Code is strictly READ-ONLY: navigation works freely, GDB single-char keys drive the debugger, and edit keys are blocked.
func (a *App) handleDebugModeKey(buf *editor.Buffer, raw string) {
	// Leader dispatch inside DEBUG mode (Space and read-only g motions)
	if a.HelixLeader != "" {
		leader := a.HelixLeader
		a.HelixLeader = ""
		if raw == "\x1b" {
			return
		}
		switch leader {
		case "space":
			a.dispatchSpaceLeader(raw)
		case "g":
			switch raw {
			case "g":
				if buf != nil {
					buf.Cursor = editor.Pos{Line: 0, Col: 0}
					buf.Clamp()
					buf.EnsureVisible(a.editorViewportHeight())
				}
			case "e":
				if buf != nil && len(buf.Lines) > 0 {
					buf.Cursor = editor.Pos{Line: len(buf.Lines) - 1, Col: 0}
					buf.Clamp()
					buf.EnsureVisible(a.editorViewportHeight())
				}
			case "j":
				a.PageScroll(1, false)
			case "k":
				a.PageScroll(-1, false)
			case "n", "t":
				a.NextTab(1, false)
			case "p", "T":
				a.PrevTab(1)
			case "d":
				a.GotoDefinition()
			case "r":
				a.OpenFindReferences()
			case "b":
				a.NavigateBack()
			case "h":
				if buf != nil {
					buf.Cursor.Col = 0
					buf.Clamp()
				}
			case "l":
				if buf != nil {
					buf.Cursor.Col = len(buf.Lines[buf.Cursor.Line])
					buf.Clamp()
				}
			case "c", "f", "i":
				a.StatusMsg = "DEBUG mode is read-only — Hold q / Esc to return to NORMAL before editing"
			}
		}
		return
	}

	switch raw {
	// Exit DEBUG mode back to NORMAL (Hold q or Esc)
	case "\x1b":
		a.ExitDebugMode(false)

	// --- GDB-Style Single-Char Debugger Controls (NO F1-F12 keys!) ---
	case "n": // next (step over)
		a.handleDebugAction("over")
	case "s": // step (step into)
		a.handleDebugAction("into")
	case "o": // out / finish (step out)
		a.handleDebugAction("out")
	case "c": // continue
		a.handleDebugAction("continue")
	case "C": // run to cursor line
		a.handleDebugAction("runtocursor")
	case "r": // reverse step (back)
		a.handleDebugAction("back")
	case "b": // break (toggle breakpoint at cursor line)
		if buf != nil {
			a.toggleBreakpoint(buf.FilePath, buf.Cursor.Line+1)
		}
	case "B": // conditional breakpoint modal at cursor line
		a.OpenDebugEval(true, "")
	case "L": // the list of breakpoints
		a.OpenBreakpointsOverlay()
	case "e", "E": // live Evaluate Expression modal
		a.OpenDebugEval(false, "")
	case "m", "M": // mutate variable under cursor (Set Variable Value)
		prefill := ""
		if buf != nil {
			if w := analysis.WordAt(buf.Content(), buf.Cursor.Line, buf.Cursor.Col); w != "" {
				prefill = w + " = "
			}
		}
		a.OpenDebugEval(false, prefill)
	case "W": // arm data watchpoint (break-on-change) on variable under cursor
		if a.Debug != nil && buf != nil {
			if w := analysis.WordAt(buf.Content(), buf.Cursor.Line, buf.Cursor.Col); w != "" {
				a.StatusMsg = a.Debug.AddWatchpoint(w)
			} else {
				a.StatusMsg = "Place cursor on a variable or run :watchpoint <var>"
			}
		}
	case "u": // up call stack frame (caller)
		if a.Debug != nil {
			a.Debug.MoveStackFrame(1)
			a.syncEditorToActiveDebugFrame()
			if fr := a.Debug.ActiveFrame(); fr != nil {
				a.StatusMsg = fmt.Sprintf("(%s) up -> %s", a.Debug.BackendName, fr.Where())
			}
		}
	case "d": // down call stack frame (callee)
		if a.Debug != nil {
			a.Debug.MoveStackFrame(-1)
			a.syncEditorToActiveDebugFrame()
			if fr := a.Debug.ActiveFrame(); fr != nil {
				a.StatusMsg = fmt.Sprintf("(%s) down -> %s", a.Debug.BackendName, fr.Where())
			}
		}
	case "p": // print variable under cursor
		a.DebugPrintExpr("")
	case "w": // watches subview
		if a.Debug != nil {
			a.BottomVisible = true
			a.BottomTab = "debugger"
			a.Debug.ActiveSubView = "watches"
			a.StatusMsg = "Watches"
		}
	case "v": // all vars subview (interactive keyboard-selectable tree list)
		if a.Debug != nil {
			a.BottomVisible = true
			a.BottomTab = "debugger"
			a.Debug.ActiveSubView = "vars"
			a.Focus = "bottom"
			a.ensureDebugVarVisible()
			a.StatusMsg = "Variables list — ↑/↓ select · Enter/→ expand · ← parent · m set · w watch · > console · Esc editor"
		}
	case "t": // threads / goroutines subview
		if a.Debug != nil {
			a.BottomVisible = true
			a.BottomTab = "debugger"
			a.Debug.ActiveSubView = "goroutines"
			a.StatusMsg = "Goroutines and threads"
		}
	case "S": // stack+vars subview
		if a.Debug != nil {
			a.BottomVisible = true
			a.BottomTab = "debugger"
			a.Debug.ActiveSubView = "stack"
			a.StatusMsg = "Call stack and variables"
		}
	case ">", "`": // interactive Delve / GDB / LLDB console REPL
		a.OpenDebugConsole()
	case "x", "Q": // stop debugger & exit DEBUG mode
		a.ExitDebugMode(true)

	// --- Read-Only Code Navigation ---
	case "h", "\x1b[D":
		if buf != nil {
			buf.MoveCursor(0, -1, false)
		}
	case "l", "\x1b[C":
		if buf != nil {
			buf.MoveCursor(0, 1, false)
		}
	case "k", "\x1b[A":
		if buf != nil {
			buf.MoveCursor(-1, 0, false)
		}
	case "j", "\x1b[B":
		if buf != nil {
			buf.MoveCursor(1, 0, false)
		}
	case "0", "^":
		if buf != nil {
			buf.Cursor.Col = buf.FirstNonBlank(buf.Cursor.Line)
			if raw == "0" {
				buf.Cursor.Col = 0
			}
			buf.Clamp()
		}
	case "$":
		if buf != nil && len(buf.Lines) > 0 {
			buf.Cursor.Col = maxInt(0, len(buf.Lines[buf.Cursor.Line])-1)
			buf.Clamp()
		}
	case "G":
		if buf != nil && len(buf.Lines) > 0 {
			buf.Cursor = editor.Pos{Line: len(buf.Lines) - 1, Col: 0}
			buf.Clamp()
		}
	case "g":
		a.HelixLeader = "g"
	case " ":
		a.HelixLeader = "space"
	case ":":
		a.OpenCommandMenu()
	case "f", "F":
		a.ActivateVimperator()
	case "/":
		a.SearchForward = true
		a.Overlay = OverlayFind
		a.OverlayQuery = ""
	case "?":
		a.SearchForward = false
		a.Overlay = OverlayFind
		a.OverlayQuery = ""
	case "N":
		a.JumpFindMatch(1)
	case "K":
		a.ShowHoverDocs()

	// --- Explicit Read-Only Guard on Editing Keys ---
	case "i", "I", "a", "A", "O", "D", "X", "P", "R", "~", ".", "\x7f", "\b", "\x1b[3~":
		a.StatusMsg = "DEBUG mode is read-only — Hold q / Esc for NORMAL mode to edit code"
	}

	if buf != nil {
		a.ensureBufVisible(buf) // the keys above move the cursor line by line
		a.syncActiveWindowFromBuffer()
	}
}
