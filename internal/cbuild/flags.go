package cbuild

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// command is how one file is compiled.
type command struct {
	File  string
	Flags []string
}

type database struct {
	modified time.Time
	commands []command
}

var (
	flagsMu   sync.Mutex
	databases = make(map[string]database) // by path of the compile_commands.json
	made      = make(map[string][]string) // flags that make told us, by file
)

// Databases returns the compile_commands.json files that a directory has.
func Databases(dir string) []string {
	var out []string
	for _, pattern := range []string{"", "*", filepath.Join("*", "*")} {
		m, _ := filepath.Glob(filepath.Join(dir, pattern, "compile_commands.json"))
		out = append(out, m...)
	}
	return out
}

// Flags returns the options with which the project's build compiles a C file, as far as they matter
// for the meaning of the file.
func Flags(file string) []string {
	flagsMu.Lock()
	flags := made[file]
	flagsMu.Unlock()
	if flags != nil {
		return flags
	}
	home, _ := os.UserHomeDir()
	for dir := filepath.Dir(file); dir != home && dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		var all []command
		// Not two levels down here, as that may be a lot of files for each directory.
		found, _ := filepath.Glob(filepath.Join(dir, "*", "compile_commands.json"))
		for _, path := range append([]string{filepath.Join(dir, "compile_commands.json")}, found...) {
			all = append(all, readDatabase(path)...)
		}
		if flags, ok := choose(all, file); ok {
			return flags
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			break
		}
	}
	return nil
}

// choose returns the flags for a file, or for a header those of the source file that is nearest.
func choose(all []command, file string) ([]string, bool) {
	best, length := -1, -1
	for i, c := range all {
		if c.File == file {
			return c.Flags, true
		}
		n := 0
		for n < len(c.File) && n < len(file) && c.File[n] == file[n] {
			n++
		}
		if n > length {
			best, length = i, n
		}
	}
	if best < 0 || filepath.Ext(file) != ".h" {
		return nil, false
	}
	return all[best].Flags, true
}

func readDatabase(path string) []command {
	st, err := os.Stat(path)
	if err != nil {
		return nil
	}
	flagsMu.Lock()
	defer flagsMu.Unlock()
	if db, ok := databases[path]; ok && db.modified.Equal(st.ModTime()) {
		return db.commands
	}
	var entries []struct {
		Directory, File, Command string
		Arguments                []string
	}
	db := database{modified: st.ModTime()}
	if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &entries) == nil {
		for _, e := range entries {
			args := e.Arguments
			if len(args) == 0 {
				args = SplitWords(e.Command)
			}
			db.commands = append(db.commands, command{absolute(e.Directory, e.File), meaningful(args, e.Directory)})
		}
	}
	databases[path] = db
	return db.commands
}

// meaningful keeps the options that say what a source file means. Others could even run programs.
func meaningful(args []string, dir string) []string {
	out := []string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if slices.Contains([]string{"-I", "-isystem", "-iquote", "-idirafter", "-D", "-U", "-include"}, a) {
			if i++; i < len(args) {
				v := args[i]
				if a != "-D" && a != "-U" {
					v = absolute(dir, v)
				}
				out = append(out, a, v)
			}
			continue
		}
		switch {
		case strings.HasPrefix(a, "-I"):
			out = append(out, "-I", absolute(dir, a[2:]))
		case strings.HasPrefix(a, "-D"), strings.HasPrefix(a, "-U"), strings.HasPrefix(a, "-std="), a == "-pthread", a == "-ansi",
			strings.HasPrefix(a, "-W") && !strings.Contains(a, ","):
			out = append(out, a)
		}
	}
	return out
}

// SplitWords splits a command line as the shell does, but expands nothing.
func SplitWords(s string) []string {
	var out []string
	var word strings.Builder
	in := false
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote == '\'' && c != '\'', quote == '"' && c != '"' && c != '\\':
			word.WriteByte(c)
		case c == quote && quote != 0:
			quote = 0
		case c == '\\' && i+1 < len(s):
			i++
			word.WriteByte(s[i])
			in = true
		case c == '\'' || c == '"':
			quote, in = c, true
		case c == ' ' || c == '\t' || c == '\n':
			if in {
				out = append(out, word.String())
				word.Reset()
				in = false
			}
		default:
			word.WriteByte(c)
			in = true
		}
	}
	if in {
		out = append(out, word.String())
	}
	return out
}

var (
	reCompiler = regexp.MustCompile(`(^|[-/])(cc|gcc|clang|c99|c11|tcc)(-[0-9.]+)?$`)
	reEnter    = regexp.MustCompile(`^.*\[?\d*\]?: Entering directory '(.*)'$`)
)

// LearnFlags asks make how it compiles files, for Flags. It runs the makefile, so it is for projects
// that the user has built.
func (p Project) LearnFlags(ctx context.Context, files []string) {
	bin, err := tool("make")
	if err != nil || p.System != Make {
		return
	}
	argv := []string{bin, "-nkw"}
	for _, f := range files {
		if rel, err := filepath.Rel(p.Dir, f); err == nil && filepath.Ext(f) == ".c" {
			argv = append(argv, "-W", rel)
		}
	}
	out, _ := output(ctx, p.Dir, argv...)
	found := commandsIn(out, p.Dir)
	flagsMu.Lock()
	defer flagsMu.Unlock()
	for _, c := range found {
		made[c.File] = c.Flags
	}
}

// commandsIn finds the compiler commands in what make prints.
func commandsIn(out, dir string) []command {
	var found []command
	stack := []string{dir}
	for _, ln := range strings.Split(strings.ReplaceAll(out, "\\\n", " "), "\n") {
		if m := reEnter.FindStringSubmatch(ln); m != nil {
			stack = append(stack, m[1])
			continue
		}
		if strings.Contains(ln, ": Leaving directory '") && len(stack) > 1 {
			stack = stack[:len(stack)-1]
			continue
		}
		at := stack[len(stack)-1]
		words := SplitWords(strings.NewReplacer(";", " ; ", "&&", " ; ").Replace(ln))
		for len(words) > 0 {
			var part []string
			if i := slices.Index(words, ";"); i >= 0 {
				part, words = words[:i], words[i+1:]
			} else {
				part, words = words, nil
			}
			if len(part) == 2 && part[0] == "cd" {
				at = absolute(at, part[1])
				continue
			}
			cc := slices.IndexFunc(part, func(w string) bool { return reCompiler.MatchString(w) })
			if cc < 0 {
				continue
			}
			for _, w := range part[cc+1:] {
				if strings.HasSuffix(w, ".c") {
					found = append(found, command{absolute(at, w), meaningful(part[cc+1:], at)})
				}
			}
		}
	}
	return found
}
