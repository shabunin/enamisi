package gosem

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The listing of a directory is kept while keys are typed in a buffer, but a file put on disk
// meanwhile is seen once the engine is told that the disk changed.
func TestTypingKeepsTheListingTillTheDiskChanges(t *testing.T) {
	root := t.TempDir()
	write := func(name, src string) {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module m\n\ngo 1.22\n")
	a := filepath.Join(root, "a.go")
	src := "package m\n\nfunc A() int { return G() }\n"
	write("a.go", src)
	e := New(Options{Root: root})
	undefined := func(src string) bool {
		diags, err := e.Snapshot(map[string]string{a: src}).Diagnostics(a, true)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range diags {
			if strings.Contains(d.Message, "undefined: G") {
				return true
			}
		}
		return false
	}
	if !undefined(src) {
		t.Fatal("G is found before it is written")
	}
	src += "// a key\n"
	if !undefined(src) {
		t.Fatal("G is found after a key")
	}
	write("b.go", "package m\n\nfunc G() int { return 1 }\n")
	e.Invalidate()
	src += "// another\n"
	if undefined(src) {
		t.Fatal("a file put on disk is not seen after the engine was told the disk changed")
	}
}

// BenchmarkKeyInABigPackage is a key typed in one file of a package of 60, checked anew. The
// directory was read again and each of its files looked at on disk for every key, as the
// content of the buffer was part of what said the listing was out of date: 475µs a key, 330µs
// once only the buffer is parsed anew.
func BenchmarkKeyInABigPackage(b *testing.B) {
	root := b.TempDir()
	os.WriteFile(filepath.Join(root, "go.mod"), []byte("module m\n\ngo 1.22\n"), 0o644)
	for i := 0; i < 60; i++ {
		os.WriteFile(filepath.Join(root, fmt.Sprintf("f%02d.go", i)), []byte(fmt.Sprintf("package m\n\nfunc F%d(a, b int) int { return a + b }\n", i)), 0o644)
	}
	e := New(Options{Root: root})
	target := filepath.Join(root, "f00.go")
	src := "package m\n\nfunc F0(a, b int) int { return a + b }\n"
	e.Snapshot(map[string]string{target: src}).Diagnostics(target, true)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		src += "//"
		if _, err := e.Snapshot(map[string]string{target: src}).Diagnostics(target, true); err != nil {
			b.Fatal(err)
		}
	}
}
