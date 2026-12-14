package tui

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
