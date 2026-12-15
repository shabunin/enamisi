package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"charm-ide/internal/config"
	"charm-ide/internal/platform"
	"charm-ide/internal/ui"
)

// OpenAbout shows what the editor is, and the build of it that runs: :about.
func (a *App) OpenAbout() {
	a.HelixLeader = ""
	a.Overlay = OverlayAbout
}

// aboutRows are the lines of About: a name, and what it is.
func (a *App) aboutRows() [][2]string {
	b := platform.BuildInfo()
	commit := "not known: built outside its repository"
	if b.Revision != "" {
		commit = b.Short()
		if !b.Time.IsZero() {
			commit += " · " + b.Time.Local().Format("2006-01-02 15:04")
		}
		if b.Modified {
			commit += " · with changes not committed"
		}
	}
	program, _ := os.Executable()
	n := 0
	for _, bs := range a.Keys {
		n += len(bs)
	}
	keys := tildeHome(config.KeysPath())
	if n > 0 {
		keys += fmt.Sprintf(" · %d of your own", n)
	}
	return [][2]string{
		{"Version", b.Version},
		{"Commit", commit},
		{"Go", b.Go + " · " + b.Target},
		{"Program", tildeHome(program)},
		{"Settings", tildeHome(config.GlobalPath())},
		{"Shortcuts", keys},
	}
}

func tildeHome(p string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(p, home+string(filepath.Separator)) {
		return "~" + p[len(home):]
	}
	return p
}

func (a *App) renderAboutOverlay() string {
	rows := a.aboutRows()
	w := 64 // as wide as its lines are, as far as the screen goes
	for _, r := range rows {
		w = maxInt(w, ui.VisibleWidth(r[1])+15)
	}
	w = minInt(w, a.Cols-4)
	h := len(rows) + 7
	x := (a.Cols - w) / 2
	y := maxInt(1, (a.Rows-h)/2)
	var out strings.Builder
	a.renderModal(&out, x, y, w, h, " About ", func(innerW, innerH int) []string {
		center := func(s string) string {
			return strings.Repeat(" ", maxInt(0, (innerW-ui.VisibleWidth(s))/2)) + s
		}
		lines := []string{
			center("\x1b[1;38;5;220mCharmIDE\x1b[0m"),
			center("\x1b[38;5;248ma modal terminal IDE for Go, C, Python and assembly\x1b[0m"),
			"",
		}
		for _, r := range rows {
			lines = append(lines, ui.FitANSI(fmt.Sprintf(" \x1b[38;5;81m%-10s\x1b[0m \x1b[38;5;252m%s\x1b[0m", r[0], r[1]), innerW))
		}
		for len(lines) < innerH-1 {
			lines = append(lines, "")
		}
		return append(lines, " \x1b[38;5;245mc copy the version · k your shortcuts · Esc close\x1b[0m")
	})
	return out.String()
}

func (a *App) handleAboutKey(raw string) {
	switch raw {
	case "c", "y":
		v := "charm-ide " + platform.BuildInfo().String()
		if a.CB.CopyClip != nil {
			a.CB.CopyClip(v)
		}
		a.StatusMsg = "Copied: " + v
	case "k":
		a.Overlay = OverlayNone
		a.openKeys("")
	case "q", "\r", "\n", "\x1b":
		a.Overlay = OverlayNone
	}
}
