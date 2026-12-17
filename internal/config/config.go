package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Config holds all persistent Enamisi user & workspace settings.
// Stored as human-editable JSON at ~/.config/enamisi/config.json (or %APPDATA%\enamisi\config.json on Windows)
// with optional per-project overrides in <projectRoot>/.enamisi.json.
type Config struct {
	// Appearance & Theme
	Theme                string `json:"theme"`
	LineNumbers          string `json:"line_numbers"` // "absolute", "relative", "hybrid", "off"
	ShowCodeLenses       bool   `json:"show_code_lenses"`
	HighlightOccurrences bool   `json:"highlight_occurrences"`
	HighlightCurrentLine bool   `json:"highlight_current_line"`
	SemanticHighlight    bool   `json:"semantic_highlight"`
	AutoComplete         bool   `json:"auto_complete"`
	InlayHints           bool   `json:"inlay_hints"`

	// Editor & Editing
	TabWidth               int  `json:"tab_width"` // 2, 4, 8
	ExpandTabs             bool `json:"expand_tabs"`
	FormatOnSave           bool `json:"format_on_save"`
	TrimTrailingWhitespace bool `json:"trim_trailing_whitespace"`
	EnsureFinalNewline     bool `json:"ensure_final_newline"`
	ScrollOff              int  `json:"scroll_off"` // 0..10

	// Layout & Workspace
	ShowSidebar     bool `json:"show_sidebar"`
	ShowBottomPanel bool `json:"show_bottom_panel"`
	SidebarWidth    int  `json:"sidebar_width"` // 0 = auto, or 18..48
	BottomHeight    int  `json:"bottom_height"` // 0 = auto, or 6..24

	// Diagnostics & Toolchains
	LiveDiagnostics bool `json:"live_diagnostics"`
	CodeInspections bool `json:"code_inspections"`
	// StyleInspections adds the suggestions that are a matter of taste to the inspections.
	StyleInspections bool `json:"style_inspections"`
	// UnhandledErrors tells of the calls in Go whose error nothing looks at, as errcheck finds them.
	UnhandledErrors bool `json:"unhandled_errors"`
	// UnusedFunctions tells of the Go functions that no program of the project can reach.
	UnusedFunctions bool `json:"unused_functions"`
	// Vulnerabilities tells of the known vulnerabilities that Go code reaches in what it depends
	// on, if govulncheck is installed. It asks vuln.go.dev for the list of them.
	Vulnerabilities bool `json:"vulnerabilities"`
	// Gopls says how gopls is used for more findings in Go, if it is installed: "off"; "save",
	// started for a check and ended after it; "live", kept running.
	Gopls string `json:"gopls"`
	// ProblemUnderline says how the place of a finding is underlined in the code: "auto", wavy
	// where the terminal is known to draw that and straight elsewhere; "wavy"; "straight"; "off".
	ProblemUnderline string `json:"problem_underline"`
	// TrueColor says whether the themes that are named after a palette have its colours of 24
	// bits: "auto", if the terminal says it draws them; "on"; "off", the nearest of the 256.
	TrueColor string `json:"true_color"`
	// ActiveFrame says how the frame of the window in focus is drawn: "thin", as the others;
	// "thick"; "double"; "block", half a cell wide; "auto", thick on electronic ink, else thin.
	ActiveFrame    string `json:"active_frame"`
	AutoSaveOnRun  bool   `json:"auto_save_on_run"`
	Sessions       bool   `json:"sessions"`
	PreferDebugger string `json:"prefer_debugger"` // "auto", "dlv", "gdb", "lldb"

	FuzzSeconds int `json:"fuzz_seconds"` // how long :fuzz runs

	// Terminal
	TerminalShell      string `json:"terminal_shell"`      // "auto" is the user's login shell, on Windows the one that started the editor
	TerminalScrollback int    `json:"terminal_scrollback"` // lines kept
}

const (
	maxTerminalScrollback = 100000
	maxFuzzSeconds        = 3600
)

// ValidThemes lists all built-in 256-color terminal palettes.
var ValidThemes = []string{"charm", "tokyo-night", "gruvbox", "catppuccin", "monokai", "nord", "eink"}

// ValidLineNumberModes lists supported gutter line numbering styles.
var ValidLineNumberModes = []string{"absolute", "relative", "hybrid", "off"}

// ValidDebuggers lists supported debugger backend preferences.
var ValidDebuggers = []string{"auto", "dlv", "gdb", "lldb"}

// ValidGoplsModes lists the ways gopls is used: not at all, for a check at a time, kept running.
var ValidGoplsModes = []string{"off", "save", "live"}

// ValidUnderlines lists the ways the place of a finding is underlined.
var ValidUnderlines = []string{"auto", "wavy", "straight", "off"}

// ValidTrueColor lists whether colours of 24 bits are used.
var ValidTrueColor = []string{"auto", "on", "off"}

// ValidActiveFrames lists the ways the frame of the window in focus is drawn.
var ValidActiveFrames = []string{"auto", "thin", "thick", "double", "block"}

// Default returns the canonical out-of-the-box Enamisi configuration.
func Default() Config {
	return Config{
		Theme:                  "charm",
		FuzzSeconds:            10,
		TerminalShell:          "auto",
		TerminalScrollback:     5000,
		LineNumbers:            "absolute",
		ShowCodeLenses:         true,
		HighlightOccurrences:   true,
		SemanticHighlight:      true,
		AutoComplete:           true,
		InlayHints:             true,
		HighlightCurrentLine:   true,
		TabWidth:               4,
		ExpandTabs:             false,
		FormatOnSave:           false,
		TrimTrailingWhitespace: true,
		EnsureFinalNewline:     true,
		ScrollOff:              3,
		ShowSidebar:            true,
		ShowBottomPanel:        true,
		SidebarWidth:           0,
		BottomHeight:           0,
		LiveDiagnostics:        true,
		CodeInspections:        true,
		AutoSaveOnRun:          true,
		PreferDebugger:         "auto",
		UnhandledErrors:        true,
		UnusedFunctions:        true,
		Vulnerabilities:        true,
		Gopls:                  "save",
		ProblemUnderline:       "auto",
		ActiveFrame:            "auto",
		TrueColor:              "auto",
	}
}

// Normalize clamps and validates every field in Config to safe, supported values.
func (c *Config) Normalize() {
	if !containsStr(ValidThemes, c.Theme) {
		c.Theme = "charm"
	}
	if strings.TrimSpace(c.TerminalShell) == "" {
		c.TerminalShell = "auto"
	}
	c.FuzzSeconds = min(max(c.FuzzSeconds, 1), maxFuzzSeconds)
	c.TerminalScrollback = min(max(c.TerminalScrollback, 0), maxTerminalScrollback)
	if !containsStr(ValidLineNumberModes, c.LineNumbers) {
		c.LineNumbers = "absolute"
	}
	if c.TabWidth != 2 && c.TabWidth != 4 && c.TabWidth != 8 {
		if c.TabWidth <= 2 {
			c.TabWidth = 2
		} else if c.TabWidth >= 6 {
			c.TabWidth = 8
		} else {
			c.TabWidth = 4
		}
	}
	if c.ScrollOff < 0 {
		c.ScrollOff = 0
	}
	if c.ScrollOff > 10 {
		c.ScrollOff = 10
	}
	if c.SidebarWidth != 0 {
		if c.SidebarWidth < 18 {
			c.SidebarWidth = 18
		}
		if c.SidebarWidth > 48 {
			c.SidebarWidth = 48
		}
	}
	if c.BottomHeight != 0 {
		if c.BottomHeight < 6 {
			c.BottomHeight = 6
		}
		if c.BottomHeight > 24 {
			c.BottomHeight = 24
		}
	}
	if !containsStr(ValidGoplsModes, c.Gopls) {
		c.Gopls = "save"
	}
	if !containsStr(ValidUnderlines, c.ProblemUnderline) {
		c.ProblemUnderline = "auto"
	}
	if !containsStr(ValidActiveFrames, c.ActiveFrame) {
		c.ActiveFrame = "auto"
	}
	if !containsStr(ValidTrueColor, c.TrueColor) {
		c.TrueColor = "auto"
	}
	if !containsStr(ValidDebuggers, c.PreferDebugger) {
		c.PreferDebugger = "auto"
	}
}

// GlobalPath resolves the user's persistent config file path across Linux, macOS, FreeBSD, and Windows.
func GlobalPath() string {
	if env := strings.TrimSpace(os.Getenv("ENAMISI_CONFIG")); env != "" {
		return env
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "enamisi", "config.json")
	}
	if runtime.GOOS != "windows" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			return filepath.Join(home, ".config", "enamisi", "config.json")
		}
	}
	if dir, err := os.UserConfigDir(); err == nil && dir != "" {
		return filepath.Join(dir, "enamisi", "config.json")
	}
	return filepath.Join(os.TempDir(), "enamisi-config.json")
}

// CacheDir returns the folder of the user that the caches and the local history are kept in:
// XDG_CACHE_HOME, if it is set, else ~/.cache, and on Windows %LOCALAPPDATA%.
func CacheDir() string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")); xdg != "" {
		return filepath.Join(xdg, "enamisi")
	}
	if runtime.GOOS == "windows" {
		if dir, err := os.UserCacheDir(); err == nil && dir != "" {
			return filepath.Join(dir, "enamisi")
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".cache", "enamisi")
	}
	return filepath.Join(os.TempDir(), "enamisi-cache")
}

// ProjectPath returns the optional workspace-local override path (<projectRoot>/.enamisi.json).
// A project that has only the file of the editor's old name, .charm-ide.json, keeps it.
func ProjectPath(projectRoot string) string {
	if strings.TrimSpace(projectRoot) == "" {
		return ""
	}
	p := filepath.Join(projectRoot, ".enamisi.json")
	if _, err := os.Stat(p); err != nil {
		if old := filepath.Join(projectRoot, OldProjectFile); fileExists(old) {
			return old
		}
	}
	return p
}

// OldProjectFile is the project's file of settings as it was named when the editor was charm-ide.
const OldProjectFile = ".charm-ide.json"

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// MoveOldFolders gives the folders of the editor, from when it was named charm-ide, its name:
// the settings and shortcuts, and the local history and caches. A folder of the new name is
// never written over, and nothing is moved when ENAMISI_CONFIG names another place.
func MoveOldFolders() {
	if strings.TrimSpace(os.Getenv("ENAMISI_CONFIG")) != "" || runtime.GOOS == "windows" {
		return
	}
	home, _ := os.UserHomeDir()
	base := func(env, dflt string) string {
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			return v
		}
		if home == "" {
			return ""
		}
		return filepath.Join(home, dflt)
	}
	for _, b := range []string{base("XDG_CONFIG_HOME", ".config"), base("XDG_CACHE_HOME", ".cache")} {
		if b == "" {
			continue
		}
		old, now := filepath.Join(b, "charm-ide"), filepath.Join(b, "enamisi")
		if fileExists(old) && !fileExists(now) {
			_ = os.Rename(old, now)
		}
	}
}

// LoadResult tracks loaded Config plus which files were read.
type LoadResult struct {
	Config Config
	// Global is the defaults with the user's own file over them, without the project's: what
	// is saved back to the user's file.
	Global        Config
	GlobalPath    string
	GlobalLoaded  bool
	ProjectPath   string
	ProjectLoaded bool
	// ProjectKeys are the settings the project's file sets, sorted.
	ProjectKeys []string
	Err         error
}

// Load reads defaults, overlays the global user config file if it exists,
// and then overlays <projectRoot>/.enamisi.json if present.
func Load(projectRoot string) LoadResult {
	res := LoadResult{
		Config:      Default(),
		GlobalPath:  GlobalPath(),
		ProjectPath: ProjectPath(projectRoot),
	}

	if data, err := os.ReadFile(res.GlobalPath); err == nil && len(strings.TrimSpace(string(data))) > 0 {
		if uerr := json.Unmarshal(data, &res.Config); uerr != nil {
			res.Err = fmt.Errorf("parse %s: %w", res.GlobalPath, uerr)
		} else {
			res.GlobalLoaded = true
		}
	}
	res.Global = res.Config
	res.Global.Normalize()

	if res.ProjectPath != "" && res.ProjectPath != res.GlobalPath {
		if data, err := os.ReadFile(res.ProjectPath); err == nil && len(strings.TrimSpace(string(data))) > 0 {
			shell := res.Config.TerminalShell // a project must not choose what runs when it is opened
			if uerr := json.Unmarshal(data, &res.Config); uerr != nil {
				res.Err = fmt.Errorf("parse %s: %w", res.ProjectPath, uerr)
			} else {
				res.ProjectLoaded = true
				res.ProjectKeys = keysIn(data)
			}
			res.Config.TerminalShell = shell
		}
	}

	res.Config.Normalize()
	return res
}

// keysIn returns the settings a config file sets, by their names in Config, as the JSON decoder
// matches them: without regard to case. terminal_shell is left out, as Load ignores it there.
func keysIn(data []byte) []string {
	var set map[string]json.RawMessage
	if json.Unmarshal(data, &set) != nil {
		return nil
	}
	var keys []string
	for known := range fields(Default()) {
		for k := range set {
			if strings.EqualFold(k, known) && known != "terminal_shell" {
				keys = append(keys, known)
				break
			}
		}
	}
	sort.Strings(keys)
	return keys
}

// fields returns each setting of c as its JSON, by its key.
func fields(c Config) map[string]json.RawMessage {
	data, err := json.Marshal(c)
	if err != nil {
		panic(err) // Config holds only strings, numbers and booleans
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		panic(err)
	}
	return m
}

// Changed returns the user's own settings, global, with what was changed in a session written
// over them: each key whose value in now differs from loaded, the settings as they were when
// last read or saved. A value that differs from global only because the project's file sets it
// is not copied, so a project's settings do not leak into the user's file.
func Changed(global, loaded, now Config) Config {
	out, was, is := fields(global), fields(loaded), fields(now)
	for k, v := range is {
		if !bytes.Equal(v, was[k]) {
			out[k] = v
		}
	}
	data, err := json.Marshal(out)
	if err != nil {
		panic(err)
	}
	res := global
	if err := json.Unmarshal(data, &res); err != nil {
		panic(err)
	}
	return res
}

// Save writes cfg atomically as formatted JSON to path (defaulting to GlobalPath() when path == "").
func Save(path string, cfg Config) error {
	if path == "" {
		path = GlobalPath()
	}
	cfg.Normalize()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return os.WriteFile(path, data, 0o644)
	}
	return nil
}

// EnsureFile creates GlobalPath() with defaults if it does not yet exist and returns its path.
func EnsureFile(cfg Config) (string, error) {
	p := GlobalPath()
	if _, err := os.Stat(p); os.IsNotExist(err) {
		if serr := Save(p, cfg); serr != nil {
			return p, serr
		}
	}
	return p, nil
}

// SettingSpec describes one user-facing configurable option for UI menus, :set, and CLI.
type SettingSpec struct {
	Key         string
	Label       string
	Category    string
	Type        string // "bool", "enum", "int"
	Description string
	Options     []string
	Min         int
	Max         int
	Step        int
}

// installedShells lists the login shells of this system.
func installedShells() []string {
	if runtime.GOOS == "windows" {
		return windowsShells()
	}
	data, _ := os.ReadFile("/etc/shells")
	var out []string
	seen := make(map[string]bool)
	for _, ln := range strings.Split(string(data), "\n") {
		ln = strings.TrimSpace(ln)
		name := filepath.Base(ln)
		if !strings.HasPrefix(ln, "/") || seen[name] || name == "nologin" {
			continue
		}
		if _, err := os.Stat(ln); err == nil {
			seen[name] = true
			out = append(out, ln)
		}
	}
	return out
}

// windowsShells lists the shells that Windows has, and the one that comes with Git.
var windowsShells = sync.OnceValue(func() []string {
	var out []string
	for _, name := range []string{"pwsh", "powershell", "cmd", "nu"} {
		if p, err := exec.LookPath(name); err == nil {
			out = append(out, p)
		}
	}
	if git, err := exec.LookPath("git"); err == nil {
		for dir := filepath.Dir(git); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
			bash := filepath.Join(dir, "bin", "bash.exe")
			if _, err := os.Stat(bash); err == nil {
				return append(out, bash)
			}
		}
	}
	return out
})

// Specs returns the ordered list of all configurable settings.
func Specs() []SettingSpec {
	return []SettingSpec{
		// Appearance
		{Key: "theme", Label: "Color Theme", Category: "Appearance", Type: "enum", Options: ValidThemes, Description: "Live 256-color palette; eink: black, white and grays, for electronic ink"},
		{Key: "true_color", Label: "True Color", Category: "Appearance", Type: "enum", Options: ValidTrueColor, Description: "The exact colours of the tokyo-night, gruvbox, catppuccin, monokai and nord palettes: auto (if the terminal says it draws 24-bit colour), on, off (the nearest of 256)"},
		{Key: "active_frame", Label: "Active Window Frame", Category: "Appearance", Type: "enum", Options: ValidActiveFrames, Description: "Frame of the window in focus: auto (thick in the eink theme, else thin), thin, thick, double, block (the boldest)"},
		{Key: "problem_underline", Label: "Underline Problems", Category: "Appearance", Type: "enum", Options: ValidUnderlines, Description: "Underline where an error or a warning is: auto (wavy if the terminal draws it, else straight), wavy, straight, off"},
		{Key: "line_numbers", Label: "Line Numbers", Category: "Appearance", Type: "enum", Options: ValidLineNumberModes, Description: "absolute, relative, hybrid, or off"},
		{Key: "show_code_lenses", Label: "Code Lenses", Category: "Appearance", Type: "bool", Description: "Inline Run / Debug / Bench badges"},
		{Key: "highlight_occurrences", Label: "Highlight Occurrences", Category: "Appearance", Type: "bool", Description: "Highlight matching symbol tokens"},
		{Key: "highlight_current_line", Label: "Highlight Current Line", Category: "Appearance", Type: "bool", Description: "Highlight active cursor line"},
		{Key: "semantic_highlight", Label: "Semantic Highlighting", Category: "Appearance", Type: "bool", Description: "Color Go names by what they are: types, functions, fields, parameters"},
		{Key: "inlay_hints", Label: "Inlay Type Hints", Category: "Appearance", Type: "bool", Description: "Show inferred types of Go variables after the line"},

		// Editor
		{Key: "tab_width", Label: "Tab Width", Category: "Editor", Type: "enum", Options: []string{"2", "4", "8"}, Description: "Tab and indent width"},
		{Key: "expand_tabs", Label: "Expand Tabs", Category: "Editor", Type: "bool", Description: "Insert spaces on Tab"},
		{Key: "format_on_save", Label: "Format on Save", Category: "Editor", Type: "bool", Description: "Format file on :w (gofmt / ruff / clang-format)"},
		{Key: "trim_trailing_whitespace", Label: "Trim Trailing Spaces", Category: "Editor", Type: "bool", Description: "Strip trailing spaces from changed lines on save (not in Markdown)"},
		{Key: "ensure_final_newline", Label: "Final Newline", Category: "Editor", Type: "bool", Description: "Ensure saved files end with newline"},
		{Key: "scroll_off", Label: "Scroll Margin", Category: "Editor", Type: "int", Min: 0, Max: 10, Step: 1, Description: "Context lines kept around cursor"},
		{Key: "auto_complete", Label: "Completion After a Dot", Category: "Editor", Type: "bool", Description: "Open the list of fields and methods as soon as a dot is typed in Go code"},

		// Layout
		{Key: "show_sidebar", Label: "Show Sidebar", Category: "Layout", Type: "bool", Description: "Open Explorer & Outline at startup"},
		{Key: "show_bottom_panel", Label: "Show Bottom Panel", Category: "Layout", Type: "bool", Description: "Open bottom drawer at startup"},
		{Key: "sidebar_width", Label: "Sidebar Width", Category: "Layout", Type: "int", Min: 0, Max: 48, Step: 2, Description: "Fixed width (0 = auto)"},
		{Key: "bottom_height", Label: "Bottom Height", Category: "Layout", Type: "int", Min: 0, Max: 24, Step: 1, Description: "Fixed height (0 = auto)"},

		// Toolchain
		{Key: "live_diagnostics", Label: "Live Diagnostics", Category: "Toolchain", Type: "bool", Description: "Run go/parser, python3 ast, gcc & as checks"},
		{Key: "code_inspections", Label: "Code Inspections", Category: "Toolchain", Type: "bool", Description: "Run the go vet and modernize analyzers on the package after saving"},
		{Key: "style_inspections", Label: "Style Inspections", Category: "Toolchain", Type: "bool", Description: "Also suggest matters of taste: field order, context first, %w in fmt.Errorf"},
		{Key: "unhandled_errors", Label: "Unhandled Errors", Category: "Toolchain", Type: "bool", Description: "Tell of the Go calls whose error nothing looks at (errcheck)"},
		{Key: "unused_functions", Label: "Unused Functions", Category: "Toolchain", Type: "bool", Description: "Tell of the Go functions that no program of the project can reach (deadcode)"},
		{Key: "vulnerabilities", Label: "Vulnerabilities", Category: "Toolchain", Type: "bool", Description: "Tell of known vulnerabilities that Go code reaches in its dependencies, if govulncheck is installed; asks vuln.go.dev"},
		{Key: "auto_save_on_run", Label: "Auto-Save on Run", Category: "Toolchain", Type: "bool", Description: "Save buffer before Run, Debug, or Test"},
		{Key: "sessions", Label: "Start as a Session", Category: "Toolchain", Type: "bool", Description: "Keep the editor running in the background: :detach leaves it, enamisi attach comes back (as enamisi -s does once)"},
		{Key: "gopls", Label: "gopls", Category: "Toolchain", Type: "enum", Options: ValidGoplsModes, Description: "More Go findings from gopls, if installed: save (runs for a check, keeps no memory); live (stays running, answers sooner); off"},
		{Key: "prefer_debugger", Label: "Debugger", Category: "Toolchain", Type: "enum", Options: ValidDebuggers, Description: "auto, dlv, gdb, or lldb"},
		{Key: "fuzz_seconds", Label: "Fuzzing Time", Category: "Toolchain", Type: "int", Min: 1, Max: maxFuzzSeconds, Step: 5, Description: "Seconds that :fuzz looks for failing inputs"},

		// Terminal
		{Key: "terminal_shell", Label: "Shell", Category: "Terminal", Type: "enum", Options: append([]string{"auto"}, installedShells()...), Description: "auto is your login shell, on Windows the one that started the editor; applies to the next shell"},
		{Key: "terminal_scrollback", Label: "Scrollback", Category: "Terminal", Type: "int", Min: 0, Max: maxTerminalScrollback, Step: 1000, Description: "Lines of output kept; applies to the next shell"},
	}
}

// CanonicalKey resolves Vim-style aliases (e.g. "rnu", "relativenumber", "ts", "tabstop", "et", "so") to config keys.
func CanonicalKey(raw string) (key string, negated bool) {
	k := strings.ToLower(strings.TrimSpace(raw))
	k = strings.ReplaceAll(k, "-", "_")
	if strings.HasPrefix(k, "no") && len(k) > 2 {
		base := k[2:]
		switch base {
		case "number", "nu", "relativenumber", "rnu", "expandtab", "et", "expand_tabs",
			"format_on_save", "fos", "show_code_lenses", "lenses", "highlight_occurrences",
			"highlight_current_line", "cursorline", "cul", "trim_trailing_whitespace",
			"ensure_final_newline", "show_sidebar", "show_bottom_panel",
			"live_diagnostics", "auto_save_on_run", "sessions", "semantic_highlight", "inlay_hints", "code_inspections", "style_inspections", "auto_complete",
			"unhandled_errors", "unused_functions", "vulnerabilities":
			negated = true
			k = base
		}
	}
	aliases := map[string]string{
		"colorscheme":    "theme",
		"colors":         "theme",
		"shell":          "terminal_shell",
		"scrollback":     "terminal_scrollback",
		"number":         "line_numbers",
		"nu":             "line_numbers",
		"rnu":            "line_numbers",
		"relativenumber": "line_numbers",
		"lenses":         "show_code_lenses",
		"codelenses":     "show_code_lenses",
		"cursorline":     "highlight_current_line",
		"cul":            "highlight_current_line",
		"occurrences":    "highlight_occurrences",
		"ts":             "tab_width",
		"tabstop":        "tab_width",
		"sw":             "tab_width",
		"shiftwidth":     "tab_width",
		"et":             "expand_tabs",
		"expandtab":      "expand_tabs",
		"fos":            "format_on_save",
		"trim":           "trim_trailing_whitespace",
		"newline":        "ensure_final_newline",
		"so":             "scroll_off",
		"scrolloff":      "scroll_off",
		"sidebar":        "show_sidebar",
		"bottom":         "show_bottom_panel",
		"diagnostics":    "live_diagnostics",
		"autosave":       "auto_save_on_run",
		"debugger":       "prefer_debugger",
	}
	if mapped, ok := aliases[k]; ok {
		return mapped, negated
	}
	return k, negated
}

// GetString returns the formatted string value of setting key.
func (c *Config) GetString(key string) (string, bool) {
	k, _ := CanonicalKey(key)
	switch k {
	case "theme":
		return c.Theme, true
	case "terminal_shell":
		return c.TerminalShell, true
	case "fuzz_seconds":
		return strconv.Itoa(c.FuzzSeconds), true
	case "terminal_scrollback":
		return strconv.Itoa(c.TerminalScrollback), true
	case "line_numbers":
		return c.LineNumbers, true
	case "show_code_lenses":
		return strconv.FormatBool(c.ShowCodeLenses), true
	case "highlight_occurrences":
		return strconv.FormatBool(c.HighlightOccurrences), true
	case "highlight_current_line":
		return strconv.FormatBool(c.HighlightCurrentLine), true
	case "semantic_highlight":
		return strconv.FormatBool(c.SemanticHighlight), true
	case "inlay_hints":
		return strconv.FormatBool(c.InlayHints), true
	case "auto_complete":
		return strconv.FormatBool(c.AutoComplete), true
	case "code_inspections":
		return strconv.FormatBool(c.CodeInspections), true
	case "style_inspections":
		return strconv.FormatBool(c.StyleInspections), true
	case "unhandled_errors":
		return strconv.FormatBool(c.UnhandledErrors), true
	case "unused_functions":
		return strconv.FormatBool(c.UnusedFunctions), true
	case "vulnerabilities":
		return strconv.FormatBool(c.Vulnerabilities), true
	case "tab_width":
		return strconv.Itoa(c.TabWidth), true
	case "expand_tabs":
		return strconv.FormatBool(c.ExpandTabs), true
	case "format_on_save":
		return strconv.FormatBool(c.FormatOnSave), true
	case "trim_trailing_whitespace":
		return strconv.FormatBool(c.TrimTrailingWhitespace), true
	case "ensure_final_newline":
		return strconv.FormatBool(c.EnsureFinalNewline), true
	case "scroll_off":
		return strconv.Itoa(c.ScrollOff), true
	case "show_sidebar":
		return strconv.FormatBool(c.ShowSidebar), true
	case "show_bottom_panel":
		return strconv.FormatBool(c.ShowBottomPanel), true
	case "sidebar_width":
		return strconv.Itoa(c.SidebarWidth), true
	case "bottom_height":
		return strconv.Itoa(c.BottomHeight), true
	case "live_diagnostics":
		return strconv.FormatBool(c.LiveDiagnostics), true
	case "auto_save_on_run":
		return strconv.FormatBool(c.AutoSaveOnRun), true
	case "sessions":
		return strconv.FormatBool(c.Sessions), true
	case "gopls":
		return c.Gopls, true
	case "problem_underline":
		return c.ProblemUnderline, true
	case "active_frame":
		return c.ActiveFrame, true
	case "true_color":
		return c.TrueColor, true
	case "prefer_debugger":
		return c.PreferDebugger, true
	default:
		return "", false
	}
}

// SetByKey updates a setting from a string key + value (supports Vim-style flags like `relativenumber`, `noexpandtab`, `tab_width=2`).
func (c *Config) SetByKey(rawKey, rawVal string) (string, string, error) {
	lowerRaw := strings.ToLower(strings.TrimSpace(rawKey))
	key, negated := CanonicalKey(rawKey)
	val := strings.TrimSpace(rawVal)

	// Special Vim shorthand flags for line_numbers
	if key == "line_numbers" && val == "" {
		switch lowerRaw {
		case "relativenumber", "rnu":
			c.LineNumbers = "relative"
			return key, c.LineNumbers, nil
		case "norelativenumber", "nornu":
			c.LineNumbers = "absolute"
			return key, c.LineNumbers, nil
		case "number", "nu":
			c.LineNumbers = "absolute"
			return key, c.LineNumbers, nil
		case "nonumber", "nonu":
			c.LineNumbers = "off"
			return key, c.LineNumbers, nil
		}
	}

	parseBoolVal := func(cur bool) (bool, error) {
		if val == "" {
			if negated {
				return false, nil
			}
			return true, nil
		}
		switch strings.ToLower(val) {
		case "true", "on", "yes", "1":
			return true, nil
		case "false", "off", "no", "0":
			return false, nil
		case "toggle", "!":
			return !cur, nil
		default:
			return cur, fmt.Errorf("expected bool (true/false/on/off), got %q", val)
		}
	}

	switch key {
	case "theme":
		if !containsStr(ValidThemes, val) {
			return key, "", fmt.Errorf("unknown theme %q (valid: %s)", val, strings.Join(ValidThemes, ", "))
		}
		c.Theme = val
	case "terminal_shell":
		if val != "auto" {
			if _, err := exec.LookPath(val); err != nil {
				return key, "", fmt.Errorf("no such shell: %s", val)
			}
		}
		c.TerminalShell = val
	case "fuzz_seconds":
		n, err := strconv.Atoi(val)
		if err != nil || n < 1 || n > maxFuzzSeconds {
			return key, "", fmt.Errorf("fuzz_seconds must be 1..%d, got %q", maxFuzzSeconds, val)
		}
		c.FuzzSeconds = n
	case "terminal_scrollback":
		n, err := strconv.Atoi(val)
		if err != nil || n < 0 || n > maxTerminalScrollback {
			return key, "", fmt.Errorf("terminal_scrollback must be 0..%d, got %q", maxTerminalScrollback, val)
		}
		c.TerminalScrollback = n
	case "line_numbers":
		if !containsStr(ValidLineNumberModes, val) {
			return key, "", fmt.Errorf("line_numbers must be one of %s", strings.Join(ValidLineNumberModes, ", "))
		}
		c.LineNumbers = val
	case "show_code_lenses":
		b, err := parseBoolVal(c.ShowCodeLenses)
		if err != nil {
			return key, "", err
		}
		c.ShowCodeLenses = b
	case "highlight_occurrences":
		b, err := parseBoolVal(c.HighlightOccurrences)
		if err != nil {
			return key, "", err
		}
		c.HighlightOccurrences = b
	case "semantic_highlight":
		b, err := parseBoolVal(c.SemanticHighlight)
		if err != nil {
			return key, "", err
		}
		c.SemanticHighlight = b
	case "auto_complete":
		b, err := parseBoolVal(c.AutoComplete)
		if err != nil {
			return key, "", err
		}
		c.AutoComplete = b
	case "inlay_hints":
		b, err := parseBoolVal(c.InlayHints)
		if err != nil {
			return key, "", err
		}
		c.InlayHints = b
	case "code_inspections":
		b, err := parseBoolVal(c.CodeInspections)
		if err != nil {
			return key, "", err
		}
		c.CodeInspections = b
	case "style_inspections":
		b, err := parseBoolVal(c.StyleInspections)
		if err != nil {
			return key, "", err
		}
		c.StyleInspections = b
	case "unhandled_errors":
		b, err := parseBoolVal(c.UnhandledErrors)
		if err != nil {
			return key, "", err
		}
		c.UnhandledErrors = b
	case "unused_functions":
		b, err := parseBoolVal(c.UnusedFunctions)
		if err != nil {
			return key, "", err
		}
		c.UnusedFunctions = b
	case "vulnerabilities":
		b, err := parseBoolVal(c.Vulnerabilities)
		if err != nil {
			return key, "", err
		}
		c.Vulnerabilities = b
	case "highlight_current_line":
		b, err := parseBoolVal(c.HighlightCurrentLine)
		if err != nil {
			return key, "", err
		}
		c.HighlightCurrentLine = b
	case "tab_width":
		n, err := strconv.Atoi(val)
		if err != nil || (n != 2 && n != 4 && n != 8) {
			return key, "", fmt.Errorf("tab_width must be 2, 4, or 8")
		}
		c.TabWidth = n
	case "expand_tabs":
		b, err := parseBoolVal(c.ExpandTabs)
		if err != nil {
			return key, "", err
		}
		c.ExpandTabs = b
	case "format_on_save":
		b, err := parseBoolVal(c.FormatOnSave)
		if err != nil {
			return key, "", err
		}
		c.FormatOnSave = b
	case "trim_trailing_whitespace":
		b, err := parseBoolVal(c.TrimTrailingWhitespace)
		if err != nil {
			return key, "", err
		}
		c.TrimTrailingWhitespace = b
	case "ensure_final_newline":
		b, err := parseBoolVal(c.EnsureFinalNewline)
		if err != nil {
			return key, "", err
		}
		c.EnsureFinalNewline = b
	case "scroll_off":
		n, err := strconv.Atoi(val)
		if err != nil || n < 0 || n > 10 {
			return key, "", fmt.Errorf("scroll_off must be 0..10")
		}
		c.ScrollOff = n
	case "show_sidebar":
		b, err := parseBoolVal(c.ShowSidebar)
		if err != nil {
			return key, "", err
		}
		c.ShowSidebar = b
	case "show_bottom_panel":
		b, err := parseBoolVal(c.ShowBottomPanel)
		if err != nil {
			return key, "", err
		}
		c.ShowBottomPanel = b
	case "sidebar_width":
		n, err := strconv.Atoi(val)
		if err != nil || (n != 0 && (n < 18 || n > 48)) {
			return key, "", fmt.Errorf("sidebar_width must be 0 (auto) or 18..48")
		}
		c.SidebarWidth = n
	case "bottom_height":
		n, err := strconv.Atoi(val)
		if err != nil || (n != 0 && (n < 6 || n > 24)) {
			return key, "", fmt.Errorf("bottom_height must be 0 (auto) or 6..24")
		}
		c.BottomHeight = n
	case "live_diagnostics":
		b, err := parseBoolVal(c.LiveDiagnostics)
		if err != nil {
			return key, "", err
		}
		c.LiveDiagnostics = b
	case "sessions":
		b, err := parseBoolVal(c.Sessions)
		if err != nil {
			return key, "", err
		}
		c.Sessions = b
	case "auto_save_on_run":
		b, err := parseBoolVal(c.AutoSaveOnRun)
		if err != nil {
			return key, "", err
		}
		c.AutoSaveOnRun = b
	case "gopls":
		if !containsStr(ValidGoplsModes, val) {
			return key, "", fmt.Errorf("gopls must be one of %s", strings.Join(ValidGoplsModes, ", "))
		}
		c.Gopls = val
	case "problem_underline":
		if !containsStr(ValidUnderlines, val) {
			return key, "", fmt.Errorf("problem_underline must be one of %s", strings.Join(ValidUnderlines, ", "))
		}
		c.ProblemUnderline = val
	case "active_frame":
		if !containsStr(ValidActiveFrames, val) {
			return key, "", fmt.Errorf("active_frame must be one of %s", strings.Join(ValidActiveFrames, ", "))
		}
		c.ActiveFrame = val
	case "true_color":
		if !containsStr(ValidTrueColor, val) {
			return key, "", fmt.Errorf("true_color must be one of %s", strings.Join(ValidTrueColor, ", "))
		}
		c.TrueColor = val
	case "prefer_debugger":
		if !containsStr(ValidDebuggers, val) {
			return key, "", fmt.Errorf("prefer_debugger must be one of %s", strings.Join(ValidDebuggers, ", "))
		}
		c.PreferDebugger = val
	default:
		return key, "", fmt.Errorf("unknown setting %q (run :settings to view all)", rawKey)
	}
	c.Normalize()
	out, _ := c.GetString(key)
	return key, out, nil
}

// Step adjusts a setting forward (delta=+1) or backward (delta=-1) for interactive UI navigation.
func (c *Config) Step(key string, delta int) (string, error) {
	for _, sp := range Specs() {
		if sp.Key != key {
			continue
		}
		cur, _ := c.GetString(key)
		switch sp.Type {
		case "bool":
			_, v, err := c.SetByKey(key, "toggle")
			return v, err
		case "enum":
			idx := 0
			for i, o := range sp.Options {
				if o == cur {
					idx = i
					break
				}
			}
			nextIdx := (idx + delta) % len(sp.Options)
			if nextIdx < 0 {
				nextIdx += len(sp.Options)
			}
			_, v, err := c.SetByKey(key, sp.Options[nextIdx])
			return v, err
		case "int":
			n, _ := strconv.Atoi(cur)
			step := sp.Step
			if step <= 0 {
				step = 1
			}
			next := n + delta*step
			if key == "sidebar_width" && n == 0 && delta > 0 {
				next = 24
			} else if key == "sidebar_width" && next < 18 && next > 0 {
				if delta < 0 {
					next = 0
				} else {
					next = 18
				}
			} else if key == "bottom_height" && n == 0 && delta > 0 {
				next = 10
			} else if key == "bottom_height" && next < 6 && next > 0 {
				if delta < 0 {
					next = 0
				} else {
					next = 6
				}
			}
			if next < sp.Min {
				next = sp.Min
			}
			if next > sp.Max {
				next = sp.Max
			}
			_, v, err := c.SetByKey(key, strconv.Itoa(next))
			return v, err
		}
	}
	return "", fmt.Errorf("unknown setting %q", key)
}

// ResetKey resets a single setting back to its default value.
func (c *Config) ResetKey(key string) (string, error) {
	def := Default()
	val, ok := def.GetString(key)
	if !ok {
		return "", fmt.Errorf("unknown setting %q", key)
	}
	_, out, err := c.SetByKey(key, val)
	return out, err
}

func containsStr(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}
