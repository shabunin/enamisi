package tui

import (
	"fmt"

	"github.com/shabunin/enamisi/internal/editor"
)

// Folding, with the keys of Vim: za closes the block that the cursor is on or in, or opens it if
// it is closed; zc closes, zo opens, zM closes every block of the file that is in no other, zR
// opens all. Blocks are told by their indentation, which the three languages share.

// foldMark is what the first line of a closed fold ends with.
func foldMark(f editor.Fold) string {
	return fmt.Sprintf(" \x1b[48;5;238;38;5;250m ⋯ %d lines \x1b[0m", f.End-f.Start)
}

// foldKey handles a key of NORMAL or VISUAL mode if it is about folds: z and what follows it,
// and the lines up and down, to which a closed fold is one line.
func (a *App) foldKey(buf *editor.Buffer, raw string) bool {
	v := a.Vim
	if a.foldPending {
		a.foldPending = false
		v.ClearPending()
		line := buf.Cursor.Line
		switch raw {
		case "a":
			if _, closed := buf.FoldAt(line); closed {
				buf.OpenFold(line)
				a.StatusMsg = "Opened the fold"
			} else {
				a.closeFold(buf, line)
			}
		case "c":
			a.closeFold(buf, line)
		case "o":
			if buf.OpenFold(line) {
				a.StatusMsg = "Opened the fold"
			} else {
				a.StatusMsg = "No closed fold here"
			}
		case "R":
			buf.OpenAllFolds()
			a.StatusMsg = "Opened all folds"
		case "M":
			a.StatusMsg = fmt.Sprintf("Closed %d folds — zR opens all", buf.CloseAllFolds())
		case "\x1b":
		default:
			a.StatusMsg = "Folds: za toggle · zc close · zo open · zM close all · zR open all"
		}
		return true
	}
	if a.PendingLeader != "" || a.macroPending != 0 || v.PendingOp != 0 || v.PendingChar != 0 || v.PendingReg || v.PendingTextObj != 0 {
		return false
	}
	switch raw {
	case "z":
		a.foldPending = true
		return true
	case "j", "k", "\x1b[B", "\x1b[A":
		if len(buf.Folds) == 0 {
			return false
		}
		down := raw == "j" || raw == "\x1b[B"
		count := v.EffectiveCount()
		v.ClearPending()
		for ; count > 0; count-- {
			from := buf.Cursor.Line
			a.applyVimAction(buf, editor.ProcessVimKey(buf, v, raw))
			// Into a closed fold from above is past it, and from below is to its first line.
			if f, ok := buf.FoldRangeOver(buf.Cursor.Line); ok && buf.Cursor.Line != f.Start {
				if to := f.End + 1; down && to < len(buf.Lines) {
					buf.Cursor.Line = to
				} else if down {
					buf.Cursor.Line = from
				} else {
					buf.Cursor.Line = f.Start
				}
				buf.Clamp()
			}
		}
		return true
	}
	return false
}

func (a *App) closeFold(buf *editor.Buffer, line int) {
	if f, ok := buf.CloseFold(line); ok {
		a.StatusMsg = fmt.Sprintf("Closed %d lines — za opens them", f.End-f.Start)
	} else {
		a.StatusMsg = "Nothing to close here: no line below is indented more"
	}
}

// keepFolds is called before the screen is drawn: the folds are where their lines are now, and
// none hides the cursor.
func (a *App) keepFolds() {
	for _, buf := range a.Buffers {
		if len(buf.Folds) > 0 {
			buf.KeepFolds()
		}
	}
}
