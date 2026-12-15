package tui

import "github.com/shabunin/enamisi/internal/ui"

// ThemePalette aliases ui.ThemePalette from the unified TUI component library.
type ThemePalette = ui.ThemePalette

func setRenderSettings(themeName string, tabWidth int) {
	ui.SetRenderSettings(themeName, tabWidth)
}

func currentTheme() ThemePalette {
	return ui.CurrentTheme()
}

func currentTabWidth() int {
	return ui.CurrentTabWidth()
}

func currentTabSpaces() string {
	return ui.CurrentTabSpaces()
}
