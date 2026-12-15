package cbuild

import (
	"debug/dwarf"
	"debug/elf"
	"debug/macho"
	"debug/pe"
	iofs "io/fs"
	"os"
	"path/filepath"
	"strings"
)

// openExe opens a program: not an object file, a library or a script.
func openExe(path string) (debugInfo func() (*dwarf.Data, error), closeFile func() error, ok bool) {
	if f, err := elf.Open(path); err == nil {
		for _, p := range f.Progs {
			if p.Type == elf.PT_INTERP || f.Type == elf.ET_EXEC {
				return f.DWARF, f.Close, true
			}
		}
		f.Close()
		return nil, nil, false
	}
	if f, err := macho.Open(path); err == nil {
		if f.Type == macho.TypeExec {
			return f.DWARF, f.Close, true
		}
		f.Close()
		return nil, nil, false
	}
	if strings.EqualFold(filepath.Ext(path), ".exe") {
		if f, err := pe.Open(path); err == nil {
			return f.DWARF, f.Close, true
		}
	}
	return nil, nil, false
}

// executables returns the programs in a directory and the ones in it.
func executables(dir string) []string {
	var out []string
	_ = filepath.WalkDir(dir, func(path string, d iofs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if path != dir && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		st, err := d.Info()
		if err != nil || !st.Mode().IsRegular() || os.PathSeparator == '/' && st.Mode()&0o111 == 0 {
			return nil
		}
		if _, closeFile, ok := openExe(path); ok {
			_ = closeFile()
			out = append(out, path)
		}
		return nil
	})
	return out
}

// HasDebugInfo reports whether a program was built with -g.
func HasDebugInfo(program string) bool {
	info, closeFile, ok := openExe(program)
	if !ok {
		return false
	}
	defer func() { _ = closeFile() }()
	d, err := info()
	if err != nil {
		return false
	}
	e, err := d.Reader().Next()
	return err == nil && e != nil
}

// builtFrom reports whether a program's debug information says that it contains a source file.
func builtFrom(program, file string) bool {
	info, closeFile, ok := openExe(program)
	if !ok {
		return false
	}
	defer func() { _ = closeFile() }()
	d, err := info()
	if err != nil {
		return false
	}
	for r := d.Reader(); ; r.SkipChildren() {
		e, err := r.Next()
		if err != nil || e == nil {
			return false
		}
		if e.Tag != dwarf.TagCompileUnit {
			continue
		}
		name, _ := e.Val(dwarf.AttrName).(string)
		dir, _ := e.Val(dwarf.AttrCompDir).(string)
		if src := absolute(dir, name); src == file || filepath.Base(src) == filepath.Base(file) && sameFile(src, file) {
			return true
		}
	}
}
