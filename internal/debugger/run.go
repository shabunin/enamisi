package debugger

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/cbuild"
	"github.com/shabunin/enamisi/internal/platform"
)

// Command is what it takes to run or build a file: one or more programs, each run after the one
// before it succeeded.
type Command struct {
	Dir      string
	Steps    [][]string
	Artifact string // what a build produces

	Project *cbuild.Project // which does the build, if any
	// Program finds what to run afterwards, if only the build shows what that is.
	Program func(context.Context) (string, error)

	Args []string // what the program that Program finds is started with
	Env  []string // NAME=value, added to the environment
}

// With returns the command that starts its program with arguments, in an environment that has
// more variables. The program is the last step, or what Program finds.
func (c Command) With(args, env []string) Command {
	c.Env = append(c.Env[:len(c.Env):len(c.Env)], env...)
	switch {
	case len(args) == 0:
	case c.Program != nil:
		c.Args = append(c.Args[:len(c.Args):len(c.Args)], args...)
	case len(c.Steps) > 0:
		steps := append([][]string(nil), c.Steps...)
		last := steps[len(steps)-1]
		steps[len(steps)-1] = append(last[:len(last):len(last)], args...)
		c.Steps = steps
	}
	return c
}

// String shows the command as it would be typed.
func (c Command) String() string {
	var parts []string
	for _, step := range c.Steps {
		words := make([]string, len(step))
		for i, w := range step {
			words[i] = ShellQuote(w)
		}
		parts = append(parts, strings.Join(words, " "))
	}
	return strings.Join(parts, " && ")
}

// Argvs returns the command lines that run every step, each to be started once the one before it has
// succeeded. A shell runs several in one, but not on Windows, where it does not take every word as
// it is.
func (c Command) Argvs() [][]string {
	if len(c.Steps) == 1 || runtime.GOOS == "windows" {
		return c.Steps
	}
	return [][]string{platform.ShellArgv(platform.ShellName(), c.String())}
}

var (
	reShellSafe   = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)
	reWindowsSafe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./\\~-]+$`)
	reSlashes     = regexp.MustCompile(`(\\+)("|$)`)
)

// ShellQuote quotes a word for the shell, so that cbuild.SplitWords reads it again.
func ShellQuote(w string) string { return shellQuote(w, runtime.GOOS == "windows") }

func shellQuote(w string, windows bool) string {
	switch {
	case windows && reWindowsSafe.MatchString(w), !windows && reShellSafe.MatchString(w):
		return w
	case windows:
		// Programs there read a backslash as such, unless a quote comes after it.
		return `"` + strings.ReplaceAll(reSlashes.ReplaceAllString(w, "$1$1$2"), `"`, `\"`) + `"`
	}
	return "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
}

// projectCommand returns the command that builds the CMake or make project that a file belongs to,
// if it belongs to one. Program is the target that the user wants to run, if they chose one.
func projectCommand(ctx context.Context, projectRoot, file, program string) (c Command, ok bool, err error) {
	if lang := analysis.DetectLang(file); lang != analysis.LangC && lang != analysis.LangASM && !cbuild.IsBuildFile(file) {
		return Command{}, false, nil
	}
	p, ok := cbuild.Find(projectRoot, file)
	if !ok || !p.Builds(ctx, file) {
		return Command{}, false, nil
	}
	var targets []string
	if program != "" {
		targets = []string{program}
	}
	steps, err := p.BuildSteps(targets...)
	return Command{
		Dir: p.Dir, Steps: steps, Project: &p,
		Program: func(ctx context.Context) (string, error) { return p.Program(ctx, file, program) },
	}, true, err
}

// RunCommand returns the command that runs a file with its language's own tools, or that builds the
// project it belongs to, whose Program is to be run then.
func RunCommand(ctx context.Context, projectRoot, file, program string) (Command, error) {
	if c, ok, err := projectCommand(ctx, projectRoot, file, program); ok {
		return c, err
	}
	switch analysis.DetectLang(file) {
	case analysis.LangPython:
		py, err := PythonFor(projectRoot, file)
		if err != nil {
			return Command{}, err
		}
		return Command{Dir: projectRoot, Steps: [][]string{{py, file}}}, nil
	case analysis.LangGo:
		goBin, err := needTool("go")
		if err != nil {
			return Command{}, err
		}
		dir, err := goMainDir(projectRoot, file)
		if err != nil {
			return Command{}, err
		}
		return Command{Dir: dir, Steps: [][]string{{goBin, "run", "-buildvcs=false", "."}}}, nil
	}
	c, err := BuildCommand(ctx, projectRoot, file)
	if err != nil {
		return Command{}, err
	}
	c.Steps = append(c.Steps, []string{c.Artifact})
	return c, nil
}

// BuildCommand returns the command that compiles a file with its language's own tools.
func BuildCommand(ctx context.Context, projectRoot, file string) (Command, error) {
	if c, ok, err := projectCommand(ctx, projectRoot, file, ""); ok {
		c.Program = nil
		return c, err
	}
	base := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	out := platform.TempFile("build-" + base + platform.ExeSuffix())
	c := Command{Dir: projectRoot, Artifact: out}
	switch analysis.DetectLang(file) {
	case analysis.LangASM:
		steps, err := AsmBuildSteps(file, out)
		if err != nil {
			return Command{}, err
		}
		c.Steps = steps
	case analysis.LangC:
		args, err := CBuildArgs(file, out)
		if err != nil {
			return Command{}, err
		}
		c.Steps = [][]string{args}
	case analysis.LangPython:
		py, err := PythonFor(projectRoot, file)
		if err != nil {
			return Command{}, err
		}
		c.Steps, c.Artifact = [][]string{{py, "-m", "py_compile", file}}, ""
	case analysis.LangGo:
		goBin, err := needTool("go")
		if err != nil {
			return Command{}, err
		}
		c.Dir = filepath.Dir(file)
		c.Steps = [][]string{{goBin, "build", "-buildvcs=false", "-o", out, "."}}
	default:
		return Command{}, fmt.Errorf("don't know how to build %s", filepath.Base(file))
	}
	return c, nil
}

func needTool(name string) (string, error) {
	if p := platform.ResolveTool(name); p != "" {
		return p, nil
	}
	return "", fmt.Errorf("%s is not installed — %s", name, platform.InstallHint())
}

// PythonFor returns the project's own interpreter if it has a virtual environment, else python3.
func PythonFor(projectRoot, file string) (string, error) {
	for dir := filepath.Dir(file); ; dir = filepath.Dir(dir) {
		for _, env := range []string{".venv", "venv"} {
			for _, bin := range []string{"bin/python", `Scripts\python.exe`} {
				p := filepath.Join(dir, env, bin)
				if st, err := os.Stat(p); err == nil && !st.IsDir() {
					return p, nil
				}
			}
		}
		if dir == projectRoot || dir == filepath.Dir(dir) || !strings.HasPrefix(dir, projectRoot) {
			return needTool("python3")
		}
	}
}

var reGoMain = regexp.MustCompile(`(?m)^package main\b`)

func isGoMainDir(dir string) bool {
	files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		if src, err := os.ReadFile(f); err == nil && reGoMain.Match(src) && strings.Contains(string(src), "func main()") {
			return true
		}
	}
	return false
}

// goMainDir returns the directory of the program a Go file belongs to: its own package, or the only
// program of the project.
func goMainDir(projectRoot, file string) (string, error) {
	if dir := filepath.Dir(file); isGoMainDir(dir) {
		return dir, nil
	}
	if isGoMainDir(projectRoot) {
		return projectRoot, nil
	}
	var mains []string
	dirs, _ := filepath.Glob(filepath.Join(projectRoot, "cmd", "*"))
	for _, d := range dirs {
		if isGoMainDir(d) {
			mains = append(mains, d)
		}
	}
	switch len(mains) {
	case 1:
		return mains[0], nil
	case 0:
		return "", errors.New("this package is not a program, and the project has none in its root or cmd/")
	}
	var names []string
	for _, d := range mains {
		names = append(names, filepath.Base(d))
	}
	return "", fmt.Errorf("open the program to run: cmd/{%s}", strings.Join(names, ","))
}

// GoMainFile returns the file with the main function of the program a Go file belongs to.
func GoMainFile(projectRoot, file string) (string, error) {
	dir, err := goMainDir(projectRoot, file)
	if err != nil {
		return "", err
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	for _, f := range files {
		if src, err := os.ReadFile(f); err == nil && !strings.HasSuffix(f, "_test.go") && strings.Contains(string(src), "func main()") {
			return f, nil
		}
	}
	return "", errors.New("no main function in " + dir)
}

// AsmBuildSteps assembles and links file. A program with a main function is linked with the C library.
func AsmBuildSteps(file, out string) ([][]string, error) {
	src, _ := os.ReadFile(file)
	usesLibc := !regexp.MustCompile(`(?m)^\s*_start\s*:`).Match(src)
	if usesLibc || runtime.GOOS == "darwin" {
		cc, _ := platform.ResolveCCompiler()
		if cc == "" {
			return nil, fmt.Errorf("no C compiler is installed — %s", platform.InstallHint())
		}
		if platform.ForMicrosoft(cc) {
			return asmForMicrosoft(cc, file, out, usesLibc), nil
		}
		if runtime.GOOS == "darwin" {
			// The lines of the source stay in the object file, which must be there to debug the program.
			obj := out + ".o"
			link := []string{cc, obj, "-o", out}
			if !usesLibc {
				link = append(link, "-nostartfiles", "-Wl,-e,_start")
			}
			return [][]string{{cc, "-g", "-c", file, "-o", obj}, link}, nil
		}
		return [][]string{{cc, "-g", file, "-o", out}}, nil
	}
	as, err := needTool("as")
	if clang := platform.ResolveTool("clang"); err != nil && platform.ForMicrosoft(clang) {
		return asmForMicrosoft(clang, file, out, usesLibc), nil
	}
	if err != nil {
		return nil, err
	}
	ld, err := needTool("ld")
	if err != nil {
		return nil, err
	}
	obj := out + ".o"
	link := []string{ld, "-o", out, obj}
	if runtime.GOOS == "windows" { // it would begin with the C library, and calls the system by way of a library
		link = append(link, "-e", "_start", "-lkernel32")
	}
	return [][]string{{as, "-g", "-o", obj, file}, link}, nil
}

// asmForMicrosoft is AsmBuildSteps for a clang whose programs use Microsoft's C library. Of an assembly
// file it tells the lines and the names only in the form of other systems, which only LLVM's linker
// leaves in the program.
func asmForMicrosoft(clang, file, out string, usesLibc bool) [][]string {
	obj := out + ".o"
	link := []string{clang, "-fuse-ld=lld", "-Wl,-debug:dwarf", obj, "-o", out}
	if usesLibc {
		// The library is not made a part of the program, which would be the smaller part then. The last
		// one has printf and its like, which are in the headers of C otherwise.
		link = append(link, "-Wl,-nodefaultlib:libcmt", "-lmsvcrt", "-llegacy_stdio_definitions")
	} else {
		link = append(link, "-nostdlib", "-Wl,-entry:_start,-subsystem:console", "-lkernel32")
	}
	return [][]string{{clang, "-c", "-gdwarf", file, "-o", obj}, link}
}

// CBuildArgs returns the compiler command for a C program. As make does, it honors CC, CPPFLAGS, CFLAGS,
// LDFLAGS and LDLIBS. Local headers bring in the source files next to them.
func CBuildArgs(file, out string, extra ...string) ([]string, error) {
	cc := cbuild.SplitWords(os.Getenv("CC")) // it may be more than one word: ccache gcc
	if len(cc) == 0 {
		if found, _ := platform.ResolveCCompiler(); found != "" {
			cc = []string{found}
		}
	}
	if len(cc) == 0 {
		return nil, fmt.Errorf("no C compiler is installed — %s", platform.InstallHint())
	}
	return CBuildArgsWith(cc, file, out, extra...), nil
}

// CBuildArgsWith is CBuildArgs with the command of the compiler given, as for a compiler that
// has a sanitizer that the one of $CC may not have.
func CBuildArgsWith(cc []string, file, out string, extra ...string) []string {
	env := func(name string) []string { return cbuild.SplitWords(os.Getenv(name)) }
	args := append(slices.Clone(cc), "-g")
	args = append(args, env("CPPFLAGS")...)
	if flags := env("CFLAGS"); len(flags) > 0 {
		args = append(args, flags...)
	} else {
		args = append(args, "-Wall", "-Wextra")
	}
	args = append(args, extra...)
	sources := CSources(file)
	args = append(args, sources...)
	args = append(args, env("LDFLAGS")...)
	args = append(args, "-o", out)
	args = append(args, env("LDLIBS")...)
	libs := map[string]string{"-lm": "<math.h>", "-pthread": "<pthread.h>"}
	if runtime.GOOS == "windows" {
		delete(libs, "-lm") // it is in the C library there, and Microsoft has no such file
	}
	for _, src := range sources {
		for lib, header := range libs {
			if b, err := os.ReadFile(src); err == nil && strings.Contains(string(b), header) && !contains(args, lib) {
				args = append(args, lib)
			}
		}
	}
	return args
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

var reLocalInclude = regexp.MustCompile(`(?m)^\s*#\s*include\s*"([^"]+)"`)

// CSources returns file and the source files of the local headers it includes, directly or not.
func CSources(file string) []string {
	sources := []string{file}
	seen := map[string]bool{file: true}
	queue := []string{file}
	for len(queue) > 0 {
		f := queue[0]
		queue = queue[1:]
		src, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, m := range reLocalInclude.FindAllStringSubmatch(string(src), -1) {
			h := filepath.Join(filepath.Dir(f), m[1])
			if seen[h] {
				continue
			}
			seen[h] = true
			if _, err := os.Stat(h); err != nil {
				continue
			}
			queue = append(queue, h)
			c := strings.TrimSuffix(h, filepath.Ext(h)) + ".c"
			if _, err := os.Stat(c); err == nil && !seen[c] {
				seen[c] = true
				sources = append(sources, c)
				queue = append(queue, c)
			}
		}
	}
	return sources
}
