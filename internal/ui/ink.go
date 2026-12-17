package ui

import (
	"fmt"
	"strings"
)

// inkTheme is the theme for a screen of electronic ink: black on white, and the grays between them.
// Such a screen has no colours, shows a dark surface slowly and leaves traces of it, and draws
// sixteen steps of gray.
const inkTheme = "eink"

// Ink reports whether the theme for electronic ink is in use.
func Ink() bool { return activeThemeName == inkTheme }

// InkGray is the colour of text, and InkFill of what is behind it, for the theme for electronic ink:
// from 0, black, to 255, white. InkANSI leaves them as they are. No terminal is sent them.
func InkGray(v int) string { return fmt.Sprintf("\x1b[38;9;%dm", v) }
func InkFill(v int) string { return fmt.Sprintf("\x1b[48;9;%dm", v) }

const (
	attrBold    = 1 << 0
	attrDim     = 1 << 1
	attrReverse = 1 << 4
)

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

// On paper the grays are from 0, black, to 255, white.
const (
	inkPaper   = 255
	inkDimmest = 135 // the lightest text that is still easy to read
	inkApart   = 100 // how far text is from what is behind it, at least
	inkLightBg = 130 // from here on the text on it is dark
)

// The eight colours that most programs in a terminal keep to are told apart by grays chosen for it:
// black, red, green, yellow, blue, magenta, cyan and white. The second eight are the bright ones.
var (
	inkBasicText = [16]int{130, 30, 85, 55, 115, 70, 100, 0, 125, 15, 70, 40, 100, 55, 85, 0}
	inkBasicFill = [16]int{inkPaper, 60, 170, 215, 100, 140, 195, inkPaper, 180, 45, 155, 200, 80, 150, 185, inkPaper}
)

// basicColor is which of the sixteen basic colours it is, or -1.
func basicColor(c colorSpec) int {
	switch {
	case c.mode == color256 && c.r < 16:
		return int(c.r)
	case c.mode == colorBasic && c.r >= 90:
		return int(c.r)%10 + 8
	case c.mode == colorBasic:
		return int(c.r) % 10
	}
	return -1
}

// inkStyle is a style for a dark screen as it is on paper. The underline has the colour of the text.
func inkStyle(s sgrStyle) sgrStyle {
	bg := inkBehind(s.bg)
	out := sgrStyle{attrs: s.attrs &^ (attrDim | attrReverse)}
	fg := inkPaper
	if bg >= inkLightBg {
		fg = inkText(s.fg, s.bg)
		if s.attrs&attrDim != 0 {
			fg = max(fg, 110)
		}
		if r, g, b := rgbOf(s.fg); s.fg.mode != colorNone && s.fg.mode != colorPaper && r >= 180 && g <= 110 && b <= 110 {
			out.attrs |= attrBold // red: what is wrong
			fg = min(fg, 40)
		}
		fg = min(fg, bg-inkApart)
	} else if s.fg.mode == colorPaper {
		fg = max(int(s.fg.r), bg+inkApart)
	}
	if s.attrs&attrReverse != 0 {
		fg, bg = bg, fg
	}
	out.fg, out.bg = grayOf(fg), grayOf(bg)
	return out
}

// inkBehind is how light a background is on paper. What stands out from a dark screen by being
// bright stands out from paper by being dark, as much as it did there; the screen itself is paper.
func inkBehind(bg colorSpec) int {
	if bg.mode == colorNone {
		return inkPaper
	}
	if bg.mode == colorPaper {
		return int(bg.r)
	}
	if n := basicColor(bg); n >= 0 {
		return inkBasicFill[n]
	}
	r, g, b := rgbOf(bg)
	light, high := lightness(r, g, b), max(r, g, b)
	switch {
	case light < 35 && high < 60, bg.mode == colorRGB && light < 60 && high < 75:
		return inkPaper // a program that paints its screen, and the inside of a dialog
	case high-min(r, g, b) < 24:
		if light >= 200 {
			return inkPaper // a program that paints its screen white
		}
		return 268 - light*4/5
	case bg == colorSpec{mode: color256, r: 24}:
		return 200 // what is chosen where the focus is not
	}
	// Half by how light a colour looks, half by how strong it is: red looks dark, and is not quiet.
	return clampInk(309-(light+high)*29/40, 0, 235)
}

// inkText is how light text is on a light background. The grays say that something matters less, and
// are lighter than the colours; of these, the brighter one is the darker.
func inkText(fg, bg colorSpec) int {
	if fg.mode == colorNone {
		return 0
	}
	if fg.mode == colorPaper {
		return int(fg.r)
	}
	r, g, b := rgbOf(fg)
	light := lightness(r, g, b)
	if bg.mode != colorNone && bg.mode != colorPaper && lightness(rgbOf(bg)) >= 130 {
		return min(light*3/5, inkDimmest) // it was dark on light already
	}
	if n := basicColor(fg); n >= 0 {
		return inkBasicText[n]
	}
	if max(r, g, b)-min(r, g, b) < 24 {
		return clampInk(228-light, 0, inkDimmest)
	}
	return clampInk((255-light)*4/5, 0, 115)
}

func clampInk(v, from, to int) int { return max(from, min(v, to)) }

// grayOf is the colour of the 256 that is nearest to a gray.
func grayOf(v int) colorSpec {
	switch {
	case v < 4:
		return colorSpec{mode: color256, r: 16}
	case v > 246:
		return colorSpec{mode: color256, r: 231}
	}
	return colorSpec{mode: color256, r: uint8(232 + min(23, max(0, v-3)/10))}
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
	case colorPaper:
		return n, n, n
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
