package ui

import (
	"regexp"
	"strings"
	"testing"
)

func TestInkANSI(t *testing.T) {
	const black, white = "\x1b[38;5;16;48;5;231m", "\x1b[38;5;231;48;5;16m"
	for _, c := range []struct{ what, in, want string }{
		{"plain text", "ab", black + "ab"},
		{"a colour", "\x1b[38;5;81mab", black + "ab"},
		{"a gray that says that it matters less", "\x1b[38;5;244mab", "\x1b[38;5;242;48;5;231mab"},
		{"faint", "\x1b[2mab", "\x1b[38;5;242;48;5;231mab"},
		{"what is wrong", "\x1b[38;5;203mab", "\x1b[1;38;5;16;48;5;231mab"},
		{"a button", "\x1b[48;5;62;38;5;231mab", white + "ab"},
		{"a button, its text in a colour", "\x1b[48;5;52;38;5;203mab", white + "ab"},
		{"a quiet button", "\x1b[48;5;236;38;5;248mab", "\x1b[38;5;16;48;5;254mab"},
		{"chosen where the focus is not", "\x1b[48;5;24;38;5;231mab", "\x1b[38;5;16;48;5;250mab"},
		{"a cursor without text", "\x1b[48;5;81m ", white + " "},
		{"code that is marked", "\x1b[48;5;52m\x1b[38;5;16mab", "\x1b[38;5;16;48;5;250mab"},
		{"selected code", "\x1b[48;5;250m\x1b[38;5;255mab", "\x1b[38;5;16;48;5;250mab"},
		{"inside a dialog", "\x1b[48;5;234mab", black + "ab"},
		{"a program that paints its screen", "\x1b[48;2;26;27;38;38;2;192;202;245mab", black + "ab"},
		{"reversed", "\x1b[7mab", white + "ab"},
		{"reversed on black", "\x1b[7;48;5;62;38;5;231mab", black + "ab"},
	} {
		if got, want := InkANSI(c.in), "\x1b[0m"+c.want+"\x1b[0m"; got != want {
			t.Errorf("%s: %q, want %q", c.what, got, want)
		}
	}
	// What is not a colour stays as it is, and where it is.
	in := "\x1b[?2026h\x1b[3;1Hé⚡\x1b[0m\x1b[4;1H\x1b]0;title\a"
	if got := regexp.MustCompile(`\x1b\[[0-9;]*m`).ReplaceAllString(InkANSI(in), ""); got != strings.ReplaceAll(in, "\x1b[0m", "") {
		t.Errorf("%q became %q", in, got)
	}
}

// Whatever is drawn, the text stands out from what is behind it.
func TestInkIsReadable(t *testing.T) {
	colors := []colorSpec{{}, {mode: colorRGB, r: 40, g: 42, b: 54}, {mode: colorRGB, r: 120, g: 120, b: 120}, {mode: colorRGB, r: 250, g: 240, b: 230}}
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
