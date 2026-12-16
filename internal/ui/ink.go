package ui

import "strings"

// inkTheme is the theme for a screen of electronic ink: black on white, with a few grays. Such a
// screen has no colours, shows a dark surface slowly and leaves traces of it, and turns colours
// that are far apart into grays that are not.
const inkTheme = "eink"

// Ink reports whether the theme for electronic ink is in use.
func Ink() bool { return activeThemeName == inkTheme }

// What is drawn with: the colours of the theme itself, which inkStyle leaves as they are.
var (
	inkBlack   = colorSpec{mode: color256, r: 16}
	inkWhite   = colorSpec{mode: color256, r: 231}
	inkSurface = colorSpec{mode: color256, r: 254} // behind bars and buttons
	inkMark    = colorSpec{mode: color256, r: 250} // behind what is selected or found
	inkDim     = colorSpec{mode: color256, r: 242} // what matters less, still easy to read
	inkFaint   = colorSpec{mode: color256, r: 247} // lines that are not to be read
)

const (
	attrBold    = 1 << 0
	attrDim     = 1 << 1
	attrReverse = 1 << 4
)

// brightFrom is how light a colour is, of 255, that stands out from a dark screen.
const brightFrom = 110

// InkANSI gives a drawn frame the colours of the theme for electronic ink. Most of what the editor
// draws names its colours itself, for a dark screen, and so do the programs in its terminal: all of
// it passes here, and nothing has to know of two kinds of screens.
func InkANSI(s string) string {
	var out strings.Builder
	out.Grow(len(s) + len(s)/2)
	var scratch [24]byte
	var cur, sent sgrStyle
	for i := 0; i < len(s); {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && !((s[j] >= 'A' && s[j] <= 'Z') || (s[j] >= 'a' && s[j] <= 'z')) {
				j++
			}
			if j == len(s) {
				break
			}
			if s[j] == 'm' {
				cur.applyParams(s[i+2 : j])
			} else {
				out.WriteString(s[i : j+1])
			}
			i = j + 1
			continue
		}
		end := len(s)
		if n := strings.IndexByte(s[i+1:], 0x1b); n >= 0 {
			end = i + 1 + n
		}
		if want := inkStyle(cur); want != sent { // never at first: it always has a background
			out.WriteString("\x1b[0m")
			writeStyleANSI(&out, want, &scratch)
			sent = want
		}
		out.WriteString(s[i:end])
		i = end
	}
	if sent != (sgrStyle{}) {
		out.WriteString("\x1b[0m")
	}
	return out.String()
}

// inkStyle is a style for a dark screen as it is on paper. The underline has the colour of the text.
func inkStyle(s sgrStyle) sgrStyle {
	out := sgrStyle{attrs: s.attrs &^ (attrDim | attrReverse), bg: inkBehind(s.bg, s.fg)}
	if s.attrs&attrReverse != 0 {
		if out.bg == inkBlack {
			out.bg = inkWhite
		} else {
			out.bg = inkBlack
		}
	}
	switch out.bg {
	case inkBlack:
		out.fg = inkWhite
	case inkMark:
		out.fg = inkBlack
	default:
		out.fg = inkText(s.fg)
		if s.attrs&attrDim != 0 && out.fg == inkBlack || out.fg == inkFaint && out.bg == inkSurface {
			out.fg = inkDim
		}
		if r, g, b := rgbOf(s.fg); s.fg.mode != colorNone && r >= 180 && g <= 110 && b <= 110 {
			out.attrs |= attrBold // red: what is wrong
		}
	}
	return out
}

// inkBehind is what a background becomes, by the text on it: a button has light text on a dark
// colour, and a stretch of code that is marked has the text that it had.
func inkBehind(bg, fg colorSpec) colorSpec {
	r, g, b := rgbOf(bg)
	light := lightness(r, g, b)
	switch {
	case bg.mode == colorNone:
		return inkWhite
	case bg == inkBlack || bg == inkMark || bg == inkSurface || bg == inkWhite:
		return bg
	case bg == colorSpec{mode: color256, r: 24}:
		return inkMark // what is chosen where the focus is not
	case light < 35 && max(r, g, b) < 60: // the screen itself, for a program that paints it, and the inside of a dialog
		return inkWhite
	case max(r, g, b)-min(r, g, b) < 24:
		if light >= 200 {
			return inkWhite
		}
		return inkSurface
	case light >= brightFrom:
		return inkBlack
	}
	if fr, fg2, fb := rgbOf(fg); fg.mode != colorNone && lightness(fr, fg2, fb) >= brightFrom {
		return inkBlack
	}
	return inkMark
}

// inkText is what the colour of text on paper becomes: black, but for the grays, which say that
// something matters less.
func inkText(fg colorSpec) colorSpec {
	switch {
	case fg == inkFaint:
		return fg
	case fg.mode == color256 && fg.r >= 232 && fg.r <= inkDim.r:
		return fg
	case fg.mode == color256 && fg.r > inkDim.r && fg.r < inkFaint.r, fg.mode == color256 && fg.r == 8, fg.mode == colorBasic && fg.r == 90:
		return inkDim
	}
	return inkBlack
}

// lightness is how light a colour looks, of 255.
func lightness(r, g, b int) int { return (299*r + 587*g + 114*b) / 1000 }

// basicRGB are the first sixteen colours, as xterm has them.
var basicRGB = [16][3]int{
	{0, 0, 0}, {205, 0, 0}, {0, 205, 0}, {205, 205, 0}, {0, 0, 238}, {205, 0, 205}, {0, 205, 205}, {229, 229, 229},
	{127, 127, 127}, {255, 0, 0}, {0, 255, 0}, {255, 255, 0}, {92, 92, 255}, {255, 0, 255}, {0, 255, 255}, {255, 255, 255},
}

// rgbOf is a colour in red, green and blue.
func rgbOf(c colorSpec) (r, g, b int) {
	n := int(c.r)
	switch c.mode {
	case colorRGB:
		return n, int(c.g), int(c.b)
	case colorBasic: // 30..37, 40..47, 90..97, 100..107
		bright := 0
		if n >= 90 {
			bright = 8
		}
		p := basicRGB[n%10+bright]
		return p[0], p[1], p[2]
	case color256:
		switch {
		case n < 16:
			p := basicRGB[n]
			return p[0], p[1], p[2]
		case n < 232:
			level := func(v int) int {
				if v == 0 {
					return 0
				}
				return 55 + 40*v
			}
			n -= 16
			return level(n / 36), level(n / 6 % 6), level(n % 6)
		}
		v := 8 + 10*(n-232)
		return v, v, v
	}
	return 0, 0, 0
}
