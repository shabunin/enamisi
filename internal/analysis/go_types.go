package analysis

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/gosem"
	"github.com/shabunin/enamisi/internal/platform"
)

// AnalyzeGoPackage type-checks a Go file together with the declarations of the rest of its
// package, and returns the errors in that file. src and overrides are unsaved buffer contents.
//
// When allowWarmSync is false and packages the file depends on are not loaded yet, nothing is
// loaded: the file is returned in notLoaded, to be passed to WarmGo off the UI thread.
func AnalyzeGoPackage(fsys fs.FileSystem, projectRoot, filePath, src string, overrides map[string]string, allowWarmSync bool) (diags []Diagnostic, notLoaded []string) {
	snap := goSnapshot(fsys, projectRoot, filePath, src, overrides)
	if snap == nil {
		return nil, nil
	}
	list, err := snap.Diagnostics(filePath, allowWarmSync)
	if err == gosem.ErrNotReady {
		return nil, []string{filePath}
	}
	if err != nil {
		return nil, nil
	}
	return goTypeDiagnostics(snap, list), nil
}

// MergeDiagnostics adds to base the diagnostics of extra that base does not have: those of
// another source about the same file, such as the last build after the type checker. One that
// says the same as one of base about the same line is left out, and so is a compile error of the
// same kind, which another version of the compiler may word differently.
func MergeDiagnostics(base []Diagnostic, extra []Diagnostic) []Diagnostic {
	if len(extra) == 0 {
		return base
	}
	out := append([]Diagnostic(nil), base...)
	for _, ed := range extra {
		dup := false
		for _, bd := range base {
			if bd.FilePath != ed.FilePath || bd.Line != ed.Line {
				continue
			}
			if bd.Message == ed.Message || bd.Code == ed.Code && sameKindOfError[bd.Code] {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, ed)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Line != out[j].Line {
			return out[i].Line < out[j].Line
		}
		if out[i].Col != out[j].Col {
			return out[i].Col < out[j].Col
		}
		return out[i].Code < out[j].Code
	})
	return out
}

// sameKindOfError has the codes of compile errors of which one line has one cause.
var sameKindOfError = map[string]bool{
	"GO-UNUSED": true, "GO-IMPORT": true, "GO-DECL": true, "GO-REDECL": true, "GO-ASSIGN": true, "GO-RETURN": true,
}

var (
	// The name of a file may begin with the letter of a drive, as in C:\x\a.c:3:5.
	reGoCompilerErr = regexp.MustCompile(`^((?:[A-Za-z]:[\\/])?[^:\s][^:\n]*(?:\.(?:go|c|h|py|s|S|asm|mk|cmake)|[Mm]akefile|CMakeLists\.txt)):(\d+):(?:(\d+):)?\s*(.+)$`)

	reCMakeMessage = regexp.MustCompile(`^CMake (Error|Warning)(?: \(dev\))? at ((?:[A-Za-z]:[\\/])?[^:]+):(\d+)`)
	reMakeEnters   = regexp.MustCompile(`: Entering directory '(.*)'$`)
)

// ParseCompilerOutputDiagnostics extracts file:line:col errors from build/run stderr output.
func ParseCompilerOutputDiagnostics(projectRoot, activeFile string, lines []string) map[string][]Diagnostic {
	out := make(map[string][]Diagnostic)
	seen := make(map[string]bool)
	dirs := []string{projectRoot} // where make is
	locate := func(file string) string {
		if file = fs.Native(file); filepath.IsAbs(file) {
			return filepath.Clean(file)
		}
		tries := append(slices.Clone(dirs), filepath.Dir(activeFile))
		slices.Reverse(tries[:len(dirs)])
		for _, dir := range tries {
			if _, err := os.Stat(filepath.Join(dir, file)); err == nil {
				return filepath.Join(dir, file)
			}
		}
		return filepath.Join(projectRoot, file)
	}
	for i, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if m := reMakeEnters.FindStringSubmatch(trimmed); m != nil {
			dirs = append(dirs, fs.Native(m[1]))
		} else if strings.Contains(trimmed, ": Leaving directory '") && len(dirs) > 1 {
			dirs = dirs[:len(dirs)-1]
		}
		if m := reCMakeMessage.FindStringSubmatch(trimmed); m != nil {
			msg := "" // the paragraphs below, which are indented
			for _, next := range lines[i+1:] {
				if strings.TrimSpace(next) == "" {
					continue
				}
				if !strings.HasPrefix(next, " ") {
					break
				}
				msg = strings.TrimSpace(msg + " " + strings.TrimSpace(next))
			}
			d := Diagnostic{Code: "CMAKE", Severity: SevError, Message: msg, FilePath: locate(m[2]), Col: 1}
			d.Line, _ = strconv.Atoi(m[3])
			if m[1] == "Warning" {
				d.Severity = SevWarning
			}
			out[d.FilePath] = append(out[d.FilePath], d)
			continue
		}
		m := reGoCompilerErr.FindStringSubmatch(trimmed)
		if len(m) != 5 {
			continue
		}
		rawFile := m[1]
		ln, _ := strconv.Atoi(m[2])
		col := 1
		if m[3] != "" {
			if c, err := strconv.Atoi(m[3]); err == nil && c > 0 {
				col = c
			}
		}
		msg := strings.TrimSpace(m[4])
		if msg == "" {
			continue
		}
		severity := SevError
		if strings.HasPrefix(msg, "note:") {
			continue
		} else if strings.HasPrefix(msg, "warning:") {
			severity = SevWarning
		}
		fp := locate(rawFile)
		if ext := filepath.Ext(fp); ext == ".c" || ext == ".h" {
			if cc, _ := platform.ResolveCCompiler(); platform.IsGCC(cc) {
				col = byteColumn(fp, ln, col)
			}
		}
		key := fmt.Sprintf("%s:%d:%d:%s", fp, ln, col, msg)
		if seen[key] {
			continue
		}
		seen[key] = true
		code := classifyGoTypeError(msg)
		if strings.HasSuffix(fp, ".c") || strings.HasSuffix(fp, ".h") {
			code = "GCC-ERR"
		} else if strings.HasSuffix(fp, ".s") || strings.HasSuffix(fp, ".asm") {
			code = "AS-ERR"
		} else if !strings.HasSuffix(fp, ".go") && !strings.HasSuffix(fp, ".py") {
			code = "MAKE"
		}
		out[fp] = append(out[fp], Diagnostic{
			Code:     code,
			Severity: severity,
			Message:  msg,
			FilePath: fp,
			Line:     max(1, ln),
			Col:      max(1, col),
		})
	}
	return out
}

// byteColumn converts a column as it is displayed, with tabs of 8, to one in bytes.
func byteColumn(file string, line, col int) int {
	src, err := os.ReadFile(file)
	if err != nil {
		return col
	}
	lines := strings.Split(string(src), "\n")
	if line < 1 || line > len(lines) {
		return col
	}
	shown := 1
	for i, r := range lines[line-1] {
		if shown >= col {
			return i + 1
		}
		if r == '\t' {
			shown += 8 - (shown-1)%8
		} else {
			shown++
		}
	}
	return col
}

func classifyGoTypeError(msg string) string {
	switch {
	case strings.Contains(msg, "declared and not used"):
		return "GO-UNUSED"
	case strings.Contains(msg, "imported and not used"):
		return "GO-IMPORT"
	case strings.Contains(msg, "no new variables on left side of :="):
		return "GO-DECL"
	case strings.Contains(msg, "redeclared in this block"):
		return "GO-REDECL"
	case strings.Contains(msg, "assignment mismatch"):
		return "GO-ASSIGN"
	case strings.Contains(msg, "missing return") || strings.Contains(msg, "return values"):
		return "GO-RETURN"
	case strings.HasPrefix(msg, "undefined:") || strings.Contains(msg, "undefined ("):
		return "GO-UNDEF"
	default:
		return "GO-TYPE"
	}
}
