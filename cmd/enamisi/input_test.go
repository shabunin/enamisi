package main

import (
	"reflect"
	"strings"
	"testing"
)

func feedAll(d *inputDecoder, s string, size int) []string {
	var out []string
	for i := 0; i < len(s); i += size {
		out = append(out, d.Feed([]byte(s[i:min(i+size, len(s))]))...)
	}
	return out
}

func TestLargePasteIsOneToken(t *testing.T) {
	body := strings.Repeat("привіт dd :q! код\n", 20000)
	for _, size := range []int{7, 1024, 4096} {
		got := feedAll(&inputDecoder{}, pasteStart+body+pasteEnd+"x", size)
		if len(got) != 2 || got[0] != pasteStart+body+pasteEnd || got[1] != "x" {
			t.Fatalf("chunk %d: got %d tokens, want the paste and one key", size, len(got))
		}
	}
}

func TestTokensSurviveAnySplit(t *testing.T) {
	in := "aї\x1b[A\x1b[<0;10;5M\x1bOP日" + pasteStart + "p\x1b[Aq" + pasteEnd + "z"
	want := []string{"a", "ї", "\x1b[A", "\x1b[<0;10;5M", "\x1bOP", "日", pasteStart + "p\x1b[Aq" + pasteEnd, "z"}
	for size := 1; size <= len(in); size++ {
		if got := feedAll(&inputDecoder{}, in, size); !reflect.DeepEqual(got, want) {
			t.Fatalf("chunk %d: got %q", size, got)
		}
	}
}

func TestEscKey(t *testing.T) {
	d := &inputDecoder{}
	if got := d.Feed([]byte("\x1b")); got != nil || !d.Waiting() {
		t.Fatalf("a trailing Esc must wait for the rest of a sequence, got %q", got)
	}
	if got := d.Flush(); !reflect.DeepEqual(got, []string{"\x1b"}) {
		t.Fatalf("flush = %q", got)
	}
	if got := d.Feed([]byte("\x1bj")); !reflect.DeepEqual(got, []string{"\x1bj"}) {
		t.Fatalf("Esc then j = %q", got)
	}
	// Esc and then O opens a line: it must not be lost when it is typed quickly.
	if got := append(d.Feed([]byte("\x1bO")), d.Flush()...); !reflect.DeepEqual(got, []string{"\x1b", "O"}) {
		t.Fatalf("Esc then O = %q", got)
	}
	if got := d.Feed([]byte("\x1bO" + pasteStart + "a" + pasteEnd)); !reflect.DeepEqual(got, []string{"\x1b", "O", pasteStart + "a" + pasteEnd}) {
		t.Fatalf("Esc, O and a paste = %q", got)
	}
}

func TestUnterminatedPasteFlushes(t *testing.T) {
	d := &inputDecoder{}
	d.Feed([]byte(pasteStart + "abc"))
	if got := d.Flush(); !reflect.DeepEqual(got, []string{pasteStart + "abc" + pasteEnd}) || d.Pasting() {
		t.Fatalf("flush = %q", got)
	}
}

// The buttons of the mouse, as a terminal reports them: the left one pressed, moved and let go,
// the wheel, and the right one pressed. The rest is not for the IDE.
func TestMouseKind(t *testing.T) {
	for _, c := range []struct {
		seq   string
		kind  string
		shift bool
		ok    bool
	}{
		{"\x1b[<0;10;5M", "click", false, true},
		{"\x1b[<4;10;5M", "click", true, true},
		{"\x1b[<8;10;5M", "alt-click", false, true},
		{"\x1b[<40;10;5M", "drag", false, true}, // moved with Alt held: a drag as any other
		{"\x1b[<32;10;5M", "drag", false, true},
		{"\x1b[<0;10;5m", "release", false, true},
		{"\x1b[<64;10;5M", "wheel-up", false, true},
		{"\x1b[<65;10;5M", "wheel-down", false, true},
		{"\x1b[<66;10;5M", "wheel-left", false, true},
		{"\x1b[<67;10;5M", "wheel-right", false, true},
		{"\x1b[<2;10;5M", "menu", false, true},
		{"\x1b[<2;10;5m", "", false, false},  // the right button let go
		{"\x1b[<34;10;5M", "", false, false}, // moved with it held
		{"\x1b[<1;10;5M", "", false, false},  // the middle one
	} {
		button, col, row, press, ok := parseSGRMouse(c.seq)
		if !ok || col != 9 || row != 4 {
			t.Fatalf("%q is read as cell %d,%d, %v", c.seq, col, row, ok)
		}
		if kind, shift, ok := mouseKind(button, press); kind != c.kind || shift != c.shift || ok != c.ok {
			t.Errorf("%q is %q, shift %v, %v; want %q, shift %v, %v", c.seq, kind, shift, ok, c.kind, c.shift, c.ok)
		}
	}
}
