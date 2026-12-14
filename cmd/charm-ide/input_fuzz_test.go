package main

import (
	"slices"
	"strings"
	"testing"
)

// decodeAll feeds the bytes in the pieces they are cut into at the given places, and flushes
// what is held back at the end, as the editor does after a pause.
func decodeAll(in []byte, cuts []int) []string {
	var d inputDecoder
	var out []string
	from := 0
	for _, at := range cuts {
		out = append(out, d.Feed(in[from:at])...)
		from = at
	}
	out = append(out, d.Feed(in[from:])...)
	return append(out, d.Flush()...)
}

// The bytes of the terminal come in reads cut anywhere, in the middle of an escape sequence, of a
// letter or of the end of a paste: what they decode to must not depend on where. And nothing is
// lost or made up: the keys put together are the bytes, with the end of a paste that never ended.
func FuzzInputDecoder(f *testing.F) {
	for _, seed := range []string{
		"abc", "\x1b", "\x1b[A\x1b[B", "\x1bOP", "\x1b\x1b[C", "\x1bx", "日本", "\xe6\x97", "\xff\xfe",
		"\x1b[200~pasted\ntext\x1b[201~after", "\x1b[200~no end", "\x1b[200~\x1b[201", "\x1b[<0;10;5M",
		"\x1b[" + strings.Repeat("1", 80) + "m", "\x1b\xd0\xb6", "\x1b[200~a\x1b[200~b\x1b[201~",
	} {
		f.Add([]byte(seed), uint8(1), uint8(3))
	}
	f.Fuzz(func(t *testing.T, in []byte, a, b uint8) {
		whole := decodeAll(in, nil)
		var cuts []int
		for _, c := range []int{int(a), int(b)} {
			if len(in) > 0 {
				cuts = append(cuts, c%(len(in)+1))
			}
		}
		slices.Sort(cuts)
		if cut := decodeAll(in, cuts); !slices.Equal(whole, cut) {
			t.Fatalf("%q decodes to\n%q at once, but to\n%q cut at %v", in, whole, cut, cuts)
		}
		for _, k := range whole {
			if k == "" {
				t.Fatalf("%q gave an empty key: %q", in, whole)
			}
		}
		joined := strings.Join(whole, "")
		if joined != string(in) && joined != string(in)+pasteEnd {
			t.Fatalf("%q decodes to %q, which is not the same bytes", in, whole)
		}
	})
}
