package analysis

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/shabunin/enamisi/internal/fs"
)

// Comments and strings, or a symbol.
var reAsmSymbol = regexp.MustCompile(`(?m)//.*|/\*[\s\S]*?\*/|;.*|^\s*#.*|#\s.*|"(?:[^"\\\n]|\\.)*"|'(?:[^'\\\n]|\\.)'|([A-Za-z_.$][\w.$]*)`)

var reAsmName = regexp.MustCompile(`^[A-Za-z_.$][\w.$]*$`)

// RenameAssembly renames a symbol of the assembler in all files, as symbols have no scopes there.
func RenameAssembly(fsys fs.FileSystem, root string, files []string, overrides map[string]string, filePath string, line, col int, oldName, newName string) (RenameResult, error) {
	var none RenameResult
	// A name in Go assembly that the Go package declares is renamed in Go, which renames it here.
	sem := Sem{FS: fsys, Root: root, Unsaved: overrides}
	curSrc, ok := overrides[filePath]
	if !ok {
		curSrc, _ = fsys.ReadFile(filePath)
	}
	if _, o := sem.goAsmDecl(filePath, curSrc, line, col); o != nil {
		asmName := goAsmName(curSrc, line, col)
		goName := goAsmNewName(asmName, o.Name, newName)
		return RenameGo(fsys, root, nil, overrides, o.Decl.File, o.Decl.Line-1, o.Decl.Col-1, o.Name, goName)
	}
	if !reAsmName.MatchString(newName) {
		return none, fmt.Errorf("%q is not a valid symbol", newName)
	}
	res := RenameResult{Files: make(map[string]string)}
	rename := func(fp string) error {
		src, open := overrides[fp]
		if !open {
			var err error
			if src, err = fsys.ReadFile(fp); err != nil {
				return nil
			}
		}
		var b strings.Builder
		last, count := 0, 0
		for _, m := range reAsmSymbol.FindAllStringSubmatchIndex(src, -1) {
			if m[2] < 0 {
				continue
			}
			// The dot of a local label may or may not be taken as part of its name.
			name, dot := src[m[2]:m[3]], ""
			if !strings.HasPrefix(oldName, ".") && strings.HasPrefix(name, ".") {
				name, dot = name[1:], "."
			}
			switch name {
			case newName:
				return fmt.Errorf("there is already a %s in %s", newName, fp)
			case oldName:
				b.WriteString(src[last:m[2]] + dot + newName)
				last = m[3]
				count++
			}
		}
		if count > 0 {
			res.Files[fp] = b.String() + src[last:]
			res.Count += count
		}
		return nil
	}
	for _, fp := range files {
		if DetectLang(fp) == LangASM || DetectLang(fp) == LangC && strings.HasSuffix(fp, ".S") {
			if err := rename(fp); err != nil {
				return none, err
			}
		}
	}
	return res, nil
}
