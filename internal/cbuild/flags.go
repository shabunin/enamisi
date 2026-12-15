package cbuild

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shabunin/enamisi/internal/fs"
)

// command is how one file is compiled.
type command struct {
	File  string
	Flags []string
}

type database struct {
	modified time.Time
	commands []command
	byFile   map[string]int // index into commands
}

var (
	flagsMu   sync.Mutex
	databases = make(map[string]database) // by path of the compile_commands.json
	made      = make(map[string][]string) // flags that make told us, by file

	// nearby remembers for a moment which databases there are in and below a directory, as a lot of
	// files may ask at once.
	nearby = make(map[string]struct {
		paths []string
		until time.Time
	})
)

// databasesIn returns the compile_commands.json files of a directory and those one level down.
func databasesIn(dir string) []string {
	flagsMu.Lock()
	have, ok := nearby[dir]
	flagsMu.Unlock()
	if ok && time.Now().Before(have.until) {
		return have.paths
	}
	found, _ := filepath.Glob(filepath.Join(dir, "*", "compile_commands.json"))
	have.paths, have.until = append([]string{filepath.Join(dir, "compile_commands.json")}, found...), time.Now().Add(2*time.Second)
	flagsMu.Lock()
	nearby[dir] = have
	flagsMu.Unlock()
	return have.paths
}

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
		for _, path := range databasesIn(dir) {
			db := readDatabase(path)
			if i, ok := db.byFile[file]; ok {
				return db.commands[i].Flags
			}
			all = append(all, db.commands...)
		}
		if flags, ok := nearest(all, file); ok {
			return flags
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			break
		}
	}
	return nil
}

// Listed reports whether clangd finds out by itself how a file is compiled: there is a
// compile_commands.json, where it looks, that has the file. Of a header it guesses.
func Listed(file string) bool {
	for dir := filepath.Dir(file); ; dir = filepath.Dir(dir) {
		for _, p := range []string{filepath.Join(dir, "compile_commands.json"), filepath.Join(dir, "build", "compile_commands.json")} {
			db := readDatabase(p)
			if _, ok := db.byFile[file]; ok || filepath.Ext(file) == ".h" && len(db.commands) > 0 {
				return true
			}
		}
		if dir == filepath.Dir(dir) {
			return false
		}
	}
}

// nearest returns the flags of the source file that is nearest to a header.
func nearest(all []command, file string) ([]string, bool) {
	if filepath.Ext(file) != ".h" {
		return nil, false
	}
	best, length := -1, -1
	for i, c := range all {
		n := 0
		for n < len(c.File) && n < len(file) && c.File[n] == file[n] {
			n++
		}
		if n > length {
			best, length = i, n
		}
	}
	if best < 0 {
		return nil, false
	}
	return all[best].Flags, true
}

func readDatabase(path string) database {
	st, err := os.Stat(path)
	if err != nil {
		return database{}
	}
	flagsMu.Lock()
	defer flagsMu.Unlock()
	if db, ok := databases[path]; ok && db.modified.Equal(st.ModTime()) {
		return db
	}
	var entries []struct {
		Directory, File, Command string
		Arguments                []string
	}
	db := database{modified: st.ModTime(), byFile: make(map[string]int)}
	if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &entries) == nil {
		for _, e := range entries {
			args := e.Arguments
			if len(args) == 0 {
				args = SplitWords(e.Command)
			}
			db.byFile[absolute(e.Directory, e.File)] = len(db.commands)
			db.commands = append(db.commands, command{absolute(e.Directory, e.File), meaningful(args, e.Directory)})
		}
	}
	databases[path] = db
	return db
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

// SplitWords splits a command line as the shell does, but expands nothing. On Windows a backslash is
// a part of a name, as the programs there read it, unless a double quote comes after it.
func SplitWords(s string) []string { return splitWords(s, runtime.GOOS == "windows") }

func splitWords(s string, windows bool) []string {
	var out []string
	var word strings.Builder
	in := false
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote == '\'' && c != '\'':
			word.WriteByte(c)
		case windows && c == '\\':
			n := 1
			for i+n < len(s) && s[i+n] == '\\' {
				n++
			}
			i, in = i+n-1, true
			if i+1 == len(s) || s[i+1] != '"' {
				word.WriteString(strings.Repeat(`\`, n))
				break
			}
			word.WriteString(strings.Repeat(`\`, n/2))
			if n%2 == 1 {
				i++
				word.WriteByte('"')
			}
		case quote == '"' && c == '\\' && i+1 < len(s):
			switch next := s[i+1]; next {
			case '"', '\\', '$', '`', '\n':
				i++
				word.WriteByte(next)
			default:
				word.WriteByte(c)
			}
		case quote == '"' && c != '"':
			word.WriteByte(c)
		case c == quote && quote != 0:
			quote = 0
		case c == '\\' && i+1 < len(s):
			i++
			word.WriteByte(s[i])
			in = true
		case c == '\'' || c == '"':
			quote, in = c, true
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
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
	reCompiler = regexp.MustCompile(`(^|[-/\\])(cc|gcc|clang|c99|c11|tcc)(-[0-9.]+)?(\.exe)?$`)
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
			argv = append(argv, "-W", filepath.ToSlash(rel))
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
			stack = append(stack, fs.Native(m[1]))
			continue
		}
		if strings.Contains(ln, ": Leaving directory '") && len(stack) > 1 {
			stack = stack[:len(stack)-1]
			continue
		}
		at := stack[len(stack)-1]
		for _, seg := range splitShellCommands(ln) {
			part := SplitWords(seg)
			if len(part) == 0 {
				continue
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

// splitShellCommands splits a shell line on unquoted, unescaped `;` or `&&`.
func splitShellCommands(s string) []string {
	var out []string
	start := 0
	quote := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote == '\'':
			if c == '\'' {
				quote = 0
			}
		case quote == '"':
			if c == '\\' && i+1 < len(s) {
				i++
			} else if c == '"' {
				quote = 0
			}
		case c == '\\' && i+1 < len(s):
			i++
		case c == '\'' || c == '"':
			quote = c
		case c == ';':
			out = append(out, s[start:i])
			start = i + 1
		case c == '&' && i+1 < len(s) && s[i+1] == '&':
			out = append(out, s[start:i])
			i++
			start = i + 1
		}
	}
	if start <= len(s) {
		out = append(out, s[start:])
	}
	return out
}
