package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/fs"
)

// colorsOf colors line as a line of src, which is the file name.
func colorsOf(name, src, line string) []string {
	analysis.AsmSyntaxOf(name, src)
	runes := []rune(line)
	fg := make([]string, len(runes))
	colorizeAsmLine(runes, fg, analysis.KnownAsmSyntax(name))
	return fg
}

func TestAsmColorsByDialect(t *testing.T) {
	th := currentTheme()
	cases := []struct {
		name, file, src, line, part, color string
	}{
		{"ARM64 immediate", "/p/a.s", ".text\n_start:\n  mov x0, #42\n  svc #0\n", "  mov x0, #42 // exit", "#42", th.Number},
		{"ARM64 comment", "/p/a.s", ".text\n_start:\n  mov x0, #42\n  svc #0\n", "  mov x0, #42 // exit", "// exit", th.Comment},
		{"x86 comment", "/p/b.s", ".text\nf:\n  movq %rdi, %rax\n  ret\n", "  movq $1, %rax # one", "# one", th.Comment},
		{"Go preprocessor", "/p/c_amd64.s", "TEXT ·f(SB),0,$0\n\tRET\n", "#include \"textflag.h\"", "#include", th.Preproc},
		{"Go comment", "/p/c_amd64.s", "TEXT ·f(SB),0,$0\n\tRET\n", "\tMOVQ a+0(FP), AX // a", "// a", th.Comment},
		{"Go pseudo-register", "/p/c_amd64.s", "TEXT ·f(SB),0,$0\n\tRET\n", "\tMOVQ a+0(FP), AX", "FP", "\x1b[1m" + th.Type},
		{"NASM comment", "/p/d.asm", "section .text\nglobal _start\n", "  mov rax, 60 ; exit", "; exit", th.Comment},
		{"NASM preprocessor", "/p/d.asm", "section .text\nglobal _start\n", "%define N 3", "%define", th.Preproc},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fg := colorsOf(c.file, c.src, c.line)
			at := len([]rune(c.line[:strings.Index(c.line, c.part)]))
			for i := at; i < at+len([]rune(c.part)); i++ {
				if fg[i] != c.color {
					t.Fatalf("%q in %q: column %d is %q, want %q", c.part, c.line, i, fg[i], c.color)
				}
			}
		})
	}
}

func TestAsmCommentToggledByDialect(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"arm.s":       ".text\n_start:\n    mov x0, #42\n    svc #0\n",
		"x86.s":       ".text\nf:\n    movq %rdi, %rax\n    ret\n",
		"add_amd64.s": "TEXT ·add(SB),0,$0-24\n\tMOVQ a+0(FP), AX\n\tRET\n",
		"n.asm":       "section .text\nglobal _start\n_start:\n    mov rax, 60\n",
	}
	want := map[string]string{"arm.s": "    // mov x0, #42", "x86.s": "    # movq %rdi, %rax", "add_amd64.s": "\t// MOVQ a+0(FP), AX", "n.asm": "; global _start"}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	app := NewApp(fs.NewOSFS(), 120, 40, OutputCallbacks{Write: func(string) {}}, root)
	for name := range files {
		app.OpenFile(filepath.Join(root, name))
		buf := app.ActiveBuffer()
		buf.Cursor.Line = map[string]int{"arm.s": 2, "x86.s": 2, "add_amd64.s": 1, "n.asm": 1}[name]
		app.toggleComment(buf)
		if got := buf.Lines[buf.Cursor.Line]; got != want[name] {
			t.Errorf("%s: got %q, want %q", name, got, want[name])
		}
	}
}
