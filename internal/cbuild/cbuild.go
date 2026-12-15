// Package cbuild builds C projects with CMake or make, and asks those what there is to build.
package cbuild

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/platform"
)

// System is what builds a project.
type System string

const (
	CMake System = "cmake"
	Make  System = "make"
)

// Project is a directory that CMake or make builds.
type Project struct {
	System   System
	Dir      string // with the CMakeLists.txt or makefile
	BuildDir string // of CMake
}

// Target is something that a project can build.
type Target struct {
	Name     string
	Kind     string   // executable, library, phony or file
	Artifact string   // path of the executable
	Sources  []string // absolute paths, as far as they are known
}

var makefiles = []string{"GNUmakefile", "makefile", "Makefile"}

// IsBuildFile reports whether a file says how to build a project.
func IsBuildFile(file string) bool {
	base := filepath.Base(file)
	return base == "CMakeLists.txt" || slices.Contains(makefiles, base) || filepath.Ext(base) == ".mk" || filepath.Ext(base) == ".cmake"
}

func exists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func hasMakefile(dir string) bool {
	return slices.ContainsFunc(makefiles, func(name string) bool { return exists(filepath.Join(dir, name)) })
}

// Find returns the project that a file of the workspace belongs to: the outermost directory with a
// CMakeLists.txt, or else the innermost one with a makefile.
func Find(root, file string) (Project, bool) {
	var dirs []string // innermost first
	if rel, err := filepath.Rel(root, filepath.Dir(file)); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		for dir := filepath.Dir(file); dir != root && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
			dirs = append(dirs, dir)
		}
	}
	dirs = append(dirs, root)
	for _, dir := range slices.Backward(dirs) {
		if exists(filepath.Join(dir, "CMakeLists.txt")) {
			return Project{System: CMake, Dir: dir, BuildDir: buildDir(dir)}, true
		}
	}
	for _, dir := range dirs {
		if hasMakefile(dir) {
			return Project{System: Make, Dir: dir}, true
		}
	}
	return Project{}, false
}

// cacheFiles returns the caches of CMake's build directories in a directory.
func cacheFiles(dir string) []string {
	var out []string
	for _, pattern := range []string{"", "*", filepath.Join("*", "*")} {
		m, _ := filepath.Glob(filepath.Join(dir, pattern, "CMakeCache.txt"))
		out = append(out, m...)
	}
	return out
}

// buildDir returns where CMake built a project last, or where it is going to.
func buildDir(dir string) string {
	best, when := filepath.Join(dir, "build"), time.Time{}
	for _, cache := range cacheFiles(dir) {
		st, err := os.Stat(cache)
		if err != nil || !st.ModTime().After(when) {
			continue
		}
		src, err := os.ReadFile(cache)
		if err != nil {
			continue
		}
		for _, ln := range strings.Split(string(src), "\n") {
			if home, ok := strings.CutPrefix(strings.TrimSpace(ln), "CMAKE_HOME_DIRECTORY:INTERNAL="); ok && sameFile(home, dir) {
				best, when = filepath.Dir(cache), st.ModTime()
			}
		}
	}
	return best
}

func sameFile(a, b string) bool {
	x, err1 := os.Stat(a)
	y, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(x, y)
}

func tool(name string) (string, error) {
	if p := platform.ResolveTool(name); p != "" {
		return p, nil
	}
	return "", fmt.Errorf("%s is not installed", name)
}

func (p Project) replyDir() string { return filepath.Join(p.BuildDir, ".cmake", "api", "v1", "reply") }

// Configured reports whether CMake has told us what it builds.
func (p Project) Configured() bool {
	index, _ := filepath.Glob(filepath.Join(p.replyDir(), "index-*.json"))
	return p.System != CMake || len(index) > 0
}

// ConfigureSteps returns the command that lets CMake find out how to build the project.
func (p Project) ConfigureSteps() ([][]string, error) {
	if p.System != CMake {
		return nil, errors.New("this project has no CMakeLists.txt")
	}
	bin, err := tool("cmake")
	if err != nil {
		return nil, err
	}
	// Ask for a description of the targets: see cmake-file-api(7).
	query := filepath.Join(p.BuildDir, ".cmake", "api", "v1", "query")
	if err := os.MkdirAll(query, 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(query, "codemodel-v2"), nil, 0o644); err != nil {
		return nil, err
	}
	argv := []string{bin, "-S", p.Dir, "-B", p.BuildDir, "-DCMAKE_EXPORT_COMPILE_COMMANDS=ON"}
	if !exists(filepath.Join(p.BuildDir, "CMakeCache.txt")) && os.Getenv("CMAKE_BUILD_TYPE") == "" {
		argv = append(argv, "-DCMAKE_BUILD_TYPE=Debug")
	}
	return [][]string{argv}, nil
}

// BuildSteps returns the commands that build targets, or what is built by default. Options for make
// are fine too.
func (p Project) BuildSteps(targets ...string) ([][]string, error) {
	if p.System == Make {
		bin, err := tool("make")
		if err != nil {
			return nil, err
		}
		return [][]string{append([]string{bin}, targets...)}, nil
	}
	bin, err := tool("cmake")
	if err != nil {
		return nil, err
	}
	var steps [][]string
	if !p.Configured() {
		if steps, err = p.ConfigureSteps(); err != nil {
			return nil, err
		}
	}
	argv := []string{bin, "--build", p.BuildDir, "--parallel"}
	if cfg := p.config(); cfg != "" {
		argv = append(argv, "--config", cfg)
	}
	if len(targets) > 0 && !slices.Contains(targets, "--target") && !slices.Contains(targets, "-t") {
		idx := 0
		for idx < len(targets) && strings.HasPrefix(targets[idx], "-") {
			f := targets[idx]
			idx++
			// Flags that take a separate argument value consume the next token too.
			if f == "-j" || f == "--parallel" || f == "--config" || f == "--preset" {
				if idx < len(targets) {
					idx++
				}
			}
		}
		if idx < len(targets) {
			argv = append(argv, targets[:idx]...)
			argv = append(argv, "--target")
			argv = append(argv, targets[idx:]...)
			return append(steps, argv), nil
		}
	}
	return append(steps, append(argv, targets...)), nil
}

type codemodel struct {
	Configurations []struct {
		Name    string
		Targets []struct{ JSONFile string }
	}
	Paths struct{ Source, Build string }
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func (p Project) codemodel() (codemodel, error) {
	var m codemodel
	files, _ := filepath.Glob(filepath.Join(p.replyDir(), "index-*.json"))
	if len(files) == 0 {
		return m, errors.New("CMake has not configured this project yet (:cmake)")
	}
	var index struct {
		Objects []struct{ Kind, JSONFile string }
	}
	if err := readJSON(slices.Max(files), &index); err != nil {
		return m, err
	}
	for _, o := range index.Objects {
		if o.Kind == "codemodel" {
			return m, readJSON(filepath.Join(p.replyDir(), o.JSONFile), &m)
		}
	}
	return m, errors.New("CMake did not describe this project's targets")
}

// config returns what to build where CMake's generator builds several configurations.
func (p Project) config() string {
	m, err := p.codemodel()
	if err != nil || len(m.Configurations) < 2 {
		return ""
	}
	return m.Configurations[0].Name
}

// Targets returns what the project can build, by name.
func (p Project) Targets(ctx context.Context) ([]Target, error) {
	var out []Target
	var err error
	if p.System == CMake {
		out, err = p.cmakeTargets()
	} else {
		out, err = p.makeTargets(ctx)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, err
}

func (p Project) cmakeTargets() ([]Target, error) {
	m, err := p.codemodel()
	if err != nil {
		return nil, err
	}
	if len(m.Configurations) == 0 {
		return nil, nil
	}
	var out []Target
	for _, ref := range m.Configurations[0].Targets {
		var t struct {
			Name, Type         string
			Artifacts, Sources []struct{ Path string }
		}
		if err := readJSON(filepath.Join(p.replyDir(), ref.JSONFile), &t); err != nil {
			return nil, err
		}
		target := Target{Name: t.Name, Kind: "library"}
		switch t.Type {
		case "EXECUTABLE":
			target.Kind = "executable"
			if len(t.Artifacts) > 0 {
				target.Artifact = absolute(m.Paths.Build, t.Artifacts[0].Path)
			}
		case "UTILITY":
			target.Kind = "phony"
		}
		for _, s := range t.Sources {
			target.Sources = append(target.Sources, absolute(m.Paths.Source, s.Path))
		}
		out = append(out, target)
	}
	return out, nil
}

// absolute returns the full name of a file that a program calls path when it is in dir. CMake and
// compilers write slashes on Windows too.
func absolute(dir, path string) string {
	path = fs.Native(path)
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(fs.Native(dir), path)
}

var reMakeTarget = regexp.MustCompile(`(?m)^([^#\s:=%.][^:=%\t]*|\.?/[^:=%\t]+)::?( |$)(.*)$`)

// The make of macOS, 3.81, still says commands.
var reMakeRecipe = regexp.MustCompile(`(?m)^#\s+(?:recipe|commands) to execute`)

// makeTargets reads the targets from make's own database.
func (p Project) makeTargets(ctx context.Context) ([]Target, error) {
	bin, err := tool("make")
	if err != nil {
		return nil, err
	}
	out, err := output(ctx, p.Dir, bin, "-pRrq", ":")
	_, files, ok := strings.Cut(out, "\n# Files\n")
	if !ok {
		return nil, fmt.Errorf("make: %w", err)
	}
	files, _, _ = strings.Cut(files, "\n# files hash-table stats")
	var targets []Target
	for _, block := range strings.Split(files, "\n\n") {
		m := reMakeTarget.FindStringSubmatch(block)
		if m == nil || strings.Contains(block, "# Not a target:") {
			continue
		}
		phony := strings.Contains(block, "Phony target")
		if !phony && strings.TrimSpace(m[3]) == "" && !reMakeRecipe.MatchString(block) {
			continue
		}
		t := Target{Name: m[1], Kind: "file"}
		if phony {
			t.Kind = "phony"
		}
		targets = append(targets, t)
	}
	return targets, nil
}

// output runs a program that should be done soon.
func output(ctx context.Context, dir string, argv ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Env = platform.EnvIn(dir, "LC_ALL=C")
	platform.ConfigureProcessGroup(cmd)
	var out, msgs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &msgs
	err := cmd.Run()
	if err != nil && msgs.Len() > 0 {
		err = errors.New(strings.TrimSpace(msgs.String()))
	}
	return strings.ReplaceAll(out.String(), "\r\n", "\n"), err
}

// Builds reports whether the project builds a source file.
func (p Project) Builds(ctx context.Context, file string) bool {
	if IsBuildFile(file) || filepath.Ext(file) == ".h" {
		return true
	}
	if p.System == CMake {
		targets, err := p.cmakeTargets()
		if err != nil {
			return true // not known yet
		}
		return slices.ContainsFunc(targets, func(t Target) bool { return slices.Contains(t.Sources, file) })
	}
	bin, err := tool("make")
	if err != nil {
		return false
	}
	// What would make do if the file had changed?
	rel, err := filepath.Rel(p.Dir, file)
	if err != nil {
		return false
	}
	rel = filepath.ToSlash(rel) // as makefiles name files, on Windows too
	out, _ := output(ctx, p.Dir, bin, "-nk", "-W", rel, "-W", "./"+rel)
	return strings.Contains(out, filepath.Base(file)) || strings.Contains(out, strings.TrimSuffix(filepath.Base(file), ".c")+".o")
}

// Program returns the executable that was built from a source file, or the one named by target.
func (p Project) Program(ctx context.Context, file, target string) (string, error) {
	var programs []string
	if p.System == CMake {
		targets, err := p.cmakeTargets()
		if err != nil {
			return "", err
		}
		for _, t := range targets {
			if t.Artifact == "" {
				continue
			}
			if target == "" && slices.Contains(t.Sources, file) || t.Name == target {
				return t.Artifact, nil
			}
			programs = append(programs, t.Artifact)
		}
	} else {
		programs = executables(p.Dir)
	}
	if target != "" {
		for _, x := range programs {
			if filepath.Base(x) == target || x == absolute(p.Dir, target) {
				return x, nil
			}
		}
		return "", fmt.Errorf("the project builds no program %q", target)
	}
	var from []string
	for _, x := range programs {
		if builtFrom(x, file) {
			from = append(from, x)
		}
	}
	if len(from) == 0 {
		from = programs
	}
	name := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	for _, x := range from {
		if len(from) == 1 || strings.TrimSuffix(filepath.Base(x), ".exe") == name {
			return x, nil
		}
	}
	if len(from) == 0 {
		return "", errors.New("the project builds no program")
	}
	var names []string
	for _, x := range from {
		rel, _ := filepath.Rel(p.Dir, x)
		names = append(names, rel)
	}
	return "", fmt.Errorf("the project builds several programs, choose one with :target (%s)", strings.Join(names, ", "))
}
