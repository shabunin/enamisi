package ui

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// inkOf is what a text with a style before it is sent as: how light it is and what is behind it.
func inkOf(t *testing.T, style string) (fg, bg int, bold bool) {
	t.Helper()
	m := regexp.MustCompile(`^\x1b\[0m\x1b\[([\d;]*?)38;5;(\d+);48;5;(\d+)mab\x1b\[0m$`).FindStringSubmatch(InkANSI(style + "ab"))
	if m == nil {
		t.Fatalf("%q is drawn as %q", style, InkANSI(style+"ab"))
	}
	light := func(s string) int {
		n, _ := strconv.Atoi(s)
		if n != 16 && n < 231 {
			t.Errorf("%q: %d is not a gray", style, n)
		}
		v, _, _ := rgbOf(colorSpec{mode: color256, r: uint8(n)})
		return v
	}
	return light(m[2]), light(m[3]), strings.Contains(m[1], "1;")
}

func TestInkANSI(t *testing.T) {
	// Text, from dark to light.
	last := -1
	for _, c := range []struct{ what, in string }{
		{"plain text", ""},
		{"bright yellow", "\x1b[38;5;220m"},
		{"violet", "\x1b[38;5;141m"},
		{"gray that says that it matters less", "\x1b[38;5;244m"},
		{"gray of a hint", "\x1b[38;5;240m"},
	} {
		fg, bg, bold := inkOf(t, c.in)
		if fg <= last || bg != 255 || bold {
			t.Errorf("%s: %d on %d, after %d", c.what, fg, bg, last)
		}
		last = fg
	}
	// What is behind it, from light to dark.
	last = 256
	for _, c := range []struct{ what, in string }{
		{"the inside of a dialog", "\x1b[48;5;234m"},
		{"a quiet button", "\x1b[48;5;236;38;5;248m"},
		{"a line that was removed", "\x1b[48;5;52m"},
		{"a line that was added", "\x1b[48;5;22m"},
		{"a green button", "\x1b[48;5;28;38;5;231m"},
		{"an orange one", "\x1b[48;5;130;38;5;231m"},
		{"a violet one", "\x1b[48;5;62;38;5;231m"},
		{"a bright one", "\x1b[48;5;81;38;5;16m"},
	} {
		fg, bg, _ := inkOf(t, c.in)
		if bg >= last || (fg < 128) != (bg >= inkLightBg) {
			t.Errorf("%s: %d on %d, after %d", c.what, fg, bg, last)
		}
		last = bg
	}
	for _, c := range []struct {
		what, in string
		fg, bg   int
		bold     bool
	}{
		{"what is wrong", "\x1b[38;5;203m", 38, 255, true},
		{"a program that paints its screen dark", "\x1b[48;2;26;27;38m", 0, 255, false},
		{"a program that paints it white", "\x1b[48;5;231;38;5;16m", 0, 255, false},
		{"reversed", "\x1b[7m", 255, 0, false},
		{"a gray of the theme", InkFill(208) + InkGray(8), 8, 208, false},
	} {
		if fg, bg, bold := inkOf(t, c.in); fg != c.fg || bg != c.bg || bold != c.bold {
			t.Errorf("%s: %d on %d, bold %v", c.what, fg, bg, bold)
		}
	}
	// The colours of a terminal are different grays, as text and behind it.
	text, fill := map[int]int{}, map[int]int{}
	for n := 1; n <= 6; n++ {
		fg, _, _ := inkOf(t, fmt.Sprintf("\x1b[%dm", 30+n))
		_, bg, _ := inkOf(t, fmt.Sprintf("\x1b[%dm", 40+n))
		if was := text[fg] + fill[bg]; was != 0 {
			t.Errorf("the colours %d and %d are one gray", was, n)
		}
		text[fg], fill[bg] = n, n
	}
	// What is not a colour stays as it is, and where it is.
	in := "\x1b[?2026h\x1b[3;1Hé⚡\x1b[0m\x1b[4;1H\x1b]0;title\a"
	if got := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(InkANSI(in), ""); got != strings.ReplaceAll(in, "\x1b[0m", "") {
		t.Errorf("%q became %q", in, got)
	}
}

// Whatever is drawn, the text stands out from what is behind it.
func TestInkIsReadable(t *testing.T) {
	colors := []colorSpec{{}, {mode: colorBasic, r: 34}, {mode: colorBasic, r: 93}, {mode: colorRGB, r: 40, g: 42, b: 54}, {mode: colorRGB, r: 120, g: 120, b: 120}, {mode: colorRGB, r: 250, g: 240, b: 230}}
	for i := range 256 {
		colors = append(colors, colorSpec{mode: color256, r: uint8(i)})
	}
	for _, fg := range colors {
		for _, bg := range colors {
			for _, attrs := range []uint8{0, attrDim, attrReverse} {
				s := inkStyle(sgrStyle{attrs: attrs, fg: fg, bg: bg})
				if d := lightness(rgbOf(s.fg)) - lightness(rgbOf(s.bg)); d > -96 && d < 96 {
					t.Fatalf("%+v on %+v (%d) is drawn as %+v", fg, bg, attrs, s)
				}
			}
		}
	}
}

func BenchmarkInkANSI(b *testing.B) {
	frame := strings.Repeat("\x1b[38;5;244m 12 \x1b[0m\x1b[38;5;176mfunc\x1b[38;5;252m \x1b[38;5;117mname\x1b[38;5;252m(a, b \x1b[38;5;81mint\x1b[38;5;252m)\x1b[0m        ", 4*50)
	b.SetBytes(int64(len(frame)))
	for b.Loop() {
		InkANSI(frame)
	}
}
