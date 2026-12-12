package ui

import (
	"strings"
	"testing"
)

// A wavy underline of its own colour goes through the canvas to a terminal that draws it, and is
// a straight one for a terminal that does not.
func TestTheCanvasKeepsAWavyUnderline(t *testing.T) {
	was := Undercurl
	defer func() { Undercurl = was }()

	row := "a\x1b[4:3m\x1b[58:5:203m\x1b[38;5;252mbc\x1b[24m\x1b[59md\x1b[0m \x1b[4mplain\x1b[0m \x1b[4:3;58:2::255:0:0mrgb\x1b[0m"
	c := NewCanvas(20, 1)
	c.BlitRow(0, 0, 20, row, "")

	Undercurl = true
	got := c.RenderANSI()
	for _, want := range []string{"\x1b[4:3;38;5;252;58:5:203mbc", "\x1b[4mplain", "\x1b[4:3;58:2::255:0:0mrgb"} {
		if !strings.Contains(got, want) {
			t.Errorf("a terminal that draws it is not sent %q:\n%q", want, got)
		}
	}
	if strings.Contains(got, "203md") || strings.Contains(got, "4:3md") {
		t.Errorf("the underline does not end where it was ended:\n%q", got)
	}

	Undercurl = false
	got = c.RenderANSI()
	if strings.Contains(got, "4:3") || strings.Contains(got, "58") {
		t.Errorf("a terminal that does not draw it is sent it:\n%q", got)
	}
	for _, want := range []string{"\x1b[4;38;5;252mbc", "\x1b[4mrgb"} {
		if !strings.Contains(got, want) {
			t.Errorf("there is no straight underline %q in its place:\n%q", want, got)
		}
	}
}

func TestWhichTerminalsDrawAWavyUnderline(t *testing.T) {
	for _, c := range []struct {
		env  map[string]string
		want bool
	}{
		{map[string]string{"TERM": "xterm-256color", "VTE_VERSION": "8401"}, true},
		{map[string]string{"TERM": "xterm-256color", "VTE_VERSION": "5002"}, false},
		{map[string]string{"TERM": "xterm-kitty"}, true},
		{map[string]string{"TERM": "foot"}, true},
		{map[string]string{"TERM": "screen-256color", "TMUX": "/tmp/tmux-1/default,1,0"}, true},
		{map[string]string{"TERM": "xterm-256color", "TERM_PROGRAM": "WezTerm"}, true},
		{map[string]string{"TERM": "xterm-256color", "TERM_PROGRAM": "Apple_Terminal"}, false},
		{map[string]string{"TERM": "xterm-256color"}, false},
		{map[string]string{"TERM": "linux"}, false},
	} {
		if got := DrawsUndercurl(func(k string) string { return c.env[k] }); got != c.want {
			t.Errorf("%v: %v, want %v", c.env, got, c.want)
		}
	}
}

// A theme that is named after a palette has its colours as they are on a terminal that draws
// them, and the nearest of the 256 elsewhere; the theme of our own is the same on both.
func TestTheExactColoursOfAPalette(t *testing.T) {
	wasColor := TrueColor
	defer func() { TrueColor = wasColor; SetRenderSettings("charm", 4) }()

	SetRenderSettings("tokyo-night", 4)
	TrueColor = false
	near := CurrentTheme()
	if near.Keyword != "\x1b[38;5;141m" {
		t.Errorf("without 24 bits a keyword is %q", near.Keyword)
	}
	TrueColor = true
	exact := CurrentTheme()
	if exact.Keyword != "\x1b[38;2;187;154;247m" || exact.CurLineBg != "\x1b[48;2;41;46;66m" {
		t.Errorf("with 24 bits a keyword is %q and the line of the cursor %q", exact.Keyword, exact.CurLineBg)
	}
	if exact.BrandBadge != near.BrandBadge || exact.Name != "tokyo-night" {
		t.Errorf("what the palette does not say changed: %q, %q", exact.BrandBadge, exact.Name)
	}
	SetRenderSettings("nord", 4)
	if got := CurrentTheme().Keyword; got != "\x1b[38;2;129;161;193m" {
		t.Errorf("after a change of theme a keyword is %q", got)
	}
	SetRenderSettings("charm", 4)
	if got := CurrentTheme(); got != themePalettes["charm"] {
		t.Errorf("the theme of our own is not as it is written: %+v", got)
	}

	for _, c := range []struct {
		colorterm string
		want      bool
	}{{"truecolor", true}, {"24bit", true}, {"", false}, {"yes", false}} {
		if got := DrawsTrueColor(func(string) string { return c.colorterm }); got != c.want {
			t.Errorf("COLORTERM=%q: %v, want %v", c.colorterm, got, c.want)
		}
	}
	// Every exact colour is one: six digits that were read.
	for name, p := range exactPalettes {
		if _, ok := themePalettes[name]; !ok {
			t.Errorf("there is no theme %q", name)
		}
		for _, s := range []string{p.Ident, p.Keyword, p.Type, p.Func, p.Upper, p.String, p.Number, p.Comment, p.Preproc, p.Accent, p.LineNumDim} {
			if !strings.HasPrefix(s, "\x1b[38;2;") || strings.HasSuffix(s, ";0;0;0m") {
				t.Errorf("%s has %q for a colour", name, s)
			}
		}
	}
}
