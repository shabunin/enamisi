package tui

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/shabunin/enamisi/internal/config"
	"github.com/shabunin/enamisi/internal/editor"
)

// The user's shortcuts, from keys.json (see config.LoadKeys): keys pressed in a mode are taken
// for other keys of the editor, or for a command. Keys that start a longer shortcut wait for
// the next one, as in Vim, for a second at most: then what they are by themselves is done.

// keyTimeout is how long keys that may start a longer shortcut wait for the rest of it.
const keyTimeout = time.Second

// keysPath is the file of the user's shortcuts.
func (a *App) keysPath() string { return config.KeysPath() }

// loadKeys reads the user's shortcuts again, and tells what could not be read of them.
func (a *App) loadKeys(say bool) {
	a.keyPending = nil
	raw, err := a.FS.ReadFile(a.keysPath())
	if err != nil {
		a.Keys = nil
		if say {
			a.StatusMsg = "No shortcuts of your own"
			a.tip("KEYS", ":keys", "Make "+tildeHome(a.keysPath()))
		}
		return
	}
	km, problems := config.ParseKeymap([]byte(raw))
	a.Keys = km
	n := 0
	for _, bs := range km {
		n += len(bs)
	}
	switch {
	case len(problems) == 1:
		a.StatusMsg = problems[0]
	case len(problems) > 1:
		a.StatusMsg = fmt.Sprintf("%s (and %d more)", problems[0], len(problems)-1)
	case say:
		a.StatusMsg = fmt.Sprintf("Read %d shortcut(s) of your own from %s", n, a.keysPath())
	}
}

// openKeys implements :keys: the file of shortcuts, made with every mode empty if there is
// none; :keys reload reads it again.
func (a *App) openKeys(arg string) {
	if strings.TrimSpace(arg) == "reload" {
		a.loadKeys(true)
		return
	}
	p := a.keysPath()
	if !a.FS.Exists(p) {
		_ = a.FS.MkdirAll(dirOf(p))
		if err := a.FS.WriteFile(p, config.KeysTemplate()); err != nil {
			a.StatusMsg = "Cannot make " + p + ": " + errText(err)
			return
		}
	}
	a.OpenFile(p)
	a.StatusMsg = "Your shortcuts: they are read again when the file is saved"
}

func dirOf(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i > 0 {
		return p[:i]
	}
	return "."
}

// keyMode is the mode that the shortcuts of a key are looked up in, as things are; "" where keys
// are text or the argument of the key before (a prompt, the character after f, a register...),
// which no shortcut takes.
func (a *App) keyMode() string { return a.keyModeOf(false) }

// keyModeOf is keyMode, or with beneath the mode that the menu of a leader (Space, g) was
// opened in.
func (a *App) keyModeOf(beneath bool) string {
	if a.paneHasKeyboard() {
		return "terminal"
	}
	if a.Overlay != OverlayNone || (a.PendingLeader != "" && !beneath) || a.foldPending || a.macroPending != 0 || a.wsMovePending || a.PanelPendingG {
		return ""
	}
	if a.isWindowMode() {
		return "window"
	}
	if a.isDebugMode() {
		return "debug"
	}
	if a.Focus != "editor" {
		return "panel"
	}
	v := a.Vim
	if v == nil {
		return "normal"
	}
	switch v.Mode {
	case editor.VimInsert:
		return "insert"
	case editor.VimVisual, editor.VimVisualLine, editor.VimVisualBlock:
		if v.PendingChar != 0 || v.PendingReg || v.PendingTextObj != 0 {
			return ""
		}
		return "visual"
	}
	if v.PendingOp != 0 || v.PendingChar != 0 || v.PendingReg || v.PendingTextObj != 0 {
		return ""
	}
	return "normal"
}

// bindingsOf are the shortcuts of a mode: its own, and then those of every mode where it has
// none of the same keys.
func (a *App) bindingsOf(mode string) []config.KeyBinding {
	own := a.Keys[mode]
	if mode == "insert" || mode == "terminal" || len(a.Keys["global"]) == 0 {
		return own
	}
	out := slices.Clone(own)
	for _, g := range a.Keys["global"] {
		if !slices.ContainsFunc(own, func(b config.KeyBinding) bool { return slices.Equal(b.Keys, g.Keys) }) {
			out = append(out, g)
		}
	}
	return out
}

// lookupKeys tells whether keys are a shortcut of a mode, and whether they start a longer one.
func (a *App) lookupKeys(mode string, keys []string) (exact *config.KeyBinding, longer bool) {
	bs := a.bindingsOf(mode)
	for i := range bs {
		b := &bs[i]
		switch {
		case slices.Equal(b.Keys, keys):
			exact = b
		case len(b.Keys) > len(keys) && slices.Equal(b.Keys[:len(keys)], keys):
			longer = true
		}
	}
	return exact, longer
}

// applyKeymap takes a key that the user pressed through their shortcuts, and tells whether it
// did: what the key does then is done, or it waits for the next.
func (a *App) applyKeymap(raw string) bool {
	if a.keymapFeeding > 0 || (len(a.Keys) == 0 && len(a.keyPending) == 0) {
		return false
	}
	if len(a.keyPending) == 0 && a.PendingLeader != "" {
		return a.applyInMenu(raw)
	}
	if len(a.keyPending) == 0 {
		mode := a.keyMode()
		if mode == "" {
			return false
		}
		if exact, longer := a.lookupKeys(mode, []string{raw}); exact == nil && !longer {
			return false
		}
	}
	a.keyPending = append(a.keyPending, raw)
	a.resolveKeys(false)
	return true
}

// leaderKeys are the keys that open each menu of keys of the editor.
var leaderKeys = map[string][]string{"space": {" "}, "g": {"g"}, "panels": {" ", "l"}}

// leaderOf is the menu that keys open, or "".
func leaderOf(keys []string) string {
	for name, k := range leaderKeys {
		if slices.Equal(k, keys) {
			return name
		}
	}
	return ""
}

// applyInMenu takes a key pressed in a menu of keys (Space, g, Space l) that, with the keys of
// the menu before it, is a shortcut of the user's or starts one.
func (a *App) applyInMenu(raw string) bool {
	prefix, ok := leaderKeys[a.PendingLeader]
	mode := a.keyModeOf(true)
	if !ok || mode == "" {
		return false
	}
	keys := append(slices.Clone(prefix), raw)
	if leaderOf(keys) != "" { // the key opens a menu of its own: Space l
		return false
	}
	if exact, longer := a.lookupKeys(mode, keys); exact == nil && !longer {
		return false
	}
	a.PendingLeader = ""
	a.keyPending = keys
	a.resolveKeys(false)
	return true
}

// resolveKeys does what the keys that wait are: a whole shortcut, or keys that start none, which
// are done as they are, the next ones looked at again. With final, nothing waits any longer.
func (a *App) resolveKeys(final bool) {
	for len(a.keyPending) > 0 {
		mode := a.keyMode()
		if mode == "" { // a key before made the rest text, or an argument
			keys := a.keyPending
			a.keyPending = nil
			for _, k := range keys {
				a.feedKey(k)
			}
			return
		}
		exact, longer := a.lookupKeys(mode, a.keyPending)
		if longer && !final {
			a.waitForKeys()
			return
		}
		if exact != nil {
			a.keyPending = nil
			a.runBinding(*exact)
			return
		}
		// The longest shortcut at the start, if there is one, else the first key as it is.
		done := false
		for n := len(a.keyPending) - 1; n >= 1 && !done; n-- {
			if b, _ := a.lookupKeys(mode, a.keyPending[:n]); b != nil {
				rest := slices.Clone(a.keyPending[n:])
				a.keyPending = nil
				a.runBinding(*b)
				a.keyPending = rest
				done = true
			}
		}
		if !done {
			first := a.keyPending[0]
			a.keyPending = slices.Clone(a.keyPending[1:])
			a.feedKey(first)
		}
	}
}

// waitForKeys gives keys that start a longer shortcut a second for the rest of it.
func (a *App) waitForKeys() {
	a.keyPendingGen++
	gen := a.keyPendingGen
	time.AfterFunc(keyTimeout, func() {
		a.PostAsync(func() {
			if a.keyPendingGen == gen && len(a.keyPending) > 0 {
				a.flushKeys()
				a.Render()
			}
		})
	})
}

// flushKeys does the keys that wait, as they are now.
func (a *App) flushKeys() { a.resolveKeys(true) }

// runBinding does what a shortcut does: its keys, as the editor has them, or its command.
func (a *App) runBinding(b config.KeyBinding) {
	a.keymapFeeding++
	defer func() { a.keymapFeeding-- }()
	if b.Command != "" {
		a.executeExCommand(b.Command)
		return
	}
	for _, k := range b.Do {
		a.handleKey(k)
	}
}

// feedKey does a key as the editor has it, without the user's shortcuts.
func (a *App) feedKey(raw string) {
	a.keymapFeeding++
	defer func() { a.keymapFeeding-- }()
	a.handleKey(raw)
}

// keyHint is a key of a menu of keys, and what it does; yours when it is the user's shortcut.
type keyHint struct {
	Key, Label string
	Also       string // the user's keys that do the same
	Yours      bool
}

// menuHints are the keys that go on from keys pressed: those of the editor's own menu, if the
// keys open one, with the user's shortcuts in them; title says what the menu is.
func (a *App) menuHints(prefix []string, mode string) (string, []keyHint) {
	title, builtin := builtinMenu(leaderOf(prefix))
	if title == "" {
		title = "KEYS " + config.FormatKeys(prefix)
	}
	return a.mergeHints(title, builtin, prefix, mode)
}

// mergeHints are the editor's own keys that go on from prefix, with the user's shortcuts of a
// mode that do so in them.
func (a *App) mergeHints(title string, builtin []editor.LeaderHint, prefix []string, mode string) (string, []keyHint) {
	var hints []keyHint
	bs := a.bindingsOf(mode)
	for _, h := range builtin {
		kh := keyHint{Key: h.Key, Label: h.Label}
		target := append(slices.Clone(prefix), h.Key)
		var also []string
		for _, b := range bs {
			switch {
			case slices.Equal(b.Keys, target):
				kh.Label, kh.Yours = a.bindingLabel(b), true
			case b.Command == "" && slices.Equal(b.Do, target):
				also = append(also, config.FormatKeys(b.Keys))
			}
		}
		kh.Also = strings.Join(also, " ")
		hints = append(hints, kh)
	}
	for _, b := range bs {
		if len(b.Keys) <= len(prefix) || !slices.Equal(b.Keys[:len(prefix)], prefix) {
			continue
		}
		rest := b.Keys[len(prefix):]
		if len(rest) == 1 && slices.ContainsFunc(builtin, func(h editor.LeaderHint) bool { return h.Key == rest[0] }) {
			continue // in the menu already, as the user's
		}
		key := config.FormatKeys(rest)
		if rest[0] == " " && len(rest) == 1 {
			key = " "
		}
		hints = append(hints, keyHint{Key: key, Label: a.bindingLabel(b), Yours: true})
	}
	return title, hints
}

// builtinMenu is the editor's own menu of keys of a leader.
func builtinMenu(leader string) (title string, hints []editor.LeaderHint) {
	switch leader {
	case "":
		return "", nil
	case "panels":
		for _, k := range panelKeys {
			hints = append(hints, editor.LeaderHint{Key: k.key, Label: k.label})
		}
		return "PANELS (Space l)", append(hints, editor.LeaderHint{Key: "q", Label: "Close This Pane"},
			editor.LeaderHint{Key: "w", Label: "Window Mode"}, editor.LeaderHint{Key: "r", Label: "Reset Layout"})
	}
	return editor.LeaderHintMenu(leader)
}

// bindingLabel says what a shortcut does: the name of what its keys do in a menu of the
// editor, its command, or its keys.
func (a *App) bindingLabel(b config.KeyBinding) string {
	switch {
	case b.Command != "":
		return ":" + b.Command
	case len(b.Do) == 0:
		return "Nothing (<Nop>)"
	}
	if n := len(b.Do) - 1; n >= 1 {
		if leader := leaderOf(b.Do[:n]); leader != "" {
			_, menu := builtinMenu(leader)
			for _, h := range menu {
				if h.Key == b.Do[n] {
					return h.Label
				}
			}
		}
	}
	return config.FormatKeys(b.Do)
}

// pendingHints is the menu of the keys that wait for the rest of a shortcut, where it is
// shown: not while text is typed.
func (a *App) pendingHints() (string, []keyHint) {
	if len(a.keyPending) == 0 {
		return "", nil
	}
	mode := a.keyMode()
	if mode == "" || mode == "insert" || mode == "terminal" {
		return "", nil
	}
	return a.menuHints(a.keyPending, mode)
}

// pendingHintsShown tells whether keys that wait for the rest of a shortcut show its menu.
func (a *App) pendingHintsShown() bool {
	_, hints := a.pendingHints()
	return len(hints) > 0
}
