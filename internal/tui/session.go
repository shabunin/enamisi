package tui

import "slices"

// detach implements :detach. The editor that runs as a session lets its terminal go and runs
// on, with its files, its shells and its debugger as they are: `charm-ide attach` comes back
// to it. What is not saved is kept first, as it is when a terminal is lost.
func (a *App) detach() {
	if a.CB.Detach == nil {
		a.StatusMsg = "Not a session: charm-ide -s starts one, which :detach leaves running"
		return
	}
	a.WriteRecoverySoon()
	if !a.CB.Detach() {
		a.StatusMsg = "No terminal is attached"
		return
	}
	a.StatusMsg = "Detached"
}

// openSessionsMenu shows the sessions that are running, to go to one of them: the terminal
// is given to it, and this one runs on. The one that the terminal came from is the first, so
// that two sessions are gone between with the same two keys.
func (a *App) openSessionsMenu() {
	if a.CB.Sessions == nil || a.CB.SwitchSession == nil {
		a.StatusMsg = "Not a session: charm-ide -s starts one, and charm-ide sessions lists them"
		return
	}
	list := a.CB.Sessions()
	slices.SortStableFunc(list, func(x, y SessionEntry) int {
		rank := func(e SessionEntry) int {
			switch {
			case e.Last:
				return 0
			case e.Current:
				return 2
			}
			return 1
		}
		return rank(x) - rank(y)
	})
	var items []menuItem
	for _, e := range list {
		detail := e.Root
		switch {
		case e.Current:
			detail += " — this one"
		case e.Attached:
			detail += " — shown in another terminal, which it is taken from"
		case e.Last:
			detail += " — where this terminal came from"
		}
		items = append(items, menuItem{"Session", e.Name, detail, func() {
			if e.Current {
				a.StatusMsg = "This is the session " + e.Name
				return
			}
			a.switchSession(e.Root)
		}})
	}
	if len(list) < 2 {
		a.StatusMsg = "This is the only session"
		a.tip("SESSIONS", ":session <folder>", "Start Another, and Go to It")
		return
	}
	a.openMenu("sessions", items)
	a.StatusMsg = "Sessions: the one you leave runs on"
	a.tip("SESSIONS", "Enter", "Go to It", ":session <folder>", "Start Another")
}

// switchSession implements `:session <name or folder>`.
func (a *App) switchSession(to string) {
	if a.CB.SwitchSession == nil {
		a.StatusMsg = "Not a session: charm-ide -s starts one, and charm-ide sessions lists them"
		return
	}
	a.WriteRecoverySoon()
	a.StatusMsg = "Going to the session of " + to + "…"
	a.CB.SwitchSession(to, func(why string) {
		a.PostAsync(func() {
			a.StatusMsg = "Not switched: " + why // short: the line is read whole
			a.Render()
		})
	})
}
