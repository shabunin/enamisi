package analysis

import (
	"path/filepath"
	"strings"

	"github.com/shabunin/enamisi/internal/gosem"
)

// The assembly of a Go package names the package's declarations: ·name for its functions and
// variables, and what go_asm.h defines for its constants and structs. These names lead to the Go
// declarations, and are renamed with them.

// goAsmName returns the name at a 0-based line and byte column of Go assembly as the assembler
// writes it: ·name for a symbol of the file's own package, the word as it is otherwise. It is ""
// for a symbol of another package, or where there is no name.
func goAsmName(src string, line, col int) string {
	lines := strings.Split(src, "\n")
	if line < 0 || line >= len(lines) {
		return ""
	}
	text := lines[line]
	isName := func(c byte) bool {
		return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
	}
	col = min(max(col, 0), len(text))
	if col == len(text) || !isName(text[col]) {
		if col == 0 || !isName(text[col-1]) {
			return ""
		}
		col--
	}
	start, end := col, col
	for start > 0 && isName(text[start-1]) {
		start--
	}
	for end < len(text) && isName(text[end]) {
		end++
	}
	word := text[start:end]
	if before, ok := strings.CutSuffix(text[:start], "·"); ok {
		if before != "" && (isName(before[len(before)-1]) || strings.ContainsAny(before[len(before)-1:], "/.")) {
			return "" // pkg·name: another package's
		}
		return "·" + word
	}
	return word
}

// goAsmSnapshot returns the Go engine's view of the package that a file of Go assembly belongs to.
func (s Sem) goAsmSnapshot(file, src string) *gosem.Snapshot {
	if DetectLang(file) != LangASM || !filepath.IsAbs(file) || s.FS != nil && !s.FS.IsOS() || AsmSyntaxOf(file, src).Dialect != AsmGo {
		return nil
	}
	root := s.Root
	if root == "" {
		root = filepath.Dir(file)
	}
	ov := make(map[string]string, len(s.Unsaved)+1)
	for p, content := range s.Unsaved {
		ov[p] = strings.ReplaceAll(content, "\r\n", "\n")
	}
	ov[file] = strings.ReplaceAll(src, "\r\n", "\n")
	return GoEngine(root).Snapshot(ov)
}

// goAsmDecl returns the Go declaration that the name at the cursor of a file of Go assembly
// stands for, with the snapshot that found it.
func (s Sem) goAsmDecl(file, src string, line, col int) (*gosem.Snapshot, *gosem.Object) {
	snap := s.goAsmSnapshot(file, src)
	if snap == nil {
		return nil, nil
	}
	word := goAsmName(src, line, col)
	if word == "" {
		return nil, nil
	}
	o, err := snap.AsmDeclaration(file, word)
	if err != nil || o == nil || !o.Decl.Valid() {
		return nil, nil
	}
	return snap, o
}

// goAsmNewName returns the Go name that newName, typed over the assembler's name of o, gives o:
// the user may type const_N for const_M, or T_f for T_g.
func goAsmNewName(asmName, oldGo, newName string) string {
	if asmName == oldGo+"__size" {
		return strings.TrimSuffix(newName, "__size")
	}
	if prefix, ok := strings.CutSuffix(asmName, oldGo); ok && prefix != "" && prefix != "·" {
		return strings.TrimPrefix(newName, prefix)
	}
	return strings.TrimPrefix(newName, "·")
}
