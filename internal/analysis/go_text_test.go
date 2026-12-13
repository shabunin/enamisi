package analysis

import (
	"reflect"
	"strings"
	"testing"
)

// The signature of a function is written on one line, as gofmt writes one.
func TestFuncSignatureOnOneLine(t *testing.T) {
	src := `package p

func plain(a, b int, s string) error { return nil }
func (r *T) method(xs ...string) (n int, err error) { return }
func (T) value() {}
func generic[K comparable, V any](m map[K]V, f func(K, V) bool) []K { return nil }
func (s *Set[K]) add(k K) {}
func chans(in <-chan int, out chan<- string) <-chan struct{} { return nil }
func long(
	first int, // why
	second string,
) (
	bool,
	error,
) {
	return false, nil
}
func arr(p *[4]byte, q [][]int, f func() (int, error)) (x, y float64) { return }
`
	want := []string{
		"func plain(a, b int, s string) error",
		"func (*T) method(xs ...string) (n int, err error)",
		"func (T) value()",
		"func generic[K comparable, V any](m map[K]V, f func(K, V) bool) []K",
		"func (*Set[K]) add(k K)",
		"func chans(in <-chan int, out chan<- string) <-chan struct{}",
		"func long(first int, second string) (bool, error)",
		"func arr(p *[4]byte, q [][]int, f func() (int, error)) (x, y float64)",
	}
	var got []string
	for _, s := range ExtractFileSymbols("p.go", src) {
		if strings.HasPrefix(s.Signature, "func ") {
			got = append(got, s.Signature)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("signatures:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// What a declaration that was parsed alone came to is remembered: a text that is asked about
// again, or after a change elsewhere in it, is told the same of the declarations that stayed.
func TestSyntaxErrorsOfDeclarationsThatStayed(t *testing.T) {
	broken := "package p\n\nfunc a() {\n\tx := (\n}\n\nfunc b() {\n\treturn\n}\n\nfunc c() {\n\ty := [\n}\n"
	first := goSyntaxErrors("p.go", broken)
	if len(first) != 2 || first[0].Line != 5 || first[1].Line != 13 {
		t.Fatalf("errors of a and c expected on lines 5 and 13: %+v", first)
	}
	if again := goSyntaxErrors("p.go", broken); !reflect.DeepEqual(again, first) {
		t.Fatalf("asked again:\n%+v\nwant\n%+v", again, first)
	}
	// Two lines more above c: its error is two lines lower, and is the same error.
	moved := strings.Replace(broken, "\treturn\n", "\tprintln()\n\tprintln()\n\treturn\n", 1)
	got := goSyntaxErrors("p.go", moved)
	if len(got) != 2 || got[0] != first[0] || got[1].Line != 15 || got[1].Col != first[1].Col || got[1].Message != first[1].Message {
		t.Fatalf("after two lines more in b:\n%+v\nwas\n%+v", got, first)
	}
	// a is mended: only the error of c is left, and it is not the one remembered for a.
	mended := strings.Replace(moved, "\tx := (\n", "\tx := 1\n\t_ = x\n", 1)
	got = goSyntaxErrors("p.go", mended)
	if len(got) != 1 || got[0].Line != 16 {
		t.Fatalf("after a was mended: %+v", got)
	}
	if got := goSyntaxErrors("p.go", strings.Replace(mended, "\ty := [\n", "", 1)); len(got) != 0 {
		t.Fatalf("errors of a text that parses: %+v", got)
	}
}
