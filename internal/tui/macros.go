package tui

import (
	"fmt"
	"unicode"
)

// Macros, as in Vim: q and a letter records what is typed from then on, q ends it; @ and the
// letter types it again, @@ the one that was played last, a count before it that many times.
// A capital letter adds to what the small one has.

// macroDepthLimit is how deep macros may play each other: one that plays itself would never end.
const macroDepthLimit = 32

// macroKey handles a key of NORMAL or VISUAL mode if it is about macros.
func (a *App) macroKey(raw string) bool {
	v := a.Vim
	if pending := a.macroPending; pending != 0 {
		a.macroPending = 0
		name, more, ok := macroName(raw)
		switch {
		case pending == 'q' && ok:
			a.macroRec, a.macroKeys = name, nil
			if more {
				a.macroKeys = append(a.macroKeys, a.Macros[name]...)
			}
			v.ClearPending()
			a.StatusMsg = fmt.Sprintf("Recording @%c", name)
			a.tip("MACRO", "q", "Stop Recording")
		case pending == '@' && (ok || raw == "@"):
			if raw == "@" {
				name = a.lastMacro
			}
			count := v.EffectiveCount()
			v.ClearPending()
			a.playMacro(name, count)
		default:
			v.ClearPending()
			a.StatusMsg = "A macro is named by a letter"
		}
		return true
	}
	if v.PendingOp != 0 || v.PendingChar != 0 || v.PendingReg || v.PendingTextObj != 0 {
		return false
	}
	switch raw {
	case "q":
		switch {
		case a.macroRec != 0:
			if a.Macros == nil {
				a.Macros = map[rune][]string{}
			}
			a.Macros[a.macroRec] = a.macroKeys
			a.StatusMsg = fmt.Sprintf("Recorded @%c: %d keys", a.macroRec, len(a.macroKeys))
			a.tip("MACRO", "@"+string(a.macroRec), "Play It")
			if a.lastMacro == 0 {
				a.lastMacro = a.macroRec
			}
			a.macroRec, a.macroKeys = 0, nil
		case a.macroDepth == 0:
			a.macroPending = 'q'
		}
		v.ClearPending()
		return true
	case "@":
		a.macroPending = '@'
		return true
	}
	return false
}

// macroName tells which macro a key names, and whether to add to it.
func macroName(raw string) (name rune, more, ok bool) {
	if len(raw) != 1 {
		return 0, false, false
	}
	r := rune(raw[0])
	switch {
	case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		return r, false, true
	case r >= 'A' && r <= 'Z':
		return unicode.ToLower(r), true, true
	}
	return 0, false, false
}

// playMacro types the keys of a macro again, count times.
func (a *App) playMacro(name rune, count int) {
	keys := a.Macros[name]
	switch {
	case name == 0:
		a.StatusMsg = "No macro was played yet"
		return
	case len(keys) == 0:
		a.StatusMsg = fmt.Sprintf("Nothing is recorded in @%c", name)
		return
	case a.macroDepth >= macroDepthLimit:
		a.macroStop = true
		return
	}
	a.lastMacro = name
	a.macroDepth++
	for n := 0; n < count && !a.macroStop; n++ {
		for _, k := range keys {
			if a.handleKey(k); a.macroStop || !a.InIDE {
				break
			}
		}
	}
	if a.macroDepth--; a.macroDepth == 0 && a.macroStop {
		a.macroStop = false
		a.StatusMsg = fmt.Sprintf("Stopped @%c: it plays itself without end", name)
	}
}

// pendingKeys is what the status bar shows of the keys that wait for more: a count, an operator,
// a register, a macro that is being named or recorded.
func (a *App) pendingKeys() string {
	pend := ""
	if a.Vim != nil {
		pend = a.Vim.PendingSummary()
	}
	if a.macroPending != 0 {
		pend += string(a.macroPending)
	}
	if a.foldPending {
		pend += "z"
	}
	if a.macroRec != 0 {
		pend = fmt.Sprintf("rec @%c %s", a.macroRec, pend)
	}
	return pend
}
