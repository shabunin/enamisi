package ui

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Rect defines a 0-indexed terminal region.
type Rect struct {
	X int
	Y int
	W int
	H int
}

// Contains checks whether (col, row) is inside the rectangle.
func (r Rect) Contains(col, row int) bool {
	return col >= r.X && col < r.X+r.W && row >= r.Y && row < r.Y+r.H
}

// Hitbox maps a clickable screen span to an IDE action.
type Hitbox struct {
	Row      int
	ColStart int
	ColEnd   int
	Kind     string
	Payload  string
	Line     int
}

// HitboxSink is a callback used by interactive UI components to register mouse hitboxes during rendering.
type HitboxSink func(row, colStart, colEnd int, kind, payload string, line int)

// Variant defines semantic component styling across the UI component library.
type Variant string

const (
	VariantDefault Variant = "default"
	VariantPrimary Variant = "primary" // active purple pill (bg 62, fg 231)
	VariantAccent  Variant = "accent"  // active blue/teal pill (bg 24, fg 231)
	VariantSuccess Variant = "success" // green action pill (bg 28, fg 231)
	VariantEmerald Variant = "emerald" // dark green pill (bg 22, fg 156)
	VariantWarning Variant = "warning" // amber/orange pill (bg 130/166, fg 231)
	VariantDanger  Variant = "danger"  // red destructive pill (bg 160/52, fg 231/210)
	VariantInfo    Variant = "info"    // cyan/teal pill (bg 30, fg 231)
	VariantMuted   Variant = "muted"   // subtle dark pill (bg 236, fg 248)
	VariantSurface Variant = "surface" // neutral button surface (bg 237, fg 252)
	VariantHint    Variant = "hint"    // vimperator purple tint (bg 53, fg 231)
)

// ThemePalette defines the live ANSI 256-color palette for TUI chrome and syntax highlighting.
type ThemePalette struct {
	Name           string
	BrandBadge     string
	Accent         string
	BorderActive   string
	BorderInactive string
	TabActive      string
	TabInactive    string
	LineNumActive  string
	LineNumDim     string
	CurLineBg      string
	CursorBgFg     string
	SelBg          string

	// Syntax colors
	Ident    string
	Keyword  string
	Type     string
	Func     string
	Upper    string
	String   string
	Number   string
	Comment  string
	Preproc  string
	StatusBg string
}

var themePalettes = map[string]ThemePalette{
	"charm": {
		Name:           "charm",
		BrandBadge:     "\x1b[1;48;5;62;38;5;231m",
		Accent:         "\x1b[38;5;81m",
		BorderActive:   "\x1b[38;5;141m",
		BorderInactive: "\x1b[38;5;240m",
		TabActive:      "\x1b[1;48;5;24;38;5;231m",
		TabInactive:    "\x1b[48;5;236;38;5;250m",
		LineNumActive:  "\x1b[1;38;5;81m",
		LineNumDim:     "\x1b[38;5;242m",
		CurLineBg:      "\x1b[48;5;235m",
		CursorBgFg:     "\x1b[1;48;5;39;38;5;16m",
		SelBg:          "\x1b[48;5;25m",
		Ident:          "\x1b[38;5;252m",
		Keyword:        "\x1b[38;5;176m",
		Type:           "\x1b[38;5;81m",
		Func:           "\x1b[38;5;117m",
		Upper:          "\x1b[38;5;222m",
		String:         "\x1b[38;5;114m",
		Number:         "\x1b[38;5;214m",
		Comment:        "\x1b[38;5;244m",
		Preproc:        "\x1b[38;5;209m",
		StatusBg:       "\x1b[48;5;235m",
	},
	"tokyo-night": {
		Name:           "tokyo-night",
		BrandBadge:     "\x1b[1;48;5;68;38;5;231m",
		Accent:         "\x1b[38;5;111m",
		BorderActive:   "\x1b[38;5;111m",
		BorderInactive: "\x1b[38;5;238m",
		TabActive:      "\x1b[1;48;5;60;38;5;153m",
		TabInactive:    "\x1b[48;5;235;38;5;247m",
		LineNumActive:  "\x1b[1;38;5;111m",
		LineNumDim:     "\x1b[38;5;240m",
		CurLineBg:      "\x1b[48;5;234m",
		CursorBgFg:     "\x1b[1;48;5;111;38;5;16m",
		SelBg:          "\x1b[48;5;24m",
		Ident:          "\x1b[38;5;189m",
		Keyword:        "\x1b[38;5;141m",
		Type:           "\x1b[38;5;80m",
		Func:           "\x1b[38;5;111m",
		Upper:          "\x1b[38;5;215m",
		String:         "\x1b[38;5;149m",
		Number:         "\x1b[38;5;209m",
		Comment:        "\x1b[38;5;60m",
		Preproc:        "\x1b[38;5;117m",
		StatusBg:       "\x1b[48;5;234m",
	},
	"gruvbox": {
		Name:           "gruvbox",
		BrandBadge:     "\x1b[1;48;5;130;38;5;230m",
		Accent:         "\x1b[38;5;214m",
		BorderActive:   "\x1b[38;5;214m",
		BorderInactive: "\x1b[38;5;239m",
		TabActive:      "\x1b[1;48;5;94;38;5;223m",
		TabInactive:    "\x1b[48;5;236;38;5;248m",
		LineNumActive:  "\x1b[1;38;5;214m",
		LineNumDim:     "\x1b[38;5;243m",
		CurLineBg:      "\x1b[48;5;236m",
		CursorBgFg:     "\x1b[1;48;5;214;38;5;16m",
		SelBg:          "\x1b[48;5;58m",
		Ident:          "\x1b[38;5;223m",
		Keyword:        "\x1b[38;5;167m",
		Type:           "\x1b[38;5;214m",
		Func:           "\x1b[38;5;142m",
		Upper:          "\x1b[38;5;108m",
		String:         "\x1b[38;5;142m",
		Number:         "\x1b[38;5;175m",
		Comment:        "\x1b[38;5;245m",
		Preproc:        "\x1b[38;5;108m",
		StatusBg:       "\x1b[48;5;236m",
	},
	"catppuccin": {
		Name:           "catppuccin",
		BrandBadge:     "\x1b[1;48;5;141;38;5;16m",
		Accent:         "\x1b[38;5;183m",
		BorderActive:   "\x1b[38;5;183m",
		BorderInactive: "\x1b[38;5;239m",
		TabActive:      "\x1b[1;48;5;97;38;5;231m",
		TabInactive:    "\x1b[48;5;235;38;5;250m",
		LineNumActive:  "\x1b[1;38;5;183m",
		LineNumDim:     "\x1b[38;5;242m",
		CurLineBg:      "\x1b[48;5;235m",
		CursorBgFg:     "\x1b[1;48;5;211;38;5;16m",
		SelBg:          "\x1b[48;5;54m",
		Ident:          "\x1b[38;5;189m",
		Keyword:        "\x1b[38;5;183m",
		Type:           "\x1b[38;5;223m",
		Func:           "\x1b[38;5;117m",
		Upper:          "\x1b[38;5;216m",
		String:         "\x1b[38;5;151m",
		Number:         "\x1b[38;5;216m",
		Comment:        "\x1b[38;5;244m",
		Preproc:        "\x1b[38;5;211m",
		StatusBg:       "\x1b[48;5;235m",
	},
	"monokai": {
		Name:           "monokai",
		BrandBadge:     "\x1b[1;48;5;197;38;5;231m",
		Accent:         "\x1b[38;5;148m",
		BorderActive:   "\x1b[38;5;197m",
		BorderInactive: "\x1b[38;5;239m",
		TabActive:      "\x1b[1;48;5;52;38;5;231m",
		TabInactive:    "\x1b[48;5;236;38;5;249m",
		LineNumActive:  "\x1b[1;38;5;148m",
		LineNumDim:     "\x1b[38;5;242m",
		CurLineBg:      "\x1b[48;5;236m",
		CursorBgFg:     "\x1b[1;48;5;148;38;5;16m",
		SelBg:          "\x1b[48;5;59m",
		Ident:          "\x1b[38;5;231m",
		Keyword:        "\x1b[38;5;197m",
		Type:           "\x1b[38;5;81m",
		Func:           "\x1b[38;5;148m",
		Upper:          "\x1b[38;5;81m",
		String:         "\x1b[38;5;186m",
		Number:         "\x1b[38;5;141m",
		Comment:        "\x1b[38;5;243m",
		Preproc:        "\x1b[38;5;197m",
		StatusBg:       "\x1b[48;5;235m",
	},
	"nord": {
		Name:           "nord",
		BrandBadge:     "\x1b[1;48;5;67;38;5;231m",
		Accent:         "\x1b[38;5;110m",
		BorderActive:   "\x1b[38;5;110m",
		BorderInactive: "\x1b[38;5;239m",
		TabActive:      "\x1b[1;48;5;24;38;5;195m",
		TabInactive:    "\x1b[48;5;236;38;5;250m",
		LineNumActive:  "\x1b[1;38;5;110m",
		LineNumDim:     "\x1b[38;5;242m",
		CurLineBg:      "\x1b[48;5;235m",
		CursorBgFg:     "\x1b[1;48;5;110;38;5;16m",
		SelBg:          "\x1b[48;5;24m",
		Ident:          "\x1b[38;5;254m",
		Keyword:        "\x1b[38;5;110m",
		Type:           "\x1b[38;5;109m",
		Func:           "\x1b[38;5;116m",
		Upper:          "\x1b[38;5;222m",
		String:         "\x1b[38;5;150m",
		Number:         "\x1b[38;5;175m",
		Comment:        "\x1b[38;5;243m",
		Preproc:        "\x1b[38;5;109m",
		StatusBg:       "\x1b[48;5;235m",
	},
	// Weight and slant stand for colours here, and the grays. Each ends those of the one before it, as
	// the text of a line is drawn with one after the other. What names its colours itself goes through
	// InkANSI.
	inkTheme: {
		Name:           inkTheme,
		BrandBadge:     "\x1b[1m" + InkFill(0) + InkGray(255),
		Accent:         InkGray(0),
		BorderActive:   InkGray(0),
		BorderInactive: InkGray(170),
		TabActive:      "\x1b[1m" + InkFill(60) + InkGray(255),
		TabInactive:    InkFill(230) + InkGray(50),
		LineNumActive:  "\x1b[1m" + InkGray(0),
		LineNumDim:     InkGray(145),
		CurLineBg:      "", // a whole line drawn again for each step of the cursor is slow there
		CursorBgFg:     "\x1b[1m" + InkFill(0) + InkGray(255),
		SelBg:          InkFill(205),
		Ident:          "\x1b[22;23m" + InkGray(0),
		Keyword:        "\x1b[22;23;1m" + InkGray(0),
		Type:           "\x1b[22;23;3m" + InkGray(60),
		Func:           "\x1b[22;23m" + InkGray(50),
		Upper:          "\x1b[22;23m" + InkGray(50),
		String:         "\x1b[22;23m" + InkGray(100),
		Number:         "\x1b[22;23m" + InkGray(80),
		Comment:        "\x1b[22;23;3m" + InkGray(125),
		Preproc:        "\x1b[22;23m" + InkGray(80),
		StatusBg:       InkFill(235),
	},
}

var (
	activeThemeName = "charm"
	activeTabWidth  = 4
)

// TrueColor says that the terminal draws colours of 24 bits. The themes that are named after a
// palette then have its colours as they are, not the nearest of the 256.
var TrueColor bool

// DrawsTrueColor reports whether the environment says that the terminal draws colours of 24 bits.
// Under tmux it may say so of the terminal outside: tmux then takes the nearest colour it has.
func DrawsTrueColor(getenv func(string) string) bool {
	c := strings.ToLower(getenv("COLORTERM"))
	return c == "truecolor" || c == "24bit"
}

// rgb is the colour of text, and rgbBg of what is behind it, from six hexadecimal digits.
func rgb(hex string) string   { return "\x1b[38;2;" + rgbParams(hex) + "m" }
func rgbBg(hex string) string { return "\x1b[48;2;" + rgbParams(hex) + "m" }

func rgbParams(hex string) string {
	n, _ := strconv.ParseUint(hex, 16, 32)
	return fmt.Sprintf("%d;%d;%d", n>>16&0xff, n>>8&0xff, n&0xff)
}

// exactPalettes are the colours of the palettes that the themes are named after, as their authors
// give them, for a terminal that draws them. A field that is left out stays as the theme has it.
var exactPalettes = map[string]ThemePalette{
	"tokyo-night": {
		Accent: rgb("7aa2f7"), BorderActive: rgb("7aa2f7"), LineNumActive: "\x1b[1m" + rgb("7aa2f7"), LineNumDim: rgb("3b4261"),
		CurLineBg: rgbBg("292e42"), SelBg: rgbBg("283457"), StatusBg: rgbBg("16161e"),
		Ident: rgb("c0caf5"), Keyword: rgb("bb9af7"), Type: rgb("2ac3de"), Func: rgb("7aa2f7"), Upper: rgb("e0af68"),
		String: rgb("9ece6a"), Number: rgb("ff9e64"), Comment: rgb("565f89"), Preproc: rgb("7dcfff"),
	},
	"gruvbox": {
		Accent: rgb("fabd2f"), BorderActive: rgb("fabd2f"), LineNumActive: "\x1b[1m" + rgb("fabd2f"), LineNumDim: rgb("7c6f64"),
		CurLineBg: rgbBg("3c3836"), SelBg: rgbBg("504945"), StatusBg: rgbBg("3c3836"),
		Ident: rgb("ebdbb2"), Keyword: rgb("fb4934"), Type: rgb("fabd2f"), Func: rgb("b8bb26"), Upper: rgb("8ec07c"),
		String: rgb("b8bb26"), Number: rgb("d3869b"), Comment: rgb("928374"), Preproc: rgb("8ec07c"),
	},
	"catppuccin": {
		Accent: rgb("cba6f7"), BorderActive: rgb("cba6f7"), LineNumActive: "\x1b[1m" + rgb("b4befe"), LineNumDim: rgb("585b70"),
		CurLineBg: rgbBg("313244"), SelBg: rgbBg("45475a"), StatusBg: rgbBg("181825"),
		Ident: rgb("cdd6f4"), Keyword: rgb("cba6f7"), Type: rgb("f9e2af"), Func: rgb("89b4fa"), Upper: rgb("fab387"),
		String: rgb("a6e3a1"), Number: rgb("fab387"), Comment: rgb("6c7086"), Preproc: rgb("f5c2e7"),
	},
	"monokai": {
		Accent: rgb("a6e22e"), BorderActive: rgb("f92672"), LineNumActive: "\x1b[1m" + rgb("a6e22e"), LineNumDim: rgb("90908a"),
		CurLineBg: rgbBg("3e3d32"), SelBg: rgbBg("49483e"), StatusBg: rgbBg("1e1f1c"),
		Ident: rgb("f8f8f2"), Keyword: rgb("f92672"), Type: rgb("66d9ef"), Func: rgb("a6e22e"), Upper: rgb("66d9ef"),
		String: rgb("e6db74"), Number: rgb("ae81ff"), Comment: rgb("75715e"), Preproc: rgb("f92672"),
	},
	"nord": {
		Accent: rgb("88c0d0"), BorderActive: rgb("88c0d0"), LineNumActive: "\x1b[1m" + rgb("88c0d0"), LineNumDim: rgb("4c566a"),
		CurLineBg: rgbBg("3b4252"), SelBg: rgbBg("434c5e"), StatusBg: rgbBg("3b4252"),
		Ident: rgb("d8dee9"), Keyword: rgb("81a1c1"), Type: rgb("8fbcbb"), Func: rgb("88c0d0"), Upper: rgb("ebcb8b"),
		String: rgb("a3be8c"), Number: rgb("b48ead"), Comment: rgb("616e88"), Preproc: rgb("5e81ac"),
	},
}

// exact is a theme with the colours of its palette as they are, where there are such.
func exact(p ThemePalette) ThemePalette {
	e, ok := exactPalettes[p.Name]
	if !ok {
		return p
	}
	to, from := reflect.ValueOf(&p).Elem(), reflect.ValueOf(e)
	for i := 0; i < from.NumField(); i++ {
		if s := from.Field(i).String(); s != "" {
			to.Field(i).SetString(s)
		}
	}
	return p
}

// SetRenderSettings configures the active theme palette and tab expansion width globally across the UI library.
func SetRenderSettings(themeName string, tabWidth int) {
	if _, ok := themePalettes[themeName]; ok {
		activeThemeName = themeName
	} else {
		activeThemeName = "charm"
	}
	if tabWidth == 2 || tabWidth == 4 || tabWidth == 8 {
		activeTabWidth = tabWidth
	} else {
		activeTabWidth = 4
	}
}

// CurrentTheme returns the active ThemePalette.
func CurrentTheme() ThemePalette {
	p, ok := themePalettes[activeThemeName]
	if !ok {
		p = themePalettes["charm"]
	}
	if !TrueColor {
		return p
	}
	if activeExact.Name != p.Name {
		activeExact = exact(p)
	}
	return activeExact
}

// activeExact is the theme in use with its exact colours, made once for it.
var activeExact ThemePalette

// CurrentTabWidth returns the active tab width (2, 4, or 8).
func CurrentTabWidth() int {
	if activeTabWidth == 2 || activeTabWidth == 4 || activeTabWidth == 8 {
		return activeTabWidth
	}
	return 4
}

// CurrentTabSpaces returns spaces matching CurrentTabWidth().
func CurrentTabSpaces() string {
	return strings.Repeat(" ", CurrentTabWidth())
}

// StripANSI removes ANSI CSI escape sequences for exact cell-width measurement.
func StripANSI(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	i := 0
	for i < len(s) {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			i += 2
			for i < len(s) && !((s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= 'a' && s[i] <= 'z')) {
				i++
			}
			if i < len(s) {
				i++
			}
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// RuneWidth returns the terminal cell width (0, 1, or 2) of a Unicode rune using pure Go stdlib rules.
// Handles combining marks, variation selectors, CJK/Fullwidth blocks, and double-width emoji glyphs (e.g. ⚡).
func RuneWidth(r rune) int {
	if r == 0 || r == 0x200d || r == 0xfe0e || r == 0xfe0f {
		return 0
	}
	if r < 0x20 || (r >= 0x7f && r < 0xa0) {
		return 0
	}
	if r < 0x300 {
		return 1
	}
	if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) {
		return 0
	}
	// Marks that say something about the text and take no place: a byte order mark at the head
	// of a file, a zero-width space, a mark of direction.
	if unicode.Is(unicode.Cf, r) {
		return 0
	}
	// Double-width East Asian / Fullwidth / Emoji presentation codepoints
	switch {
	case r >= 0x1100 && r <= 0x115f,
		r == 0x231a || r == 0x231b,
		r >= 0x23e9 && r <= 0x23ec,
		r == 0x23f0 || r == 0x23f3,
		r == 0x25fd || r == 0x25fe,
		r == 0x2614 || r == 0x2615,
		r >= 0x2648 && r <= 0x2653,
		r == 0x267f || r == 0x2693 || r == 0x26a1,
		r == 0x26aa || r == 0x26ab,
		r == 0x26bd || r == 0x26be,
		r == 0x26c4 || r == 0x26c5,
		r == 0x26ce || r == 0x26d4 || r == 0x26ea,
		r == 0x26f2 || r == 0x26f3 || r == 0x26f5 || r == 0x26fa || r == 0x26fd,
		r == 0x2705 || r == 0x270a || r == 0x270b || r == 0x2728,
		r == 0x274c || r == 0x274e,
		r >= 0x2753 && r <= 0x2755,
		r == 0x2757,
		r >= 0x2795 && r <= 0x2797,
		r == 0x27b0 || r == 0x27bf,
		r == 0x2b1b || r == 0x2b1c || r == 0x2b50 || r == 0x2b55,
		r >= 0x2e80 && r <= 0xa4cf && r != 0x303f,
		r >= 0xac00 && r <= 0xd7a3,
		r >= 0xf900 && r <= 0xfaff,
		r >= 0xfe10 && r <= 0xfe19,
		r >= 0xfe30 && r <= 0xfe6f,
		r >= 0xff00 && r <= 0xff60,
		r >= 0xffe0 && r <= 0xffe6,
		r >= 0x1f300 && r <= 0x1faff,
		r >= 0x20000 && r <= 0x3fffd:
		return 2
	}
	return 1
}

// VisibleWidth measures printable terminal cell width (accounting for ANSI escapes and wide Unicode glyphs).
func VisibleWidth(s string) int {
	w := 0
	for i := 0; i < len(s); {
		b := s[i]
		if b == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			i += 2
			for i < len(s) && !((s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= 'a' && s[i] <= 'z')) {
				i++
			}
			if i < len(s) {
				i++
			}
			continue
		}
		if b < 0x80 {
			i++
			if b >= 0x20 && b != 0x7f {
				w++
			}
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		w += RuneWidth(r)
		i += size
	}
	return w
}

func truncateANSIWithWidth(s string, maxCols int) (string, int) {
	if maxCols <= 0 {
		return "", 0
	}
	// Fast path: inspect string without allocation first
	vis := 0
	clipped := false
	hasANSI := false
	i := 0
	clipIdx := len(s)
	for i < len(s) {
		b := s[i]
		if b == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			hasANSI = true
			i += 2
			for i < len(s) && !((s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= 'a' && s[i] <= 'z')) {
				i++
			}
			if i < len(s) {
				i++
			}
			continue
		}
		if b < 0x80 {
			rw := 0
			if b >= 0x20 && b != 0x7f {
				rw = 1
			}
			if vis+rw > maxCols {
				clipped = true
				clipIdx = i
				break
			}
			vis += rw
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		rw := RuneWidth(r)
		if vis+rw > maxCols {
			clipped = true
			clipIdx = i
			break
		}
		vis += rw
		i += size
	}
	if !clipped {
		return s, vis
	}
	if !hasANSI {
		return s[:clipIdx] + "\x1b[0m", vis
	}
	return s[:clipIdx] + "\x1b[0m", vis
}

// TruncateANSI truncates an ANSI-styled string to at most maxCols visible cells and appends reset if clipped.
func TruncateANSI(s string, maxCols int) string {
	t, _ := truncateANSIWithWidth(s, maxCols)
	return t
}

// SliceANSI skips the first skipCols visible terminal cells of an ANSI-styled string (while preserving
// active SGR escape sequences encountered in the skipped prefix) and returns up to maxCols visible cells.
func SliceANSI(s string, skipCols, maxCols int) string {
	if skipCols <= 0 {
		return TruncateANSI(s, maxCols)
	}
	if maxCols <= 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	vis := 0
	outVis := 0
	i := 0
	for i < len(s) {
		ch := s[i]
		if ch == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			start := i
			i += 2
			for i < len(s) && !((s[i] >= 'A' && s[i] <= 'Z') || (s[i] >= 'a' && s[i] <= 'z')) {
				i++
			}
			if i < len(s) {
				i++
			}
			b.WriteString(s[start:i])
			continue
		}
		var size int
		var rw int
		if ch < 0x80 {
			size = 1
			if ch >= 0x20 && ch != 0x7f {
				rw = 1
			}
		} else {
			var r rune
			r, size = utf8.DecodeRuneInString(s[i:])
			rw = RuneWidth(r)
		}
		if vis+rw <= skipCols {
			vis += rw
			i += size
			continue
		}
		if vis < skipCols && vis+rw > skipCols {
			// Wide glyph straddling the left scroll edge: replace remaining column with a space
			pad := (vis + rw) - skipCols
			if outVis+pad > maxCols {
				break
			}
			for k := 0; k < pad; k++ {
				b.WriteByte(' ')
			}
			vis += rw
			outVis += pad
			i += size
			continue
		}
		if outVis+rw > maxCols {
			break
		}
		b.WriteString(s[i : i+size])
		vis += rw
		outVis += rw
		i += size
	}
	b.WriteString("\x1b[0m")
	return b.String()
}

const fitSpaces64 = "                                                                "

// FitANSI truncates or right-pads an ANSI-styled string to exactly width visible cells.
func FitANSI(s string, width int) string {
	if width <= 0 {
		return ""
	}
	t, vis := truncateANSIWithWidth(s, width)
	pad := width - vis
	if pad <= 0 {
		return t
	}
	if pad <= len(fitSpaces64) {
		return t + fitSpaces64[:pad]
	}
	return t + strings.Repeat(" ", pad)
}

// WrapText word-wraps plain text to lines of at most maxCols visible terminal cells.
// Words longer than maxCols are broken cleanly on rune boundaries so nothing overflows.
func WrapText(s string, maxCols int) []string {
	if maxCols < 1 {
		maxCols = 1
	}
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	var out []string
	for _, para := range strings.Split(s, "\n") {
		words := strings.Fields(para)
		if len(words) == 0 {
			continue
		}
		cur := ""
		curW := 0
		flush := func() {
			if cur != "" {
				out = append(out, cur)
				cur = ""
				curW = 0
			}
		}
		for _, w := range words {
			ww := VisibleWidth(w)
			if ww > maxCols {
				flush()
				var chunk strings.Builder
				chunkW := 0
				for _, r := range w {
					rw := RuneWidth(r)
					if chunkW > 0 && chunkW+rw > maxCols {
						out = append(out, chunk.String())
						chunk.Reset()
						chunkW = 0
					}
					chunk.WriteRune(r)
					chunkW += rw
				}
				if chunk.Len() > 0 {
					cur = chunk.String()
					curW = chunkW
				}
				continue
			}
			if curW == 0 {
				cur = w
				curW = ww
			} else if curW+1+ww <= maxCols {
				cur += " " + w
				curW += 1 + ww
			} else {
				flush()
				cur = w
				curW = ww
			}
		}
		flush()
	}
	return out
}

// VariantANSI returns the ANSI escape prefix for a semantic UI variant.
func VariantANSI(v Variant) string {
	switch v {
	case VariantPrimary:
		return "\x1b[1;48;5;62;38;5;231m"
	case VariantAccent:
		return "\x1b[1;48;5;24;38;5;231m"
	case VariantSuccess:
		return "\x1b[1;48;5;28;38;5;231m"
	case VariantEmerald:
		return "\x1b[1;48;5;22;38;5;156m"
	case VariantWarning:
		return "\x1b[1;48;5;130;38;5;231m"
	case VariantDanger:
		return "\x1b[1;48;5;160;38;5;231m"
	case VariantInfo:
		return "\x1b[1;48;5;30;38;5;231m"
	case VariantMuted:
		return "\x1b[48;5;236;38;5;248m"
	case VariantSurface:
		return "\x1b[48;5;237;38;5;252m"
	case VariantHint:
		return "\x1b[1;48;5;53;38;5;231m"
	default:
		return "\x1b[48;5;237;38;5;250m"
	}
}

// Badge renders a semantic badge pill (` label `) using the component library palette.
func Badge(label string, v Variant) string {
	return VariantANSI(v) + " " + label + " \x1b[0m"
}

// Checkbox renders a standardized interactive TUI checkbox (`[✓]`, `[◐]`, or `[ ]`).
func Checkbox(state string) string {
	switch state {
	case "checked":
		return "\x1b[1;38;5;114m[✓]\x1b[0m"
	case "partial":
		return "\x1b[1;38;5;220m[◐]\x1b[0m"
	default:
		return "\x1b[38;5;244m[ ]\x1b[0m"
	}
}

// BoxTop renders a single-line rounded top border with an embedded title.
func BoxTop(title string, width int, borderColor string) string {
	return BoxTopWithRight(title, "", width, borderColor)
}

// BoxTopWithRight renders a rounded top border with a left title and an optional right-aligned badge.
func BoxTopWithRight(title, right string, width int, borderColor string) string {
	if width < 4 {
		return strings.Repeat("─", width)
	}
	inner := width - 2
	rightVis := VisibleWidth(right)
	if right == "" || rightVis+4 > inner {
		titleVis := VisibleWidth(title)
		if titleVis > inner-2 {
			title = TruncateANSI(title, inner-2)
			titleVis = VisibleWidth(title)
		}
		leftDash := 1
		rightDash := inner - leftDash - titleVis
		if rightDash < 0 {
			rightDash = 0
		}
		return borderColor + "╭" + strings.Repeat("─", leftDash) + "\x1b[0m" + title + borderColor + strings.Repeat("─", rightDash) + "╮\x1b[0m"
	}
	maxTitle := inner - rightVis - 3
	if maxTitle < 0 {
		maxTitle = 0
	}
	titleVis := VisibleWidth(title)
	if titleVis > maxTitle {
		title = TruncateANSI(title, maxTitle)
		titleVis = VisibleWidth(title)
	}
	midDash := inner - 1 - titleVis - rightVis - 1
	if midDash < 0 {
		midDash = 0
	}
	return borderColor + "╭─\x1b[0m" + title + borderColor + strings.Repeat("─", midDash) + "\x1b[0m" + right + borderColor + "─╮\x1b[0m"
}

// BoxRow renders one bordered content row of exact cell width.
func BoxRow(content string, width int, borderColor string) string {
	if width < 3 {
		return FitANSI(content, width)
	}
	inner := width - 2
	return borderColor + "│\x1b[0m" + FitANSI(content, inner) + borderColor + "│\x1b[0m"
}

// BoxBottom renders a rounded bottom border of exact cell width.
func BoxBottom(footer string, width int, borderColor string) string {
	if width < 4 {
		return strings.Repeat("─", width)
	}
	inner := width - 2
	if footer == "" {
		return borderColor + "╰" + strings.Repeat("─", inner) + "╯\x1b[0m"
	}
	fVis := VisibleWidth(footer)
	if fVis > inner-2 {
		footer = TruncateANSI(footer, inner-2)
		fVis = VisibleWidth(footer)
	}
	rightDash := inner - 1 - fVis
	if rightDash < 0 {
		rightDash = 0
	}
	return borderColor + "╰─\x1b[0m" + footer + borderColor + strings.Repeat("─", rightDash) + "╯\x1b[0m"
}

// BoxDivider renders an in-panel horizontal section divider (`├─ TITLE ──── RIGHT ─┤`).
func BoxDivider(title, right string, width int, borderColor string) string {
	if width < 4 {
		return strings.Repeat("─", width)
	}
	inner := width - 2
	rightVis := VisibleWidth(right)
	if right == "" || rightVis+4 > inner {
		titleVis := VisibleWidth(title)
		if titleVis > inner-2 {
			title = TruncateANSI(title, inner-2)
			titleVis = VisibleWidth(title)
		}
		leftDash := 1
		rightDash := inner - leftDash - titleVis
		if rightDash < 0 {
			rightDash = 0
		}
		return borderColor + "├" + strings.Repeat("─", leftDash) + "\x1b[0m" + title + borderColor + strings.Repeat("─", rightDash) + "┤\x1b[0m"
	}
	maxTitle := inner - rightVis - 3
	if maxTitle < 0 {
		maxTitle = 0
	}
	titleVis := VisibleWidth(title)
	if titleVis > maxTitle {
		title = TruncateANSI(title, maxTitle)
		titleVis = VisibleWidth(title)
	}
	midDash := inner - 1 - titleVis - rightVis - 1
	if midDash < 0 {
		midDash = 0
	}
	return borderColor + "├─\x1b[0m" + title + borderColor + strings.Repeat("─", midDash) + "\x1b[0m" + right + borderColor + "─┤\x1b[0m"
}

// HorizontalRule renders an interior horizontal divider line inside a modal or pane.
func HorizontalRule(innerW int, color string) string {
	if color == "" {
		color = "\x1b[38;5;242m"
	}
	w := innerW - 2
	if w < 1 {
		w = 1
	}
	return " " + color + strings.Repeat("─", w) + "\x1b[0m"
}

// ModalSpec configures an interactive floating modal window in the UI library.
type ModalSpec struct {
	ID       string
	Rect     Rect
	Title    string
	Closable bool // renders a clickable [✕] close button on the top-right border
}

// RenderInteractiveModal draws a bordered floating modal window, registers modal-surface hitboxes so clicks
// inside the modal never leak through to underlying panels, optionally renders a clickable top-right [✕]
// close button, and passes the interior body Rect + HitboxSink to contentFn for interactive controls.
func RenderInteractiveModal(out *strings.Builder, spec ModalSpec, sink HitboxSink, contentFn func(body Rect, sink HitboxSink) []string) {
	border := CurrentTheme().BorderActive
	x, y, w, h := spec.Rect.X, spec.Rect.Y, spec.Rect.W, spec.Rect.H
	if w < 6 {
		w = 6
	}
	if h < 3 { // a frame and a row in it; dialogs are made four high by fitDialog, popups of a key three
		h = 3
	}
	innerW := w - 2
	innerH := h - 2
	body := Rect{X: x + 1, Y: y + 1, W: innerW, H: innerH}

	// 1. Register modal surface capture hitboxes FIRST so child controls and close buttons registered
	// afterwards take priority during top-down hitbox matching, while clicks on empty modal space
	// stay trapped inside the modal instead of falling through to underlying panels.
	if sink != nil {
		for row := y; row < y+h; row++ {
			sink(row, x, x+w-1, "modal-body", spec.ID, 0)
		}
	}

	// 2. Render top border with optional clickable [✕] close badge
	titleStyled := "\x1b[1;38;5;231m" + spec.Title + "\x1b[0m"
	var topLine string
	if spec.Closable && w >= 12 {
		closeBadge := Badge("✕", VariantMuted)
		closeW := VisibleWidth(closeBadge)
		topLine = BoxTopWithRight(titleStyled, closeBadge, w, border)
		if sink != nil && closeW+4 <= innerW {
			// BoxTopWithRight ends with `<right>─╮` (2 border cells on the right).
			rightStart := x + w - 2 - closeW
			rightEnd := x + w - 3
			if rightEnd >= rightStart {
				sink(y, rightStart, rightEnd, "modal-close", spec.ID, 0)
			}
		}
	} else {
		topLine = BoxTop(titleStyled, w, border)
	}

	// 3. Render interactive modal interior (child hitboxes registered on top of modal-body)
	var rows []string
	if contentFn != nil {
		rows = contentFn(body, sink)
	}

	out.WriteString(fmt.Sprintf("\x1b[%d;%dH%s", y+1, x+1, topLine))
	for i := 0; i < innerH; i++ {
		line := ""
		if i < len(rows) {
			line = rows[i]
		}
		out.WriteString(fmt.Sprintf("\x1b[%d;%dH\x1b[48;5;234m%s\x1b[0m", y+2+i, x+1, BoxRow(line, w, border)))
	}
	out.WriteString(fmt.Sprintf("\x1b[%d;%dH%s", y+h, x+1, BoxBottom("", w, border)))
}

// RenderModal draws a bordered floating modal window at 0-indexed (x, y) of size (w, h).
func RenderModal(out *strings.Builder, x, y, w, h int, title string, contentFn func(innerW, innerH int) []string) {
	RenderInteractiveModal(out, ModalSpec{
		Rect:  Rect{X: x, Y: y, W: w, H: h},
		Title: title,
	}, nil, func(body Rect, _ HitboxSink) []string {
		if contentFn == nil {
			return nil
		}
		return contentFn(body.W, body.H)
	})
}

// RenderToggleSwitch renders a clickable boolean toggle switch (`● ON ` / `○ OFF`) and registers its hitbox.
func RenderToggleSwitch(row, col int, on, selected bool, kind, payload string, line int, sink HitboxSink) (string, int) {
	var seg string
	if on {
		if selected {
			seg = VariantANSI(VariantSuccess) + " ● ON  \x1b[0m"
		} else {
			seg = VariantANSI(VariantEmerald) + " ● ON  \x1b[0m"
		}
	} else {
		if selected {
			seg = "\x1b[1;48;5;238;38;5;252m ○ OFF \x1b[0m"
		} else {
			seg = VariantANSI(VariantMuted) + " ○ OFF \x1b[0m"
		}
	}
	w := VisibleWidth(seg)
	if sink != nil && kind != "" && w > 0 {
		sink(row, col, col+w-1, kind, payload, line)
	}
	return seg, w
}

// RenderStepper renders a clickable stepper control (`◀` value `▶`) with independent decrement (`prevKind`)
// and increment (`nextKind`) mouse hitboxes. Clicking the center value also triggers `nextKind`.
func RenderStepper(row, col int, displayValue string, valueColor string, selected bool, prevKind, nextKind, payload string, line int, sink HitboxSink) (string, int) {
	if valueColor == "" {
		valueColor = "\x1b[1;38;5;81m"
	}
	arrowStyle := VariantANSI(VariantSurface)
	if selected {
		arrowStyle = VariantANSI(VariantAccent)
	}
	prevBtn := arrowStyle + " ◀ \x1b[0m"
	nextBtn := arrowStyle + " ▶ \x1b[0m"
	valSeg := " " + valueColor + displayValue + "\x1b[0m "
	if selected {
		valSeg = "\x1b[1;48;5;236;38;5;231m " + displayValue + " \x1b[0m"
	}

	prevW := VisibleWidth(prevBtn)
	valW := VisibleWidth(valSeg)
	nextW := VisibleWidth(nextBtn)
	totalW := prevW + valW + nextW

	if sink != nil {
		if prevKind != "" && prevW > 0 {
			sink(row, col, col+prevW-1, prevKind, payload, line)
		}
		if nextKind != "" && valW+nextW > 0 {
			sink(row, col+prevW, col+totalW-1, nextKind, payload, line)
		}
	}
	return prevBtn + valSeg + nextBtn, totalW
}

// SettingControlKind selects the interactive control widget rendered inside a SettingRowSpec.
type SettingControlKind string

const (
	SettingControlToggle  SettingControlKind = "toggle"
	SettingControlStepper SettingControlKind = "stepper"
)

// SettingRowSpec configures an interactive settings form row rendered via the UI library.
type SettingRowSpec struct {
	Index        int
	Key          string
	Label        string
	Modified     bool
	Selected     bool
	Control      SettingControlKind
	BoolValue    bool
	DisplayValue string
	ValueColor   string
	SelectKind   string
	ToggleKind   string
	PrevKind     string
	NextKind     string
}

// settingControlRoom is the width that the control of a settings row is given when the column of
// the keys is placed: a control that is wider pushes the key of its own row to the left.
const settingControlRoom = 20

// RenderSettingRow renders a full-width interactive settings row with a clickable label/key selection area
// and a right-aligned interactive ToggleSwitch or Stepper control.
func RenderSettingRow(body Rect, rowOffset int, spec SettingRowSpec, sink HitboxSink) string {
	th := CurrentTheme()
	screenRow := body.Y + rowOffset
	innerW := body.W

	// Compute control width first so we can right-align the interactive control cleanly
	var ctrlStr string
	var ctrlW int
	// Measure control width via a dry-run (nil sink) first, then register at its exact final screen column
	if spec.Control == SettingControlToggle {
		_, ctrlW = RenderToggleSwitch(screenRow, body.X, spec.BoolValue, spec.Selected, "", "", 0, nil)
	} else {
		_, ctrlW = RenderStepper(screenRow, body.X, spec.DisplayValue, spec.ValueColor, spec.Selected, "", "", "", 0, nil)
	}

	ctrlCol := body.X + innerW - ctrlW - 1
	if ctrlCol < body.X+12 {
		ctrlCol = body.X + 12
	}
	leftWidth := ctrlCol - body.X
	if leftWidth < 8 {
		leftWidth = 8
	}

	// Render the interactive control at its exact screen column and register its hitboxes
	if spec.Control == SettingControlToggle {
		ctrlStr, _ = RenderToggleSwitch(screenRow, ctrlCol, spec.BoolValue, spec.Selected, spec.ToggleKind, spec.Key, spec.Index, sink)
	} else {
		ctrlStr, _ = RenderStepper(screenRow, ctrlCol, spec.DisplayValue, spec.ValueColor, spec.Selected, spec.PrevKind, spec.NextKind, spec.Key, spec.Index, sink)
	}

	// Register left/middle row selection hitbox
	if sink != nil && spec.SelectKind != "" && ctrlCol > body.X {
		sink(screenRow, body.X, ctrlCol-1, spec.SelectKind, spec.Key, spec.Index)
	}

	// Compose left section: ` modMark label  key `
	modMark := " "
	modPlain := " "
	if spec.Modified {
		modMark = "\x1b[38;5;214m*\x1b[0m"
		modPlain = "*"
	}

	keyW := 20
	if leftWidth < 40 || innerW-1-settingControlRoom < 40 {
		keyW = 0 // too narrow for the keys: for every row, not only for those with a wide control
	}
	labelW := leftWidth - 4 - keyW
	// The keys stand in one column whatever the width of the control of a row, as long as the
	// control is no wider than most are.
	if even := innerW - 1 - settingControlRoom - 4 - keyW; keyW > 0 && even >= 10 && even < labelW {
		labelW = even
		keyW = leftWidth - 4 - labelW // a narrow control leaves the key more room
	}
	if labelW < 10 {
		labelW = leftWidth - 3
		keyW = 0
	}
	label := spec.Label
	if len(label) > labelW && labelW > 1 {
		label = label[:labelW-1] + "…"
	}
	keyText := spec.Key
	if keyW > 0 && len(keyText) > keyW && keyW > 1 {
		keyText = keyText[:keyW-1] + "…"
	}

	var leftPart string
	if spec.Selected {
		var plain string
		if keyW > 0 {
			plain = fmt.Sprintf(" %s %-*s %-*s ", modPlain, labelW, label, keyW, keyText)
		} else {
			plain = fmt.Sprintf(" %s %-*s ", modPlain, labelW, label)
		}
		leftPart = th.BrandBadge + FitANSI(plain, leftWidth) + "\x1b[0m"
	} else {
		var styled string
		if keyW > 0 {
			styled = fmt.Sprintf(" %s \x1b[38;5;252m%-*s\x1b[0m \x1b[38;5;243m%-*s\x1b[0m ", modMark, labelW, label, keyW, keyText)
		} else {
			styled = fmt.Sprintf(" %s \x1b[38;5;252m%-*s\x1b[0m ", modMark, labelW, label)
		}
		leftPart = FitANSI(styled, leftWidth)
	}

	if spec.Selected {
		return FitANSI(leftPart+ctrlStr+th.BrandBadge+" \x1b[0m", innerW)
	}
	return FitANSI(leftPart+ctrlStr+" ", innerW)
}

// RenderFilterBar renders an interactive clickable search/filter bar inside a modal with mouse-accessible
// focus, Done, and Clear action chips.
func RenderFilterBar(body Rect, rowOffset int, query string, active bool, matchCount int, focusKind, doneKind, clearKind string, sink HitboxSink) string {
	screenRow := body.Y + rowOffset
	innerW := body.W

	if active {
		prompt := PromptInput("\x1b[1;38;5;220mFilter /\x1b[0m", query, "\x1b[48;5;39m")
		promptW := VisibleWidth(prompt)
		btns := []ButtonSpec{
			{Label: "Done", ShortLabel: "OK", Kind: doneKind, Payload: "done", Variant: VariantSuccess, Pad: true},
		}
		if query != "" {
			btns = append(btns, ButtonSpec{Label: "✕ Clear", ShortLabel: "✕", Kind: clearKind, Payload: "clear", Variant: VariantMuted, Pad: true})
		}
		btnStart := body.X + promptW + 2
		tb, _ := RenderToolbar(screenRow, btnStart, body.X+innerW-1, btns, innerW < 56, false, sink)
		if sink != nil && focusKind != "" && promptW > 0 {
			sink(screenRow, body.X, body.X+promptW, focusKind, "focus", 0)
		}
		return FitANSI(prompt+"  "+tb, innerW)
	}

	if query != "" {
		info := fmt.Sprintf(" \x1b[1;38;5;220mFilter:\x1b[0m \x1b[38;5;255m%q\x1b[0m \x1b[38;5;244m(%d matching)\x1b[0m", query, matchCount)
		infoW := VisibleWidth(info)
		btns := []ButtonSpec{
			{Label: "✎ Edit", ShortLabel: "Edit", Kind: focusKind, Payload: "focus", Variant: VariantSurface, Pad: true},
			{Label: "✕ Clear", ShortLabel: "✕", Kind: clearKind, Payload: "clear", Variant: VariantMuted, Pad: true},
		}
		if sink != nil && focusKind != "" && infoW > 0 {
			sink(screenRow, body.X, body.X+infoW-1, focusKind, "focus", 0)
		}
		tb, _ := RenderToolbar(screenRow, body.X+infoW+2, body.X+innerW-1, btns, innerW < 56, false, sink)
		return FitANSI(info+"  "+tb, innerW)
	}

	placeholder := " \x1b[48;5;236;38;5;246m / Filter settings... (click or press /) \x1b[0m"
	phW := VisibleWidth(placeholder)
	if sink != nil && focusKind != "" {
		sink(screenRow, body.X, body.X+phW-1, focusKind, "focus", 0)
	}
	return FitANSI(placeholder, innerW)
}

// ButtonSpec describes an interactive button or toolbar chip in the UI library.
type ButtonSpec struct {
	Label      string
	ShortLabel string
	Kind       string
	Payload    string
	Line       int
	Variant    Variant
	StyleANSI  string // optional explicit ANSI style override
	Pad        bool   // whether to wrap Label in spaces
	HintBadge  string // optional Vimperator jump hint cap prepended to button
}

// FormatButton renders a single ButtonSpec into its styled ANSI string.
func FormatButton(b ButtonSpec, compact, ultraCompact bool) string {
	lbl := b.Label
	if compact && b.ShortLabel != "" {
		lbl = b.ShortLabel
	}
	style := b.StyleANSI
	if style == "" {
		style = VariantANSI(b.Variant)
	}
	pad := " "
	if !b.Pad || ultraCompact {
		pad = ""
	}
	return b.HintBadge + style + pad + lbl + pad + "\x1b[0m"
}

// RenderToolbar lays out a horizontal sequence of interactive buttons and registers their hitboxes.
func RenderToolbar(row, startCol, maxEndCol int, buttons []ButtonSpec, compact, ultraCompact bool, sink HitboxSink) (string, int) {
	var sb strings.Builder
	col := startCol
	for _, bt := range buttons {
		seg := FormatButton(bt, compact, ultraCompact)
		w := VisibleWidth(seg)
		if col+w > maxEndCol {
			break
		}
		if sink != nil && bt.Kind != "" {
			sink(row, col, col+w-1, bt.Kind, bt.Payload, bt.Line)
		}
		sb.WriteString(seg + " ")
		col += w + 1
	}
	return sb.String(), col
}

// TabItem describes a single tab in a TabBar (Header tabs, Sidebar tabs, Bottom Drawer tabs, Modal tabs).
type TabItem struct {
	ID          string
	Label       string
	Kind        string
	Line        int
	Active      bool
	Focused     bool
	Hinted      bool
	HintBadge   string
	ActiveStyle string
	IdleStyle   string
}

func formatTabSegment(t TabItem) string {
	if t.Hinted {
		if t.Active {
			return t.HintBadge + "\x1b[1;4;48;5;53;38;5;231m " + t.Label + " \x1b[0m"
		}
		return t.HintBadge + "\x1b[4;48;5;53;38;5;255m " + t.Label + " \x1b[0m"
	}
	if t.Active {
		if t.ActiveStyle != "" {
			return t.ActiveStyle + " " + t.Label + " \x1b[0m"
		}
		if t.Focused {
			return VariantANSI(VariantPrimary) + " " + t.Label + " \x1b[0m"
		}
		return VariantANSI(VariantAccent) + " " + t.Label + " \x1b[0m"
	}
	if t.IdleStyle != "" {
		return t.IdleStyle + " " + t.Label + " \x1b[0m"
	}
	return VariantANSI(VariantMuted) + " " + t.Label + " \x1b[0m"
}

// RenderTabBar renders a row of clickable tabs and registers hitboxes for each tab.
// When tabs exceed maxEndCol, RenderTabBar keeps the active tab visible inside a sliding
// window and shows clickable `‹N` / `N›` overflow badges for hidden tabs on either side.
func RenderTabBar(row, startCol, maxEndCol int, tabs []TabItem, sep string, sink HitboxSink) (string, int) {
	if len(tabs) == 0 || startCol > maxEndCol {
		return "", startCol
	}
	if sep == "" {
		sep = " "
	}
	avail := maxEndCol - startCol + 1
	sepW := VisibleWidth(sep)

	segs := make([]string, len(tabs))
	widths := make([]int, len(tabs))
	totalW := 0
	activeIdx := 0
	hasActive := false
	for i, t := range tabs {
		segs[i] = formatTabSegment(t)
		widths[i] = VisibleWidth(segs[i])
		totalW += widths[i]
		if i > 0 {
			totalW += sepW
		}
		if t.Active && !hasActive {
			activeIdx = i
			hasActive = true
		}
	}

	leftBadge := func(count int) string {
		return fmt.Sprintf("\x1b[1;48;5;237;38;5;220m‹%d\x1b[0m", count)
	}
	rightBadge := func(count int) string {
		return fmt.Sprintf("\x1b[1;48;5;237;38;5;220m%d›\x1b[0m", count)
	}

	var sb strings.Builder
	col := startCol
	first := true
	emit := func(seg, kind, payload string, line int) {
		if !first {
			sb.WriteString(sep)
			col += sepW
		}
		first = false
		w := VisibleWidth(seg)
		if sink != nil && kind != "" && w > 0 {
			endCol := col + w - 1
			if endCol > maxEndCol {
				endCol = maxEndCol
			}
			if endCol >= col {
				sink(row, col, endCol, kind, payload, line)
			}
		}
		sb.WriteString(seg)
		col += w
	}

	// Fast path: all tabs fit cleanly.
	if totalW <= avail {
		for i, t := range tabs {
			emit(segs[i], t.Kind, t.ID, t.Line)
		}
		return sb.String(), col
	}

	// Overflow path: compute largest contiguous window [winStart..winEnd] containing activeIdx.
	windowWidth := func(s, e int) int {
		w := 0
		if s > 0 {
			w += VisibleWidth(leftBadge(s)) + sepW
		}
		for i := s; i <= e; i++ {
			if i > s {
				w += sepW
			}
			w += widths[i]
		}
		if e < len(tabs)-1 {
			w += sepW + VisibleWidth(rightBadge(len(tabs)-1-e))
		}
		return w
	}

	winStart, winEnd := activeIdx, activeIdx
	if windowWidth(winStart, winEnd) > avail {
		// Ultra-narrow fallback: always show the active tab (truncated if needed) plus overflow indicators if room allows.
		leftCount := activeIdx
		rightCount := len(tabs) - 1 - activeIdx
		rem := avail
		showLeft := false
		showRight := false
		if leftCount > 0 {
			lw := VisibleWidth(leftBadge(leftCount)) + sepW
			if rem-lw >= 6 {
				showLeft = true
				rem -= lw
			}
		}
		if rightCount > 0 {
			rw := VisibleWidth(rightBadge(rightCount)) + sepW
			if rem-rw >= 6 {
				showRight = true
				rem -= rw
			}
		}
		if showLeft {
			prev := tabs[activeIdx-1]
			emit(leftBadge(leftCount), prev.Kind, prev.ID, prev.Line)
		}
		act := tabs[activeIdx]
		actSeg := segs[activeIdx]
		if VisibleWidth(actSeg) > rem {
			actSeg = TruncateANSI(actSeg, rem)
		}
		emit(actSeg, act.Kind, act.ID, act.Line)
		if showRight {
			next := tabs[activeIdx+1]
			emit(rightBadge(rightCount), next.Kind, next.ID, next.Line)
		}
		return sb.String(), col
	}

	for {
		expanded := false
		if winStart > 0 && windowWidth(winStart-1, winEnd) <= avail {
			winStart--
			expanded = true
		}
		if winEnd < len(tabs)-1 && windowWidth(winStart, winEnd+1) <= avail {
			winEnd++
			expanded = true
		}
		if !expanded {
			break
		}
	}

	if winStart > 0 {
		prev := tabs[winStart-1]
		emit(leftBadge(winStart), prev.Kind, prev.ID, prev.Line)
	}
	for i := winStart; i <= winEnd; i++ {
		t := tabs[i]
		emit(segs[i], t.Kind, t.ID, t.Line)
	}
	if winEnd < len(tabs)-1 {
		next := tabs[winEnd+1]
		emit(rightBadge(len(tabs)-1-winEnd), next.Kind, next.ID, next.Line)
	}
	return sb.String(), col
}

// SectionHeaderSpec defines a collapsible stacked Accordion section header (`▾ CHANGES (3)` / `▸ BRANCHES (2)`).
type SectionHeaderSpec struct {
	Title     string
	Count     int
	ShowCount bool
	Summary   string // right-aligned muted summary when collapsed (e.g. "main", "a1b2c3d")
	Expanded  bool
	Focused   bool
	Kind      string
	Payload   string
	Line      int
	HintBadge string
	Actions   []ButtonSpec // inline action buttons rendered on the right when expanded
}

// RenderSectionHeader renders a stacked collapsible section divider row
// (`├─ ▾ CHANGES (3) ── +A -A ✓Cmt ↻ ─┤` or `├─ ▸ BRANCHES (2) ────── main ─┤`)
// and registers hitboxes for both the section toggle header and any inline action buttons.
func RenderSectionHeader(r Rect, rowOffset int, borderColor string, spec SectionHeaderSpec, sink HitboxSink) string {
	innerW := r.W - 2
	if innerW < 6 {
		return BoxDivider("", "", r.W, borderColor)
	}
	screenRow := r.Y + rowOffset
	icon := "▸"
	if spec.Expanded {
		icon = "▾"
	}
	label := spec.Title
	if spec.ShowCount {
		label = fmt.Sprintf("%s (%d)", spec.Title, spec.Count)
	}
	var titleSeg string
	if spec.HintBadge != "" {
		titleSeg = spec.HintBadge + fmt.Sprintf("\x1b[1;48;5;53;38;5;231m %s %s \x1b[0m", icon, label)
	} else if spec.Expanded {
		if spec.Focused {
			titleSeg = fmt.Sprintf(" \x1b[1;38;5;141m%s %s\x1b[0m ", icon, label)
		} else {
			titleSeg = fmt.Sprintf(" \x1b[1;38;5;81m%s %s\x1b[0m ", icon, label)
		}
	} else {
		titleSeg = fmt.Sprintf(" \x1b[38;5;248m%s %s\x1b[0m ", icon, label)
	}

	var b strings.Builder
	b.WriteString(borderColor + "├─\x1b[0m")
	col := r.X + 2
	headerStartCol := col
	headerEndCol := col - 1

	if spec.Title != "" {
		titleW := VisibleWidth(titleSeg)
		if titleW > innerW-2 {
			titleSeg = TruncateANSI(titleSeg, innerW-2)
			titleW = VisibleWidth(titleSeg)
		}
		b.WriteString(titleSeg)
		headerEndCol = col + titleW - 1
		col += titleW
	}

	// Render inline action buttons when provided, or summary badge when collapsed
	if len(spec.Actions) > 0 {
		compact := innerW < 46
		ultraCompact := innerW < 34
		if spec.Title != "" {
			b.WriteString(borderColor + "─\x1b[0m")
			col++
		}
		for _, act := range spec.Actions {
			seg := FormatButton(act, compact, ultraCompact)
			w := VisibleWidth(seg)
			if col+w >= r.X+r.W-1 {
				break
			}
			if sink != nil && act.Kind != "" {
				sink(screenRow, col, col+w-1, act.Kind, act.Payload, act.Line)
			}
			b.WriteString(seg + " ")
			col += w + 1
		}
	} else if spec.Summary != "" {
		sumText := spec.Summary
		maxSum := innerW - (col - (r.X + 1)) - 4
		if maxSum >= 4 {
			if len(sumText) > maxSum {
				sumText = sumText[:maxSum-1] + "…"
			}
			sumSeg := " \x1b[38;5;244m" + sumText + "\x1b[0m "
			sumW := VisibleWidth(sumSeg)
			midDash := innerW - (col - (r.X + 1)) - sumW - 1
			if midDash > 0 {
				b.WriteString(borderColor + strings.Repeat("─", midDash) + "\x1b[0m" + sumSeg)
				col += midDash + sumW
				// Whole collapsed row is clickable to expand the section
				headerEndCol = r.X + r.W - 2
			}
		}
	} else if !spec.Expanded {
		// Whole collapsed row is clickable to expand the section
		headerEndCol = r.X + r.W - 2
	}

	if sink != nil && spec.Kind != "" && headerEndCol >= headerStartCol {
		sink(screenRow, headerStartCol, headerEndCol, spec.Kind, spec.Payload, spec.Line)
	}

	used := col - (r.X + 1)
	if rem := innerW - used; rem > 0 {
		b.WriteString(borderColor + strings.Repeat("─", rem) + "\x1b[0m")
	}
	b.WriteString(borderColor + "┤\x1b[0m")
	return b.String()
}

// ListRow formats a selectable list item row with consistent active/selected/hinted styling across all panels and modals.
func ListRow(styledText, plainText string, width int, selected, focused, hinted bool, hintBadge string) string {
	if hinted {
		return FitANSI(hintBadge+"\x1b[48;5;53;38;5;255m "+plainText+"\x1b[0m", width)
	}
	if selected {
		text := plainText
		if text == "" {
			text = StripANSI(styledText)
		}
		if focused {
			return VariantANSI(VariantPrimary) + FitANSI(text, width) + "\x1b[0m"
		}
		return VariantANSI(VariantAccent) + FitANSI(text, width) + "\x1b[0m"
	}
	return FitANSI(styledText, width)
}

// ProgressBar renders an ANSI block progress bar (`████░░░░`) of exact cell width.
func ProgressBar(pct, width int, fillColor, emptyColor string) string {
	if width < 1 {
		width = 1
	}
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	if fillColor == "" {
		fillColor = "\x1b[38;5;81m"
	}
	if emptyColor == "" {
		emptyColor = "\x1b[38;5;239m"
	}
	filled := (pct * width) / 100
	if filled > width {
		filled = width
	}
	return fillColor + strings.Repeat("█", filled) + emptyColor + strings.Repeat("░", width-filled) + "\x1b[0m"
}

// IndeterminateProgressBar renders an animated bouncing block bar (`░░███░░░`) of exact cell width
// for external commands whose total duration is unknown (compile, run, test, flame, debug).
func IndeterminateProgressBar(frame, width int, fillColor, emptyColor string) string {
	if width < 1 {
		width = 1
	}
	if fillColor == "" {
		fillColor = "\x1b[38;5;214m"
	}
	if emptyColor == "" {
		emptyColor = "\x1b[38;5;239m"
	}
	if width <= 2 {
		if frame%2 == 0 {
			return fillColor + strings.Repeat("█", width) + "\x1b[0m"
		}
		return emptyColor + strings.Repeat("░", width) + "\x1b[0m"
	}
	segW := width / 3
	if segW < 2 {
		segW = 2
	}
	if segW >= width {
		segW = width - 1
	}
	travel := width - segW
	period := travel * 2
	pos := 0
	if period > 0 {
		step := frame % period
		if step < 0 {
			step += period
		}
		if step <= travel {
			pos = step
		} else {
			pos = period - step
		}
	}
	left := pos
	right := width - left - segW
	return emptyColor + strings.Repeat("░", left) + fillColor + strings.Repeat("█", segW) + emptyColor + strings.Repeat("░", right) + "\x1b[0m"
}

// PromptInput renders an interactive text input field with a visible block cursor.
func PromptInput(prefix, value, cursorBgANSI string) string {
	if cursorBgANSI == "" {
		cursorBgANSI = "\x1b[48;5;81m"
	}
	return " " + prefix + " \x1b[1;38;5;255m" + value + "\x1b[0m" + cursorBgANSI + " \x1b[0m"
}

// StatusBar composes a responsive single-row status bar that always reserves space for the right-side
// status/progress widgets before fitting and ellipsis-truncating the left-side status message.
func StatusBar(cols int, bgANSI, leftBadges, statusMsg, rightContent string) string {
	rightW := VisibleWidth(rightContent)
	leftBudget := cols - rightW - 1
	var left string
	badgeW := VisibleWidth(leftBadges)
	if leftBudget <= badgeW {
		subBudget := leftBudget
		if subBudget < 1 {
			subBudget = 1
		}
		left = FitANSI(leftBadges, subBudget)
	} else {
		msgBudget := leftBudget - badgeW - 1
		msg := statusMsg
		if msgBudget <= 0 {
			left = leftBadges
		} else {
			if VisibleWidth(msg) > msgBudget {
				if msgBudget > 1 {
					msg = FitANSI(msg, msgBudget-1) + "…"
				} else {
					msg = ""
				}
			}
			if msg != "" {
				left = fmt.Sprintf("%s \x1b[38;5;252m%s\x1b[0m", leftBadges, msg)
			} else {
				left = leftBadges
			}
		}
	}
	gap := cols - VisibleWidth(left) - rightW
	if gap < 1 {
		gap = 1
	}
	row := FitANSI(left+strings.Repeat(" ", gap)+rightContent, cols)
	if bgANSI != "" {
		return bgANSI + row + "\x1b[0m"
	}
	return row
}
