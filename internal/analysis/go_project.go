package analysis

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shabunin/enamisi/internal/deadcode"
	"github.com/shabunin/enamisi/internal/platform"
)

// Checks of a whole Go module. Each is made by a process of its own, at a low priority: it reads
// every package the module depends on, which takes seconds and memory that the editor is not to
// keep.

// goWorkerPatience is how long such a check may take.
const goWorkerPatience = 5 * time.Minute

var goWorkers struct {
	mu      sync.Mutex
	running map[*exec.Cmd]context.CancelFunc
}

// goWorker runs a program in dir and returns what it printed.
func goWorker(dir string, env []string, name string, args ...string) ([]byte, []byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), goWorkerPatience)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	platform.ConfigureProcessGroup(cmd)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	goWorkers.mu.Lock()
	err := cmd.Start()
	if err == nil {
		if goWorkers.running == nil {
			goWorkers.running = map[*exec.Cmd]context.CancelFunc{}
		}
		goWorkers.running[cmd] = cancel
	}
	goWorkers.mu.Unlock()
	if err != nil {
		return nil, nil, err
	}
	platform.LowerPriority(cmd.Process.Pid)
	err = cmd.Wait()
	goWorkers.mu.Lock()
	delete(goWorkers.running, cmd)
	goWorkers.mu.Unlock()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return out.Bytes(), errs.Bytes(), err
}

// StopGoWorkers ends the checks of whole modules that run.
func StopGoWorkers() {
	goWorkers.mu.Lock()
	defer goWorkers.mu.Unlock()
	for _, cancel := range goWorkers.running {
		cancel()
	}
}

// halfTheProcessors is an environment that leaves the editor half of the machine.
func halfTheProcessors() string {
	return "GOMAXPROCS=" + strconv.Itoa(max(1, runtime.NumCPU()/2))
}

// GoModuleRoot is the directory of the go.mod that a file is under, or "".
func GoModuleRoot(file string) string {
	if !filepath.IsAbs(file) {
		return ""
	}
	for dir := filepath.Dir(file); ; dir = filepath.Dir(dir) {
		if st, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil && !st.IsDir() {
			return dir
		}
		if filepath.Dir(dir) == dir {
			return ""
		}
	}
}

// --- Functions that nothing reaches ---

// UnusedFunc is a Go function that no program or test of its module can reach, nor another
// module.
type UnusedFunc = deadcode.Func

// WorkerProgram is the program that is started for a check that needs a process of its own: the
// editor itself, which says so when it starts. Nothing else is: a test must not start itself.
var WorkerProgram string

// FindUnusedFunctions finds the functions of the module at root that nothing reaches: the
// editor is started anew for it, as "enamisi unused". A test puts the search in its place.
var FindUnusedFunctions = func(root string) ([]UnusedFunc, error) {
	if WorkerProgram == "" {
		return nil, errors.New("there is no program to look for them")
	}
	out, errs, err := goWorker(root, []string{"GOGC=50", halfTheProcessors()}, WorkerProgram, "unused", "--json", root)
	var answer struct {
		Funcs []UnusedFunc `json:"funcs"`
		Error string       `json:"error"`
	}
	if jerr := json.Unmarshal(out, &answer); jerr != nil {
		if err == nil {
			err = jerr
		}
		return nil, fmt.Errorf("%w: %s", err, firstLine(string(errs)))
	}
	if answer.Error != "" {
		return nil, errors.New(answer.Error)
	}
	return answer.Funcs, nil
}

// UnusedFuncDiagnostics tells of the functions of a file that nothing reaches. They are looked
// for by name in src, the text of the file as it is now, so that they are told of where they
// are, and not at all once they are gone.
func UnusedFuncDiagnostics(file, src string, funcs []UnusedFunc) []Diagnostic {
	var out []Diagnostic
	lines := strings.Split(src, "\n")
	for _, f := range funcs {
		if f.File != file {
			continue
		}
		line, col := goFuncLine(lines, f.Name)
		if line == 0 {
			continue
		}
		what := "function"
		if strings.Contains(f.Name, ".") {
			what = "method"
		}
		out = append(out, Diagnostic{
			Code: CodeGoUnusedFunc, Severity: SevWarning, FilePath: file, Line: line, Col: col,
			Message: fmt.Sprintf("%s %s is never called: nothing in the project reaches it", what, f.Name),
		})
	}
	return out
}

// The codes of the findings that are made for a whole module.
const (
	CodeGoUnusedFunc = "GO-UNUSED-FUNC"
	CodeGoVuln       = "GO-VULN"
)

// goFuncLine finds where a function is declared in the lines of a file: Func, or Type.Method.
// It returns the line and column, 1-based, or zeros.
func goFuncLine(lines []string, name string) (int, int) {
	typ, fn, method := strings.Cut(name, ".")
	var re *regexp.Regexp
	if method {
		re = regexp.MustCompile(`^func\s*\(\s*(?:\w+\s+)?\*?` + regexp.QuoteMeta(typ) + `(?:\[[^\]]*\])?\s*\)\s*(` + regexp.QuoteMeta(fn) + `)\s*[(\[]`)
	} else {
		re = regexp.MustCompile(`^func\s+(` + regexp.QuoteMeta(typ) + `)\s*[(\[]`)
	}
	for i, line := range lines {
		if m := re.FindStringSubmatchIndex(line); m != nil {
			return i + 1, m[2] + 1
		}
	}
	return 0, 0
}

// --- Vulnerabilities that the code reaches ---

// GoVuln is a known vulnerability in what a module depends on, that its code reaches.
type GoVuln struct {
	ID      string // as vuln.go.dev names it: GO-2022-1059
	Summary string
	Module  string // what has it; "stdlib" is the standard library
	Version string // the version in use
	Fixed   string // the version that is free of it, if there is one
	Symbol  string // the function of it that is reached
	File    string // where the module's own code calls towards it
	Line    int
	Col     int
}

// HasGovulncheck tells whether govulncheck, the checker of the Go team, is installed.
var HasGovulncheck = func() bool { return platform.ResolveTool("govulncheck") != "" }

// ErrNoGovulncheck is returned when govulncheck is not installed.
var ErrNoGovulncheck = errors.New("govulncheck is not installed: go install golang.org/x/vuln/cmd/govulncheck@latest")

// FindGoVulnerabilities asks govulncheck for the known vulnerabilities that the code of the
// module at root reaches. govulncheck fetches the list of them from vuln.go.dev, and tells it
// nothing of the module.
var FindGoVulnerabilities = func(root string) ([]GoVuln, error) {
	bin := platform.ResolveTool("govulncheck")
	if bin == "" {
		return nil, ErrNoGovulncheck
	}
	out, errs, err := goWorker(root, []string{halfTheProcessors()}, bin, "-format", "json", "./...")
	vulns, perr := parseGovulncheck(out, root)
	if perr != nil || err != nil && len(vulns) == 0 {
		if msg := firstLine(string(errs)); msg != "" {
			return nil, errors.New("govulncheck: " + msg)
		}
		return nil, errors.Join(err, perr)
	}
	return vulns, nil
}

// parseGovulncheck reads what govulncheck prints as JSON: a row of objects, of which "osv" is a
// vulnerability and "finding" a place where one is met. Only those are kept where a function
// that has it is called, which is what govulncheck is sure of.
func parseGovulncheck(out []byte, root string) ([]GoVuln, error) {
	type frame struct {
		Module   string `json:"module"`
		Version  string `json:"version"`
		Function string `json:"function"`
		Receiver string `json:"receiver"`
		Position *struct {
			Filename string `json:"filename"`
			Line     int    `json:"line"`
			Column   int    `json:"column"`
		} `json:"position"`
	}
	var message struct {
		OSV *struct {
			ID      string `json:"id"`
			Summary string `json:"summary"`
		} `json:"osv"`
		Finding *struct {
			OSV   string  `json:"osv"`
			Fixed string  `json:"fixed_version"`
			Trace []frame `json:"trace"`
		} `json:"finding"`
	}
	summaries := map[string]string{}
	var vulns []GoVuln
	seen := map[string]bool{}
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		message.OSV, message.Finding = nil, nil
		if err := dec.Decode(&message); err == io.EOF {
			break
		} else if err != nil {
			return nil, err
		}
		if message.OSV != nil {
			summaries[message.OSV.ID] = message.OSV.Summary
		}
		f := message.Finding
		if f == nil || len(f.Trace) < 2 || f.Trace[0].Function == "" {
			continue
		}
		// The trace goes from the function that has the vulnerability to the module's own code.
		in, from := f.Trace[0], f.Trace[len(f.Trace)-1]
		if from.Position == nil || from.Position.Filename == "" {
			continue
		}
		v := GoVuln{
			ID: f.OSV, Module: in.Module, Version: in.Version, Fixed: f.Fixed, Symbol: in.Function,
			File: from.Position.Filename, Line: from.Position.Line, Col: from.Position.Column,
		}
		if in.Receiver != "" {
			v.Symbol = strings.TrimPrefix(in.Receiver, "*") + "." + in.Function
		}
		if !filepath.IsAbs(v.File) {
			v.File = filepath.Join(root, v.File)
		}
		if key := fmt.Sprintf("%s %s:%d", v.ID, v.File, v.Line); !seen[key] {
			seen[key] = true
			vulns = append(vulns, v)
		}
	}
	for i := range vulns {
		vulns[i].Summary = summaries[vulns[i].ID]
	}
	sort.SliceStable(vulns, func(i, j int) bool {
		if vulns[i].File != vulns[j].File {
			return vulns[i].File < vulns[j].File
		}
		return vulns[i].Line < vulns[j].Line
	})
	return vulns, nil
}

// GoVulnDiagnostics tells of the vulnerabilities in a file of the module at root: in Go code,
// where it calls towards one, and in go.mod, at what it requires that has them. src is the text
// of the file as it is now: a line that no longer calls the function is not told of.
func GoVulnDiagnostics(file, src, root string, vulns []GoVuln) []Diagnostic {
	lines := strings.Split(src, "\n")
	var out []Diagnostic
	if file == filepath.Join(root, "go.mod") {
		type found struct {
			ids   []string
			fixed string
			v     GoVuln
		}
		byModule := map[string]*found{}
		var order []string
		for _, v := range vulns {
			f := byModule[v.Module]
			if f == nil {
				f = &found{v: v}
				byModule[v.Module] = f
				order = append(order, v.Module)
			}
			if !slices.Contains(f.ids, v.ID) {
				f.ids = append(f.ids, v.ID)
			}
			if v.Fixed != "" && (f.fixed == "" || laterVersion(v.Fixed, f.fixed)) {
				f.fixed = v.Fixed
			}
		}
		for _, module := range order {
			f := byModule[module]
			for i, line := range lines {
				fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(line), "require "))
				if len(fields) < 2 || fields[0] != module || !strings.HasPrefix(fields[1], "v") {
					continue
				}
				msg := fmt.Sprintf("%s %s has a vulnerability that the code reaches: %s", module, fields[1], strings.Join(f.ids, ", "))
				if len(f.ids) > 1 {
					msg = fmt.Sprintf("%s %s has %d vulnerabilities that the code reaches: %s", module, fields[1], len(f.ids), strings.Join(f.ids, ", "))
				}
				if f.fixed != "" {
					msg += "; fixed in " + f.fixed
				}
				out = append(out, Diagnostic{Code: CodeGoVuln, Severity: SevWarning, FilePath: file, Line: i + 1, Col: strings.Index(line, module) + 1, Message: msg})
				break
			}
		}
		return out
	}
	for _, v := range vulns {
		if v.File != file || v.Line < 1 || v.Line > len(lines) {
			continue
		}
		line := lines[v.Line-1]
		name := v.Symbol[strings.LastIndex(v.Symbol, ".")+1:]
		at := strings.Index(line, name)
		if at < 0 {
			continue // the line is another one now
		}
		in := v.Module
		if in == "stdlib" {
			in = "the standard library"
		}
		msg := fmt.Sprintf("%s: %s (%s %s", v.ID, v.Summary, in, v.Version)
		if v.Summary == "" {
			msg = fmt.Sprintf("%s: a known vulnerability in %s (%s %s", v.ID, v.Symbol, in, v.Version)
		}
		if v.Fixed != "" {
			msg += ", fixed in " + v.Fixed
		}
		out = append(out, Diagnostic{Code: CodeGoVuln, Severity: SevWarning, FilePath: file, Line: v.Line, Col: at + 1, Message: msg + ")"})
	}
	return out
}

// laterVersion tells whether version a of a module is later than b: v1.10.0 is later than v1.9.0.
func laterVersion(a, b string) bool {
	parse := func(v string) (n [3]int) {
		v, _, _ = strings.Cut(strings.TrimPrefix(v, "v"), "-")
		for i, part := range strings.SplitN(v, ".", 3) {
			n[i], _ = strconv.Atoi(part)
		}
		return n
	}
	x, y := parse(a), parse(b)
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}

// firstLine is the first line of a text that is not empty.
func firstLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}
