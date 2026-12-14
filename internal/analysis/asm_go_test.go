package analysis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// goAsmPackage writes a Go package whose function Add and struct Pair are used by its assembly
// for two processors, and returns its directory.
func goAsmPackage(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"go.mod": "module sq\n\ngo 1.22\n",
		"sq.go": "package sq\n\nconst Scale = 3\n\ntype Pair struct{ A, B int64 }\n\n" +
			"// Add returns a+b.\nfunc Add(a, b int64) int64\n\nfunc Sum(p *Pair) int64\n\nfunc Twice(x int64) int64 { return Add(x, x) }\n",
		"add_amd64.s": "#include \"textflag.h\"\n#include \"go_asm.h\"\n\n" +
			"// func Add(a, b int64) int64\nTEXT ·Add(SB), NOSPLIT, $0-24\n\tMOVQ a+0(FP), AX\n\tADDQ b+8(FP), AX\n\tMOVQ AX, ret+16(FP)\n\tRET\n\n" +
			"TEXT ·Sum(SB), NOSPLIT, $0-16\n\tMOVQ p+0(FP), BX\n\tMOVQ Pair_A(BX), AX\n\tADDQ Pair_B(BX), AX\n\tIMULQ $const_Scale, AX\n\tMOVQ AX, ret+8(FP)\n\tRET\n\n" +
			"TEXT other·Add(SB), NOSPLIT, $0\n\tRET\n",
		"add_arm64.s": "#include \"textflag.h\"\n\nTEXT ·Add(SB), NOSPLIT, $0-24\n\tMOVD a+0(FP), R0\n\tMOVD b+8(FP), R1\n\tADD R1, R0\n\tMOVD R0, ret+16(FP)\n\tRET\n",
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// at returns the 0-based line and byte column of the first word in src, after the text before.
func at(t *testing.T, src, before, word string) (int, int) {
	t.Helper()
	i := strings.Index(src, before)
	if i < 0 {
		t.Fatalf("no %q", before)
	}
	j := strings.Index(src[i:], word)
	if j < 0 {
		t.Fatalf("no %q after %q", word, before)
	}
	off := i + j
	return strings.Count(src[:off], "\n"), off - strings.LastIndex(src[:off], "\n") - 1
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestGoAssemblyLeadsToGo(t *testing.T) {
	dir := goAsmPackage(t)
	asm := filepath.Join(dir, "add_amd64.s")
	goFile := filepath.Join(dir, "sq.go")
	src := read(t, asm)
	sem := Sem{FS: osFS, Root: dir}

	for _, c := range []struct{ before, word, name, kind string }{
		{"TEXT ·", "Add", "Add", "func"},
		{"MOVQ ", "Pair_A", "A", "field"},
		{"IMULQ $", "const_Scale", "Scale", "const"},
	} {
		line, col := at(t, src, c.before, c.word)
		sym := sem.Definition(asm, src, line, col)
		if sym == nil || sym.Name != c.name || sym.FilePath != goFile {
			t.Errorf("definition of %s: got %+v", c.word, sym)
		}
	}
	// pkg·name belongs to another package.
	line, col := at(t, src, "TEXT other·", "Add")
	if sym := sem.Definition(asm, src, line, col); sym != nil && sym.FilePath == goFile {
		t.Errorf("other·Add led to %+v", sym)
	}
	// The doc of the Go declaration shows in the assembly.
	line, col = at(t, src, "TEXT ·", "Add")
	if sym := sem.Hover(asm, src, line, col); sym == nil || !strings.Contains(sym.Doc, "returns a+b") {
		t.Errorf("hover of ·Add: got %+v", sym)
	}

	// The uses of Add are in Go and in the assembly for both processors.
	gosrc := read(t, goFile)
	line, col = at(t, gosrc, "func ", "Add")
	_, refs := sem.References(goFile, gosrc, line, col)
	files := map[string]int{}
	for _, r := range refs {
		files[filepath.Base(r.FilePath)]++
	}
	if files["sq.go"] != 2 || files["add_amd64.s"] != 1 || files["add_arm64.s"] != 1 {
		t.Errorf("references of Add by file: %v", files)
	}
	line, col = at(t, src, "TEXT ·", "Add")
	if _, refs := sem.References(asm, src, line, col); len(refs) != len(files)+1 {
		t.Errorf("references from the assembly: %d, want %d", len(refs), len(files)+1)
	}

	// A function without a body is implemented by the assembly.
	line, col = at(t, gosrc, "func ", "Add")
	_, impls := sem.Implementations(goFile, gosrc, line, col)
	if len(impls) != 2 {
		t.Errorf("implementations of Add: %+v", impls)
	}
}

func TestGoRenameRenamesAssembly(t *testing.T) {
	dir := goAsmPackage(t)
	asm := filepath.Join(dir, "add_amd64.s")
	goFile := filepath.Join(dir, "sq.go")
	gosrc := read(t, goFile)

	line, col := at(t, gosrc, "func ", "Add")
	res, err := RenameGo(osFS, dir, nil, map[string]string{goFile: gosrc}, goFile, line, col, "Add", "Plus")
	if err != nil {
		t.Fatal(err)
	}
	amd, arm := res.Files[asm], res.Files[filepath.Join(dir, "add_arm64.s")]
	if !strings.Contains(amd, "// func Plus(a, b int64)") || !strings.Contains(amd, "TEXT ·Plus(SB)") || !strings.Contains(arm, "TEXT ·Plus(SB)") || !strings.Contains(amd, "TEXT other·Add(SB)") {
		t.Errorf("assembly after renaming Add:\n%s\n%s", amd, arm)
	}

	// From the assembly: the field, the constant and the struct, by their go_asm.h names.
	src := read(t, asm)
	for _, c := range []struct{ before, word, typed, goWant, asmWant string }{
		{"MOVQ ", "Pair_A", "Pair_First", "First, B int64", "Pair_First(BX)"},
		{"IMULQ $", "const_Scale", "Factor", "const Factor = 3", "$const_Factor"},
		{"MOVQ ", "Pair_A", "Couple__size", "type Couple struct", "Couple_A(BX)"},
	} {
		line, col := at(t, src, c.before, c.word)
		res, err := RenameAssembly(osFS, dir, nil, map[string]string{asm: src}, asm, line, col, c.word, c.typed)
		if c.typed == "Couple__size" {
			// Pair_A names the field; the type is renamed from Pair__size, or from Go.
			line, col = at(t, gosrc, "type ", "Pair")
			res, err = RenameGo(osFS, dir, nil, map[string]string{goFile: gosrc}, goFile, line, col, "Pair", "Couple")
		}
		if err != nil {
			t.Errorf("rename %s: %v", c.word, err)
			continue
		}
		if !strings.Contains(res.Files[goFile], c.goWant) || !strings.Contains(res.Files[asm], c.asmWant) {
			t.Errorf("rename %s to %s:\n%s\n%s", c.word, c.typed, res.Files[goFile], res.Files[asm])
		}
	}

	// A name that the assembly already has would link it to something else.
	if err := os.WriteFile(filepath.Join(dir, "more_amd64.s"), []byte("TEXT ·Plus(SB), 0, $0\n\tRET\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	line, col = at(t, gosrc, "func ", "Add")
	if _, err := RenameGo(osFS, dir, nil, map[string]string{goFile: gosrc}, goFile, line, col, "Add", "Plus"); err == nil {
		t.Error("renamed Add to Plus, which more_amd64.s defines")
	}

	// Unsaved edits in an open .s buffer must be preserved when renaming from Go.
	unsavedAsm := strings.Replace(src, "RET", "// unsaved comment\n\tRET", 1)
	res, err = RenameGo(osFS, dir, nil, map[string]string{goFile: gosrc, asm: unsavedAsm}, goFile, line, col, "Add", "AddValues")
	if err != nil {
		t.Fatalf("rename with unsaved .s overlay: %v", err)
	}
	if !strings.Contains(res.Files[asm], "TEXT ·AddValues(SB)") || !strings.Contains(res.Files[asm], "// unsaved comment") {
		t.Errorf("unsaved .s edit lost on rename:\n%s", res.Files[asm])
	}
}
