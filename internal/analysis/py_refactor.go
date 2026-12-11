package analysis

import (
	_ "embed"
	"errors"
	"strings"
)

//go:embed scripts/refactor.py
var pythonRefactor string

// pyRefactor asks the script for a refactoring of a Python file.
func pyRefactor(kind, src string, line, col int, sel Selection, name string) (res struct {
	Src, Title, Error string
	Kinds             []string
}, err error) {
	if sel == (Selection{}) || kind == "inline" {
		sel = Selection{line, col, line, col}
	}
	err = runPython(pythonRefactor, map[string]any{
		"src": strings.ReplaceAll(src, "\r\n", "\n"), "what": kind, "name": name,
		"line": sel.Line + 1, "col": sel.Col, "end_line": sel.EndLine + 1, "end_col": sel.EndCol,
	}, &res)
	if err == nil && res.Error != "" {
		err = errors.New(res.Error)
	}
	return res, err
}

// PythonRefactorings returns the refactorings that make sense for selected code, or at the cursor.
func PythonRefactorings(src string, sel Selection) []string {
	res, err := pyRefactor("applicable", src, sel.Line, sel.Col, sel, "")
	if err != nil {
		return nil
	}
	return res.Kinds
}

// refactorPython extracts a function or a variable, or inlines one.
func refactorPython(kind, file, src string, line, col int, sel Selection, name string) (RefactorResult, error) {
	switch kind {
	case "extract-function", "extract-variable", "inline":
	default:
		return RefactorResult{}, errors.New("this refactoring is for Go files")
	}
	res, err := pyRefactor(kind, src, line, col, sel, name)
	if err != nil {
		return RefactorResult{}, err
	}
	return RefactorResult{Title: res.Title, Files: map[string]string{file: res.Src}}, nil
}
