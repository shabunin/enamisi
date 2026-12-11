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
}

func TestUnterminatedPasteFlushes(t *testing.T) {
	d := &inputDecoder{}
	d.Feed([]byte(pasteStart + "abc"))
	if got := d.Flush(); !reflect.DeepEqual(got, []string{pasteStart + "abc" + pasteEnd}) || d.Pasting() {
		t.Fatalf("flush = %q", got)
	}
}
