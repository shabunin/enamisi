package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/config"
	"github.com/shabunin/enamisi/internal/debugger"
	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/fuzzy"
	"github.com/shabunin/enamisi/internal/testrunner"
	"github.com/shabunin/enamisi/internal/ui"
	"github.com/shabunin/enamisi/internal/vcs"
)

// settingsOrigin is what a save needs to write to the user's file only what the user changed,
// and never what the project's .enamisi.json sets.
type settingsOrigin struct {
	global      config.Config // the defaults and the user's own file, without the project's
	loaded      config.Config // Settings as they were when last read or saved
	projectKeys []string      // the settings .enamisi.json sets
}

// loadAndApplyConfig reads global + optional project-local config files and applies them to App.
func (a *App) loadAndApplyConfig(applyLayout bool) config.LoadResult {
	res := config.Load(a.ProjectRoot)
	a.Settings = res.Config
	a.ConfigPath = res.GlobalPath
	a.ProjectConfigLoaded = res.ProjectLoaded
	a.applyConfig(applyLayout)
	a.settingsOrigin = &settingsOrigin{global: res.Global, loaded: a.Settings, projectKeys: res.ProjectKeys}
	a.loadKeys(false)
	return res
}

// applyConfig propagates all settings into live rendering, editor, layout, and debugger subsystems.
func (a *App) applyConfig(applyLayout bool) {
	a.Settings.Normalize()
	setRenderSettings(a.Settings.Theme, a.Settings.TabWidth)
	a.applyTerminal()
	debugger.PreferredBackend = a.Settings.PreferDebugger

	if applyLayout {
		a.SidebarVisible = a.Settings.ShowSidebar
		a.BottomVisible = a.Settings.ShowBottomPanel
		a.SidebarWidth = a.Settings.SidebarWidth
		a.BottomHeight = a.Settings.BottomHeight
	}

	if !a.Settings.LiveDiagnostics {
		a.Diagnostics = make(map[string][]analysis.Diagnostic)
	}
}

// saveConfig writes to the persistent user config file the settings changed since they were
// last read or saved. The project's .enamisi.json is never written: it is often in the
// repository, and what it sets must not become the user's setting for every project.
func (a *App) saveConfig() error {
	if a.ConfigPath == "" {
		a.ConfigPath = config.GlobalPath()
	}
	o := a.settingsOrigin
	if o == nil {
		// Nothing was read yet, so the files as they are now are taken for what was loaded:
		// the user's file keeps all that Settings do not change.
		res := config.Load(a.ProjectRoot)
		o = &settingsOrigin{global: res.Global, loaded: res.Config, projectKeys: res.ProjectKeys}
	}
	global := config.Changed(o.global, o.loaded, a.Settings)
	global.Normalize()
	err := config.Save(a.ConfigPath, global)
	if err != nil {
		return err
	}
	a.settingsOrigin = &settingsOrigin{global: global, loaded: a.Settings, projectKeys: o.projectKeys}
	// Keep MemFS tests in sync if running against an in-memory FS
	if a.FS != nil && !a.FS.IsOS() {
		if data, merr := json.MarshalIndent(global, "", "  "); merr == nil {
			_ = a.FS.WriteFile(a.ConfigPath, string(data)+"\n")
		}
	}
	return nil
}

// resetSettings puts every setting back to its default, in the session and in the user's file.
// The user's file is made the defaults whole, not key by key: a setting that the project's file
// happens to set to its default did not change in the session, and would be left as it was.
func (a *App) resetSettings() {
	a.Settings = config.Default()
	a.applyConfig(true)
	var projectKeys []string
	if a.settingsOrigin != nil {
		projectKeys = a.settingsOrigin.projectKeys
	}
	a.settingsOrigin = &settingsOrigin{global: config.Default(), loaded: a.Settings, projectKeys: projectKeys}
	_ = a.saveConfig()
}

// projectSetsNote tells, for the status line, that the project's .enamisi.json sets key, so
// that what the user saved does not hold in this project once the settings are read again.
func (a *App) projectSetsNote(key string) string {
	if a.settingsOrigin == nil || !slices.Contains(a.settingsOrigin.projectKeys, key) {
		return ""
	}
	return " · this project's .enamisi.json sets it, and wins here on reload"
}

// reloadConfig reloads global + project config from disk and applies all changes live.
func (a *App) reloadConfig() {
	res := a.loadAndApplyConfig(true)
	if res.Err != nil {
		a.StatusMsg = "Config error: " + res.Err.Error()
		return
	}
	if a.Settings.LiveDiagnostics {
		a.reanalyzeActive()
	}
	if buf := a.ActiveBuffer(); buf != nil {
		a.ensureBufVisible(buf)
	}
	src := shortenConfigPath(a.ConfigPath)
	if a.ProjectConfigLoaded {
		src += " + .enamisi.json"
	}
	a.StatusMsg = fmt.Sprintf("Reloaded settings (%s) · theme=%s", src, a.Settings.Theme)
}

// reloadConfigFromBuffer hot-reloads settings right after saving config.json or .enamisi.json in the editor.
func (a *App) reloadConfigFromBuffer(filePath, content string) {
	if a.FS != nil && !a.FS.IsOS() {
		// In-memory filesystem test mode: parse directly from buffer content
		cfg := a.Settings
		if err := json.Unmarshal([]byte(content), &cfg); err != nil {
			a.StatusMsg = "Config JSON parse error: " + err.Error()
			return
		}
		cfg.Normalize()
		a.Settings = cfg
		a.applyConfig(true)
		if a.Settings.LiveDiagnostics {
			a.reanalyzeActive()
		}
		a.StatusMsg = fmt.Sprintf("Applied %s live · theme=%s ✓", path.Base(filePath), a.Settings.Theme)
		return
	}
	res := a.loadAndApplyConfig(true)
	if res.Err != nil {
		a.StatusMsg = "Config JSON error: " + res.Err.Error()
		return
	}
	a.applyConfig(true)
	if a.Settings.LiveDiagnostics {
		a.reanalyzeActive()
	}
	a.StatusMsg = fmt.Sprintf("Saved & applied %s live · theme=%s ✓", path.Base(filePath), a.Settings.Theme)
}

// isConfigFilePath returns true if fp refers to the user config.json or a project .enamisi.json.
func (a *App) isConfigFilePath(fp string) bool {
	if fp == "" {
		return false
	}
	if a.ConfigPath != "" && filepath.Clean(fp) == filepath.Clean(a.ConfigPath) {
		return true
	}
	base := path.Base(strings.ReplaceAll(fp, "\\", "/"))
	return base == ".enamisi.json" || base == config.OldProjectFile
}

// OpenSettings opens the interactive Settings TUI modal (:settings / Space ,).
func (a *App) OpenSettings() {
	if a.ConfigPath == "" {
		a.ConfigPath = config.GlobalPath()
	}
	a.Overlay = OverlaySettings
	a.SettingsFilter = ""
	a.SettingsFiltering = false
	a.SettingsIdx = 0
	a.SettingsScroll = 0
	a.PendingLeader = ""
	a.StatusMsg = "Settings"
}

// OpenConfigFile creates the persistent config.json if needed and opens it in the editor.
func (a *App) OpenConfigFile() {
	p := a.ConfigPath
	if p == "" {
		p = config.GlobalPath()
		a.ConfigPath = p
	}
	if a.FS != nil && a.FS.IsOS() {
		if _, err := os.Stat(p); os.IsNotExist(err) {
			// Made as a save makes it: with the user's settings only, not the project's.
			if serr := a.saveConfig(); serr != nil {
				a.StatusMsg = "Could not create config file: " + serr.Error()
				return
			}
		}
	} else if a.FS != nil && !a.FS.Exists(p) {
		_ = a.saveConfig()
	}
	a.Overlay = OverlayNone
	a.OpenFile(p)
	a.StatusMsg = "Editing " + shortenConfigPath(p)
	a.tip("SETTINGS", ":w", "Save, and They Take Effect")
}

// ensureBufVisible scrolls the active buffer honoring the user's configured scroll_off margin.
func (a *App) ensureBufVisible(buf *editor.Buffer) {
	if buf == nil {
		return
	}
	buf.EnsureVisibleWithMargin(a.editorViewportHeight(), a.Settings.ScrollOff)
}

// composeGutterMark builds the 1-cell status mark (▶ debug line, ● breakpoint, ◉ one with a condition, ◇ one that tells and does not stop,
// ○ one that is off, ◆ bookmark, ! error, ▲ warning, · suggestion)
// plus the real Git diff bar (green ▎ added, cyan ▎ modified, red ▾ deleted) in the separator column.
func (a *App) composeGutterMark(filePath string, lineNum, debugActiveLine int, diagByLine map[int]analysis.Diagnostic) string {
	if lineNum == debugActiveLine {
		return "\x1b[1;38;5;226m▶\x1b[0m"
	}
	if on, there := a.Breakpoints[filePath][lineNum]; there {
		mark, _ := breakpointMark(on, a.BreakpointConds[filePath][lineNum], a.BreakpointLogs[filePath][lineNum])
		return mark
	}
	if a.hasBookmarkAt(filePath, lineNum) {
		return "\x1b[1;38;5;220m◆\x1b[0m"
	}
	if d, ok := diagByLine[lineNum]; ok {
		switch d.Severity {
		case analysis.SevError:
			return "\x1b[1;38;5;196m!\x1b[0m"
		case analysis.SevInfo:
			return "\x1b[38;5;244m·\x1b[0m" // a suggestion: there, but quiet
		}
		return "\x1b[38;5;214m▲\x1b[0m"
	}
	return " "
}

func (a *App) gitGutterSeparator(filePath string, lineNum int) string {
	if a.GitSigns != nil {
		if m := a.GitSigns[filePath]; m != nil {
			switch m[lineNum] {
			case vcs.SignAdded:
				return "\x1b[1;38;5;114m▎\x1b[0m"
			case vcs.SignModified:
				return "\x1b[1;38;5;81m▎\x1b[0m"
			case vcs.SignDeleted:
				return "\x1b[1;38;5;203m▾\x1b[0m"
			}
		}
	}
	return "\x1b[38;5;238m│\x1b[0m"
}

// formatGutter renders the editor gutter honoring Settings.LineNumbers ("absolute", "relative", "hybrid", "off"),
// real Git diff signs, and the active color theme. Returns (styledGutter, visibleWidth).
func (a *App) formatGutter(lineIdx, cursorLine int, gutterMark string, isActiveWin, isDebugMode bool) (string, int) {
	return a.formatGutterCover(a.ActiveFile, lineIdx, cursorLine, gutterMark, isActiveWin, isDebugMode, 0)
}

// formatGutterCover is formatGutter with the line number coloured by whether the line ran when
// the coverage was measured: green if it did, red if not, yellow if a part of it did.
func (a *App) formatGutterCover(filePath string, lineIdx, cursorLine int, gutterMark string, isActiveWin, isDebugMode bool, cover testrunner.Cover) (string, int) {
	th := currentTheme()
	mode := a.Settings.LineNumbers
	sep := a.gitGutterSeparator(filePath, lineIdx+1)
	if mode == "off" {
		return fmt.Sprintf("%s %s ", gutterMark, sep), 4
	}

	lineNum := lineIdx + 1
	displayNum := lineNum
	switch mode {
	case "relative":
		diff := lineIdx - cursorLine
		if diff < 0 {
			diff = -diff
		}
		displayNum = diff
	case "hybrid":
		if lineIdx == cursorLine {
			displayNum = lineNum
		} else {
			diff := lineIdx - cursorLine
			if diff < 0 {
				diff = -diff
			}
			displayNum = diff
		}
	}

	lnColor := th.LineNumDim
	if lineIdx == cursorLine {
		if isActiveWin {
			if isDebugMode {
				lnColor = "\x1b[1;38;5;214m"
			} else {
				lnColor = th.LineNumActive
			}
		} else {
			lnColor = "\x1b[38;5;250m"
		}
	}
	switch cover {
	case testrunner.Ran:
		lnColor = "\x1b[38;5;71m"
	case testrunner.Missed:
		lnColor = "\x1b[38;5;167m"
	case testrunner.Ran | testrunner.Missed:
		lnColor = "\x1b[38;5;179m"
	}
	if cover != 0 && lineIdx == cursorLine {
		lnColor = "\x1b[1m" + lnColor
	}
	return fmt.Sprintf("%s%s%4d\x1b[0m %s ", gutterMark, lnColor, displayNum, sep), 8
}

// coverOf tells whether a line of a buffer ran when the coverage was measured.
func (a *App) coverOf(buf *editor.Buffer, lineNum int) testrunner.Cover {
	return a.Coverage[buf.FilePath][lineNum]
}

// keepCoverage forgets what was measured of a file once its lines are no longer what they were
// then: the numbers would be of other lines.
func (a *App) keepCoverage() {
	for file := range a.Coverage {
		buf := a.Buffers[file]
		if buf == nil {
			continue
		}
		if was, seen := a.coverLines[file]; !seen {
			a.coverLines[file] = slices.Clone(buf.Lines)
		} else if !editor.SameLines(was, buf.Lines) {
			delete(a.Coverage, file)
			delete(a.coverLines, file)
		}
	}
}

// zenGutterWidth returns the visible width of the minimal Zen Mode line-number gutter.
func (a *App) zenGutterWidth() int {
	if a.Settings.LineNumbers == "off" {
		return 2
	}
	return 8
}

// formatZenGutter renders the minimal Zen Mode gutter honoring Settings.LineNumbers
// ("absolute", "relative", "hybrid", "off") and the active color theme.
func (a *App) formatZenGutter(lineIdx, cursorLine int) (string, int) {
	mode := a.Settings.LineNumbers
	if mode == "off" {
		return "  ", 2
	}
	th := currentTheme()
	lineNum := lineIdx + 1
	displayNum := lineNum
	switch mode {
	case "relative":
		diff := lineIdx - cursorLine
		if diff < 0 {
			diff = -diff
		}
		displayNum = diff
	case "hybrid":
		if lineIdx == cursorLine {
			displayNum = lineNum
		} else {
			diff := lineIdx - cursorLine
			if diff < 0 {
				diff = -diff
			}
			displayNum = diff
		}
	}
	lnColor := th.LineNumDim
	if lineIdx == cursorLine {
		lnColor = th.LineNumActive
	}
	return fmt.Sprintf(" %s%4d\x1b[0m   ", lnColor, displayNum), 8
}

// executeSetCommand implements `:set [key[=value] | key value | key? | all]`.
func (a *App) executeSetCommand(arg string) {
	trimmed := strings.TrimSpace(arg)
	if trimmed == "" || trimmed == "all" {
		a.OpenSettings()
		return
	}

	// Query syntax: `:set theme?` or `:set rnu?`
	if strings.HasSuffix(trimmed, "?") {
		key := strings.TrimSuffix(trimmed, "?")
		canon, _ := config.CanonicalKey(key)
		if val, ok := a.Settings.GetString(canon); ok {
			a.StatusMsg = fmt.Sprintf("%s = %s  (%s)", canon, val, shortenConfigPath(a.ConfigPath))
		} else {
			a.StatusMsg = fmt.Sprintf("Unknown setting %q", key)
		}
		return
	}

	// Parse `key=val`, `key:val`, `key val`, or bare boolean/Vim flag (`rnu`, `noet`, `format_on_save`)
	var rawKey, rawVal string
	if eq := strings.IndexAny(trimmed, "=:"); eq > 0 {
		rawKey = strings.TrimSpace(trimmed[:eq])
		rawVal = strings.TrimSpace(trimmed[eq+1:])
	} else {
		fields := strings.Fields(trimmed)
		rawKey = fields[0]
		if len(fields) > 1 {
			rawVal = strings.Join(fields[1:], " ")
		}
	}

	key, val, err := a.Settings.SetByKey(rawKey, rawVal)
	if err != nil {
		a.StatusMsg = "set: " + err.Error()
		return
	}
	a.applySettingSideEffect(key)
	if serr := a.saveConfig(); serr != nil {
		a.StatusMsg = fmt.Sprintf("%s = %s (applied, save failed: %v)", key, val, serr)
		return
	}
	a.StatusMsg = fmt.Sprintf("%s = %s ✓ (saved)", key, val) + a.projectSetsNote(key)
}

func (a *App) applySettingSideEffect(key string) {
	switch key {
	case "theme", "tab_width":
		setRenderSettings(a.Settings.Theme, a.Settings.TabWidth)
	case "problem_underline", "true_color":
		a.applyTerminal()
	case "scroll_off":
		if buf := a.ActiveBuffer(); buf != nil {
			a.ensureBufVisible(buf)
		}
	case "show_sidebar":
		a.SidebarVisible = a.Settings.ShowSidebar
		if !a.SidebarVisible && (a.Focus == "explorer" || a.Focus == "outline" || a.Focus == "git") {
			a.Focus = "editor"
		}
	case "show_bottom_panel":
		a.BottomVisible = a.Settings.ShowBottomPanel
		if !a.BottomVisible && a.Focus == "bottom" {
			a.Focus = "editor"
		}
	case "sidebar_width":
		a.SidebarWidth = a.Settings.SidebarWidth
	case "bottom_height":
		a.BottomHeight = a.Settings.BottomHeight
	case "live_diagnostics":
		if a.Settings.LiveDiagnostics {
			a.reanalyzeActive()
		} else {
			a.Diagnostics = make(map[string][]analysis.Diagnostic)
		}
	case "prefer_debugger":
		debugger.PreferredBackend = a.Settings.PreferDebugger
	case "unused_functions", "vulnerabilities":
		a.moduleChecksChanged()
	case "unhandled_errors":
		a.vetChecked = nil // every file is looked at again when it is opened
		a.scheduleGoVet(a.ActiveFile)
	case "gopls":
		// What it found goes with it, and is asked for again in the new way.
		if a.Settings.Gopls != analysis.GoplsLive {
			analysis.StopGopls()
		}
		theirs := func(d analysis.Diagnostic) bool { return strings.HasPrefix(d.Code, "GOPLS-") }
		for fp, v := range a.VetDiagnostics {
			v.diags = slices.DeleteFunc(slices.Clone(v.diags), theirs)
			a.VetDiagnostics[fp] = v
		}
		for fp, list := range a.Diagnostics {
			a.Diagnostics[fp] = slices.DeleteFunc(slices.Clone(list), theirs)
		}
		a.vetChecked = nil // every file is looked at again when it is opened
		a.scheduleGoVet(a.ActiveFile)
	}
}

func (a *App) filteredSettingSpecs() []config.SettingSpec {
	all := config.Specs()
	q := strings.TrimSpace(a.SettingsFilter)
	if q == "" {
		return all
	}
	type scoredSpec struct {
		spec  config.SettingSpec
		score int
	}
	var scored []scoredSpec
	for _, sp := range all {
		rLabel := fuzzy.ScoreFields(q, sp.Label, sp.Description, sp.Category)
		rKey := fuzzy.ScoreFields(q, sp.Key, sp.Description, sp.Category)
		best := rLabel
		if rKey.Matched && (!best.Matched || rKey.Score > best.Score) {
			best = rKey
		}
		if best.Matched {
			scored = append(scored, scoredSpec{spec: sp, score: best.Score})
		}
	}
	sort.SliceStable(scored, func(i, j int) bool {
		return scored[i].score > scored[j].score
	})
	out := make([]config.SettingSpec, len(scored))
	for i, s := range scored {
		out[i] = s.spec
	}
	return out
}

func (a *App) handleSettingsKey(raw string) {
	if a.SettingsFiltering {
		switch raw {
		case "\r", "\n":
			a.SettingsFiltering = false
		case "\x7f", "\b":
			if len(a.SettingsFilter) > 0 {
				a.SettingsFilter = dropLastRune(a.SettingsFilter)
				a.SettingsIdx = 0
				a.SettingsScroll = 0
			} else {
				a.SettingsFiltering = false
			}
		default:
			if isTypedText(raw) {
				a.SettingsFilter += raw
				a.SettingsIdx = 0
				a.SettingsScroll = 0
			}
		}
		return
	}

	specs := a.filteredSettingSpecs()
	if len(specs) > 0 {
		a.SettingsIdx = clampInt(a.SettingsIdx, 0, len(specs)-1)
	} else {
		a.SettingsIdx = 0
	}

	switch raw {
	case "q":
		a.Overlay = OverlayNone
		a.StatusMsg = "Closed Settings"
	case "/":
		a.SettingsFiltering = true
	case "j", "\x1b[B":
		if a.SettingsIdx < len(specs)-1 {
			a.SettingsIdx++
		}
	case "k", "\x1b[A":
		if a.SettingsIdx > 0 {
			a.SettingsIdx--
		}
	case "g":
		a.SettingsIdx = 0
		a.SettingsScroll = 0
	case "G":
		if len(specs) > 0 {
			a.SettingsIdx = len(specs) - 1
		}
	case "\r", "\n", " ", "l", "\x1b[C", "+", "=":
		if a.SettingsIdx >= 0 && a.SettingsIdx < len(specs) {
			sp := specs[a.SettingsIdx]
			if val, err := a.Settings.Step(sp.Key, +1); err == nil {
				a.applySettingSideEffect(sp.Key)
				if serr := a.saveConfig(); serr != nil {
					a.StatusMsg = fmt.Sprintf("%s = %s (save failed: %v)", sp.Key, val, serr)
				} else {
					a.StatusMsg = fmt.Sprintf("%s = %s ✓ (saved)", sp.Key, val) + a.projectSetsNote(sp.Key)
				}
			}
		}
	case "h", "\x1b[D", "-":
		if a.SettingsIdx >= 0 && a.SettingsIdx < len(specs) {
			sp := specs[a.SettingsIdx]
			if val, err := a.Settings.Step(sp.Key, -1); err == nil {
				a.applySettingSideEffect(sp.Key)
				if serr := a.saveConfig(); serr != nil {
					a.StatusMsg = fmt.Sprintf("%s = %s (save failed: %v)", sp.Key, val, serr)
				} else {
					a.StatusMsg = fmt.Sprintf("%s = %s ✓ (saved)", sp.Key, val) + a.projectSetsNote(sp.Key)
				}
			}
		}
	case "r":
		if a.SettingsIdx >= 0 && a.SettingsIdx < len(specs) {
			sp := specs[a.SettingsIdx]
			if val, err := a.Settings.ResetKey(sp.Key); err == nil {
				a.applySettingSideEffect(sp.Key)
				_ = a.saveConfig()
				a.StatusMsg = fmt.Sprintf("Reset %s = %s (default)", sp.Key, val) + a.projectSetsNote(sp.Key)
			}
		}
	case "D":
		a.resetSettings()
		a.StatusMsg = "Reset all settings to defaults ✓"
	case "R":
		a.reloadConfig()
	case "e":
		a.OpenConfigFile()
	case "\x7f", "\b":
		if a.SettingsFilter != "" {
			a.SettingsFilter = ""
			a.SettingsIdx = 0
			a.SettingsScroll = 0
		}
	}
}

func (a *App) stepSetting(key string, delta int) {
	if val, err := a.Settings.Step(key, delta); err == nil {
		a.applySettingSideEffect(key)
		if serr := a.saveConfig(); serr != nil {
			a.StatusMsg = fmt.Sprintf("%s = %s (save failed: %v)", key, val, serr)
		} else {
			a.StatusMsg = fmt.Sprintf("%s = %s ✓ (saved)", key, val) + a.projectSetsNote(key)
		}
	}
}

func (a *App) scrollSettingsBy(delta int) {
	specs := a.filteredSettingSpecs()
	if len(specs) == 0 {
		return
	}
	a.SettingsIdx = clampInt(a.SettingsIdx+delta, 0, len(specs)-1)
}

func (a *App) handleSettingsHitbox(hb Hitbox) bool {
	specs := a.filteredSettingSpecs()
	switch hb.Kind {
	case "settings-filter-focus":
		a.SettingsFiltering = true
		return true
	case "settings-filter-done":
		a.SettingsFiltering = false
		return true
	case "settings-filter-clear":
		a.SettingsFilter = ""
		a.SettingsFiltering = false
		a.SettingsIdx = 0
		a.SettingsScroll = 0
		return true
	case "settings-row":
		a.SettingsFiltering = false
		idx := clampInt(hb.Line, 0, maxInt(0, len(specs)-1))
		if idx == a.SettingsIdx && idx < len(specs) {
			a.stepSetting(specs[idx].Key, +1)
		} else {
			a.SettingsIdx = idx
		}
		return true
	case "settings-toggle":
		a.SettingsFiltering = false
		if hb.Line >= 0 && hb.Line < len(specs) {
			a.SettingsIdx = hb.Line
		}
		a.stepSetting(hb.Payload, +1)
		return true
	case "settings-step-prev":
		a.SettingsFiltering = false
		if hb.Line >= 0 && hb.Line < len(specs) {
			a.SettingsIdx = hb.Line
		}
		a.stepSetting(hb.Payload, -1)
		return true
	case "settings-step-next":
		a.SettingsFiltering = false
		if hb.Line >= 0 && hb.Line < len(specs) {
			a.SettingsIdx = hb.Line
		}
		a.stepSetting(hb.Payload, +1)
		return true
	case "settings-act":
		switch hb.Payload {
		case "filter":
			a.SettingsFiltering = !a.SettingsFiltering
		case "edit":
			a.SettingsFiltering = false
			a.OpenConfigFile()
		case "reload":
			a.SettingsFiltering = false
			a.reloadConfig()
		case "reset-one":
			a.SettingsFiltering = false
			if a.SettingsIdx >= 0 && a.SettingsIdx < len(specs) {
				sp := specs[a.SettingsIdx]
				if val, err := a.Settings.ResetKey(sp.Key); err == nil {
					a.applySettingSideEffect(sp.Key)
					_ = a.saveConfig()
					a.StatusMsg = fmt.Sprintf("Reset %s = %s (default)", sp.Key, val) + a.projectSetsNote(sp.Key)
				}
			}
		case "reset-all":
			a.SettingsFiltering = false
			a.resetSettings()
			a.StatusMsg = "Reset all settings to defaults ✓"
		case "close":
			a.SettingsFiltering = false
			a.Overlay = OverlayNone
			a.StatusMsg = "Closed Settings"
		}
		return true
	default:
		return false
	}
}

func (a *App) renderSettingsOverlay() string {
	th := currentTheme()
	specs := a.filteredSettingSpecs()
	def := config.Default()

	w := minInt(92, maxInt(62, a.Cols-8))
	h := minInt(26, maxInt(14, a.Rows-4))
	x := maxInt(1, (a.Cols-w)/2)
	y := maxInt(1, (a.Rows-h)/2)

	if len(specs) > 0 {
		a.SettingsIdx = clampInt(a.SettingsIdx, 0, len(specs)-1)
	} else {
		a.SettingsIdx = 0
	}

	title := fmt.Sprintf(" ⚙ Settings · theme: %s ", a.Settings.Theme)
	var out strings.Builder
	ui.RenderInteractiveModal(&out, ui.ModalSpec{
		ID:       "settings",
		Rect:     a.fitDialog(ui.Rect{X: x, Y: y, W: w, H: h}),
		Title:    title,
		Closable: true,
	}, a.addHitbox, func(body ui.Rect, sink ui.HitboxSink) []string {
		innerW := body.W
		innerH := body.H
		var rows []string

		// Row 0: Config file path + project override indicator
		cfgLabel := shortenConfigPath(a.ConfigPath)
		projTag := ""
		if a.ProjectConfigLoaded {
			projTag = " \x1b[1;38;5;214m[+ .enamisi.json]\x1b[0m"
		}
		rows = append(rows, fmt.Sprintf(" \x1b[38;5;245mConfig:\x1b[0m %s%s\x1b[0m%s", th.Accent, cfgLabel, projTag))

		// Row 1: Interactive mouse-clickable Filter Bar
		rows = append(rows, ui.RenderFilterBar(
			body, 1, a.SettingsFilter, a.SettingsFiltering, len(specs),
			"settings-filter-focus", "settings-filter-done", "settings-filter-clear",
			sink,
		))

		// Reserve 3 bottom rows (divider + selected description + interactive action toolbar)
		listSlots := maxInt(1, innerH-5)

		// Build logical display row descriptors first so hitboxes are only registered for visible rows
		type dispRow struct {
			specIdx  int // -1 for category header
			category string
		}
		var dRows []dispRow
		selectedDispRow := 0
		lastCat := ""
		for i, sp := range specs {
			if sp.Category != lastCat {
				lastCat = sp.Category
				dRows = append(dRows, dispRow{specIdx: -1, category: sp.Category})
			}
			if i == a.SettingsIdx {
				selectedDispRow = len(dRows)
			}
			dRows = append(dRows, dispRow{specIdx: i})
		}

		if len(dRows) == 0 {
			rows = append(rows, " \x1b[38;5;244mNo settings match filter.\x1b[0m")
		} else {
			if selectedDispRow < a.SettingsScroll {
				a.SettingsScroll = maxInt(0, selectedDispRow-1)
			} else if selectedDispRow >= a.SettingsScroll+listSlots {
				a.SettingsScroll = selectedDispRow - listSlots + 1
			}
			maxScroll := maxInt(0, len(dRows)-listSlots)
			a.SettingsScroll = clampInt(a.SettingsScroll, 0, maxScroll)

			for i := a.SettingsScroll; i < len(dRows) && len(rows) < 2+listSlots; i++ {
				rowOffset := len(rows)
				dr := dRows[i]
				if dr.specIdx < 0 {
					rows = append(rows, fmt.Sprintf(" %s▸ %s\x1b[0m", th.BorderActive, strings.ToUpper(dr.category)))
					continue
				}
				sp := specs[dr.specIdx]
				curVal, _ := a.Settings.GetString(sp.Key)
				defVal, _ := def.GetString(sp.Key)
				rowSpec := ui.SettingRowSpec{
					Index:      dr.specIdx,
					Key:        sp.Key,
					Label:      sp.Label,
					Modified:   curVal != defVal,
					Selected:   dr.specIdx == a.SettingsIdx,
					SelectKind: "settings-row",
					ToggleKind: "settings-toggle",
					PrevKind:   "settings-step-prev",
					NextKind:   "settings-step-next",
				}
				if sp.Type == "bool" {
					rowSpec.Control = ui.SettingControlToggle
					rowSpec.BoolValue = curVal == "true"
				} else {
					rowSpec.Control = ui.SettingControlStepper
					rowSpec.DisplayValue = formatSettingDisplayVal(sp, curVal)
					if sp.Type == "enum" {
						rowSpec.ValueColor = "\x1b[1;38;5;220m"
					} else {
						rowSpec.ValueColor = "\x1b[1;38;5;81m"
					}
				}
				rows = append(rows, ui.RenderSettingRow(body, rowOffset, rowSpec, sink))
			}
		}

		for len(rows) < innerH-3 {
			rows = append(rows, "")
		}

		// Footer: divider + description of currently highlighted setting + interactive action toolbar
		rows = append(rows, ui.HorizontalRule(innerW, ""))
		if a.SettingsIdx >= 0 && a.SettingsIdx < len(specs) {
			sp := specs[a.SettingsIdx]
			defVal, _ := def.GetString(sp.Key)
			rows = append(rows, fmt.Sprintf(" %s%s\x1b[0m \x1b[38;5;252m— %s\x1b[0m \x1b[38;5;244m(default: %s)\x1b[0m", th.Accent, sp.Key, sp.Description, defVal))
		} else {
			rows = append(rows, "")
		}

		footerRowOffset := len(rows)
		footerButtons := []ui.ButtonSpec{
			{Label: "/ Filter", ShortLabel: "/ Flt", Kind: "settings-act", Payload: "filter", Variant: ui.VariantSurface, Pad: true},
			{Label: "e Edit JSON", ShortLabel: "e JSON", Kind: "settings-act", Payload: "edit", Variant: ui.VariantAccent, Pad: true},
			{Label: "R Reload", ShortLabel: "R Load", Kind: "settings-act", Payload: "reload", Variant: ui.VariantInfo, Pad: true},
			{Label: "r Reset", ShortLabel: "r Rst", Kind: "settings-act", Payload: "reset-one", Variant: ui.VariantWarning, Pad: true},
			{Label: "D Defaults", ShortLabel: "D Def", Kind: "settings-act", Payload: "reset-all", Variant: ui.VariantDanger, Pad: true},
			{Label: "✕ Close", ShortLabel: "✕", Kind: "settings-act", Payload: "close", Variant: ui.VariantMuted, Pad: true},
		}
		tb, _ := ui.RenderToolbar(body.Y+footerRowOffset, body.X+1, body.X+innerW-1, footerButtons, innerW < 72, false, sink)
		rows = append(rows, " "+tb)
		return rows
	})
	return out.String()
}

func formatSettingDisplayVal(sp config.SettingSpec, val string) string {
	if (sp.Key == "sidebar_width" || sp.Key == "bottom_height") && val == "0" {
		return "auto"
	}
	return val
}

func shortenConfigPath(p string) string {
	if p == "" {
		return "~/.config/enamisi/config.json"
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(p, home) {
		return "~" + strings.TrimPrefix(p, home)
	}
	return p
}
