package analysis

import (
	"go/parser"
	"go/token"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"

	"github.com/shabunin/enamisi/internal/fs"
)

// A file or a folder that is given another place is named by its old one in other files: in
// an #include of C, in an import of Python, and in Go in the import of a package whose folder
// was moved. What is here finds those lines and says what they are to be, for the place the
// thing has now. It reads lines, and asks no compiler: what it would change is shown before
// anything is changed.

// Move is a file, or a folder with all that is in it, that has another place now.
type Move struct{ From, To string }

// MovedLine is a line that names what was moved by the place it had.
type MovedLine struct {
	File     string // as the file is named now
	Line     int    // from 1
	Was, Now string
}

// MovedNames is what a move leaves to be rewritten.
type MovedNames struct {
	Files map[string]string // the files with such lines, as they are to be
	Base  map[string]string // and as they were read: one that changed since is left alone
	Lines []MovedLine
	Left  []string // file:line of what names the old place too, and is not rewritten
}

// maxMovedText is the largest file that is looked through.
const maxMovedText = 4 << 20

// NamesOfMoved looks through the files of a project, as they are named after a move, for
// lines that name what was moved by the place it had. moved are the files that were moved,
// those of a folder each by itself, and dirs the folders. text gives the text of a file that
// is open.
func NamesOfMoved(fsys fs.FileSystem, root string, files []string, moved, dirs []Move, text func(fp string) (string, bool)) MovedNames {
	m := &moves{
		fsys: fsys, root: root, dirs: dirs,
		to: map[string]string{}, from: map[string]string{}, words: map[string]bool{},
		out: MovedNames{Files: map[string]string{}, Base: map[string]string{}},
	}
	goMoved := false
	for _, mv := range moved {
		m.to[mv.From], m.from[mv.To] = mv.To, mv.From
		m.words[path.Base(filepath.ToSlash(mv.From))] = true
		m.words[strings.TrimSuffix(filepath.Base(mv.From), ".py")] = true
		goMoved = goMoved || strings.HasSuffix(mv.To, ".go")
	}
	for _, d := range dirs {
		m.words[filepath.Base(d.From)] = true
	}
	for _, r := range []string{filepath.Join(root, "src"), root} {
		if fsys.IsDir(r) {
			m.pyRoots = append(m.pyRoots, r)
		}
	}
	if goMoved {
		m.goPackages()
	}
	for _, fp := range files {
		ext := strings.ToLower(filepath.Ext(fp))
		isC := DetectLang(fp) == LangC || cxxExts[ext]
		if !isC && ext != ".py" && (ext != ".go" || len(m.goPkgs) == 0) {
			continue
		}
		src, ok := text(fp)
		if !ok {
			raw, err := fsys.ReadFile(fp)
			if err != nil {
				continue
			}
			src = raw
		}
		if len(src) > maxMovedText {
			continue
		}
		lines := strings.Split(src, "\n")
		before := len(m.out.Lines)
		switch {
		case isC:
			m.cFile(fp, lines)
		case ext == ".py":
			m.pyFile(fp, lines)
		default:
			m.goFile(fp, src, lines)
		}
		if len(m.out.Lines) > before {
			m.out.Files[fp], m.out.Base[fp] = strings.Join(lines, "\n"), src
		}
	}
	sort.SliceStable(m.out.Lines, func(i, j int) bool {
		a, b := m.out.Lines[i], m.out.Lines[j]
		return a.File < b.File || a.File == b.File && a.Line < b.Line
	})
	sort.Strings(m.out.Left)
	return m.out
}

var cxxExts = map[string]bool{".cc": true, ".cpp": true, ".cxx": true, ".hh": true, ".hpp": true, ".hxx": true, ".inc": true}

type moves struct {
	fsys     fs.FileSystem
	root     string
	to, from map[string]string // of the files: the new place by the old, and the old by the new
	dirs     []Move
	words    map[string]bool // the names that the moved files and folders had, without .py
	pyRoots  []string        // where the modules of Python are looked for from
	goPkgs   [][2]string     // the import paths of the packages that were moved, old and new
	out      MovedNames
}

// was returns the place that a file had before the move.
func (m *moves) was(fp string) string {
	if old, ok := m.from[fp]; ok {
		return old
	}
	return fp
}

// now returns the place that a file or a folder has after the move.
func (m *moves) now(p string) string {
	if to, ok := m.to[p]; ok {
		return to
	}
	for _, d := range m.dirs {
		if p == d.From {
			return d.To
		}
		if rest, ok := strings.CutPrefix(p, d.From+string(filepath.Separator)); ok {
			return filepath.Join(d.To, rest)
		}
	}
	return p
}

// wasFile tells whether there was a file at a place before the move.
func (m *moves) wasFile(p string) bool {
	if _, ok := m.to[p]; ok {
		return true
	}
	if _, ok := m.from[p]; ok {
		return false
	}
	return m.fsys.Exists(p) && !m.fsys.IsDir(p)
}

// wasDir tells whether there was a folder at a place before the move.
func (m *moves) wasDir(p string) bool {
	sep := string(filepath.Separator)
	for _, d := range m.dirs {
		if p == d.From || strings.HasPrefix(p, d.From+sep) {
			return true
		}
		if p == d.To || strings.HasPrefix(p, d.To+sep) {
			return false
		}
	}
	return m.fsys.IsDir(p)
}

// rewrite puts another text in the place of a line, and remembers both.
func (m *moves) rewrite(fp string, lines []string, i int, now string) {
	if now == lines[i] {
		return
	}
	m.out.Lines = append(m.out.Lines, MovedLine{
		File: fp, Line: i + 1,
		Was: strings.TrimSpace(lines[i]), Now: strings.TrimSpace(strings.NewReplacer("\r", "", "\n", " ⏎ ").Replace(now)),
	})
	lines[i] = now
}

func (m *moves) leave(fp string, i int) {
	m.out.Left = append(m.out.Left, filepath.Base(fp)+":"+strconv.Itoa(i+1))
}

// --- C ---

var reCIncludeAt = regexp.MustCompile(`^(\s*#\s*(?:include|include_next|import)\s*)(["<])([^">]+)[">]`)

// cSearchDirs returns the folders in which the headers of a file are looked for, after its own.
func cSearchDirs(file string) []string {
	flags := CIncludeFlags(file)
	dirs := []string{}
	for i, f := range flags {
		for _, opt := range []string{"-I", "-iquote", "-isystem"} {
			if f == opt && i+1 < len(flags) {
				dirs = append(dirs, flags[i+1])
			} else if rest, ok := strings.CutPrefix(f, opt); ok && rest != "" {
				dirs = append(dirs, rest)
			}
		}
	}
	return dirs
}

func (m *moves) cFile(fp string, lines []string) {
	old := m.was(fp)
	var dirs []string
	for i, ln := range lines {
		if t := strings.TrimLeft(ln, " \t"); t == "" || t[0] != '#' {
			continue
		}
		at := reCIncludeAt.FindStringSubmatchIndex(ln)
		if at == nil {
			continue
		}
		name, quoted := ln[at[6]:at[7]], ln[at[4]:at[5]] == `"`
		// Only what may have moved is looked for on the disk: a header with the name of
		// something that was moved, or any header of a file that was moved itself.
		if old == fp && !m.words[path.Base(name)] {
			continue
		}
		if dirs == nil {
			dirs = cSearchDirs(fp)
		}
		spelled, quote, ok := m.cInclude(fp, old, name, quoted, dirs)
		if !ok {
			continue
		}
		open, shut := "<", ">"
		if quote {
			open, shut = `"`, `"`
		}
		m.rewrite(fp, lines, i, ln[:at[4]]+open+spelled+shut+ln[at[1]:])
	}
}

// cInclude returns how a header is to be named in a file, if not as it is: the header that
// the name meant before the move is looked for as the compiler does.
func (m *moves) cInclude(fp, old, name string, quoted bool, dirs []string) (spelled string, quote, changed bool) {
	own, here := filepath.Dir(old), filepath.Dir(fp)
	var search []string
	if quoted {
		search = append(search, own)
	}
	for _, d := range dirs {
		if !quoted || d != here && d != own { // for "..." its own folder is already first in search
			search = append(search, d)
		}
	}
	for i, d := range search {
		target := filepath.Join(d, filepath.FromSlash(name))
		if !m.wasFile(target) {
			continue
		}
		moved := m.now(target)
		if moved == target && own == here {
			return "", false, false // neither of the two has moved
		}
		quote = quoted
		rel, err := filepath.Rel(d, moved)
		if (quoted && i == 0) || err != nil || strings.HasPrefix(rel, "..") {
			// Found beside the file, or no more in the folder it was found in: from the file.
			if rel, err = filepath.Rel(here, moved); err != nil {
				return "", false, false
			}
			quote = true
		}
		spelled = filepath.ToSlash(rel)
		return spelled, quote, spelled != path.Clean(name) || quote != quoted
	}
	return "", false, false
}

// --- Python ---

var (
	rePyFromAt   = regexp.MustCompile(`^(\s*)from\s+(\.*)\s*([A-Za-z_][\w.]*)?\s+import\s+(.*?)\s*(#.*)?\r?$`)
	rePyImportAt = regexp.MustCompile(`^(\s*)import\s+(.*?)\s*(#.*)?\r?$`)
	rePyWord     = regexp.MustCompile(`^[A-Za-z_]\w*$`)
)

// pyTarget is a module or a package that an import names, as a file without .py or a folder.
type pyTarget struct {
	path string
	dir  bool
	root string // where its name starts, if it was named from there
}

// pyAbs finds the module or the package that has a name, before the move.
func (m *moves) pyAbs(dotted string) (pyTarget, bool) {
	rel := filepath.FromSlash(strings.ReplaceAll(dotted, ".", "/"))
	for _, r := range m.pyRoots {
		p := filepath.Join(r, rel)
		if m.wasFile(p + ".py") {
			return pyTarget{path: p, root: r}, true
		}
		if m.wasDir(p) {
			return pyTarget{path: p, dir: true, root: r}, true
		}
	}
	return pyTarget{}, false
}

// pyBelow finds a module or a package of a package, by its name.
func (m *moves) pyBelow(t pyTarget, name string) (pyTarget, bool) {
	if !t.dir || !rePyWord.MatchString(name) {
		return pyTarget{}, false
	}
	p := filepath.Join(t.path, name)
	if m.wasFile(p + ".py") {
		return pyTarget{path: p, root: t.root}, true
	}
	if m.wasDir(p) {
		return pyTarget{path: p, dir: true, root: t.root}, true
	}
	return pyTarget{}, false
}

// pyNow returns where a module or a package is after the move.
func (m *moves) pyNow(t pyTarget) pyTarget {
	if t.dir {
		t.path = m.now(t.path)
	} else {
		t.path = strings.TrimSuffix(m.now(t.path+".py"), ".py")
	}
	return t
}

// pyName returns the name of a module or a package from where names start.
func (m *moves) pyName(t pyTarget) (string, bool) {
	roots := m.pyRoots
	if t.root != "" {
		roots = append([]string{t.root}, roots...)
	}
	for _, r := range roots {
		rel, err := filepath.Rel(r, t.path)
		if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
			continue
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if !t.dir && parts[len(parts)-1] == "__init__" {
			parts = parts[:len(parts)-1]
		}
		ok := len(parts) > 0
		for _, p := range parts {
			ok = ok && rePyWord.MatchString(p)
		}
		if ok {
			return strings.Join(parts, "."), true
		}
	}
	return "", false
}

// pyRelative returns the name of a module or a package from the folder of a file: dots, and
// what follows them. There is none if the two are not in one package: the dots do not go as
// far up as where names start.
func (m *moves) pyRelative(from string, t pyTarget) (string, bool) {
	rel, err := filepath.Rel(from, t.path)
	if err != nil {
		return "", false
	}
	dots, parts, top := ".", strings.Split(filepath.ToSlash(rel), "/"), from
	for len(parts) > 0 && parts[0] == ".." {
		dots, parts, top = dots+".", parts[1:], filepath.Dir(top)
	}
	inPackage := false
	for _, r := range m.pyRoots {
		if top == r {
			return "", false
		}
		inPackage = inPackage || strings.HasPrefix(top, r+string(filepath.Separator))
	}
	if !inPackage {
		return "", false
	}
	if len(parts) == 1 && parts[0] == "." {
		parts = nil
	}
	if !t.dir && len(parts) > 0 && parts[len(parts)-1] == "__init__" {
		parts = parts[:len(parts)-1]
	}
	for _, p := range parts {
		if !rePyWord.MatchString(p) {
			return "", false
		}
	}
	return dots + strings.Join(parts, "."), true
}

// pyMay tells whether a name, or one of the names that follow it, may be of what was moved.
func (m *moves) pyMay(dotted string, names ...string) bool {
	for part := range strings.SplitSeq(dotted, ".") {
		if m.words[part] {
			return true
		}
	}
	for _, n := range names {
		if m.words[n] {
			return true
		}
	}
	return false
}

type pyImported struct{ name, alias string }

// pyMostNameLines is how many lines the names of one import are read on.
const pyMostNameLines = 200

// pyNames reads what follows `import` in a statement that is whole on its line.
func pyNames(list string) (names []pyImported, whole bool) {
	list = strings.TrimSpace(list)
	if strings.HasPrefix(list, "(") {
		if !strings.HasSuffix(list, ")") {
			return nil, false
		}
		list = list[1 : len(list)-1]
	}
	if strings.HasSuffix(list, "\\") || strings.ContainsAny(list, "()") {
		return nil, false
	}
	for item := range strings.SplitSeq(list, ",") {
		f := strings.Fields(item)
		switch {
		case len(f) == 0:
			continue // a comma at the end
		case len(f) == 1:
			names = append(names, pyImported{name: f[0]})
		case len(f) == 3 && f[1] == "as":
			names = append(names, pyImported{f[0], f[2]})
		default:
			return nil, false
		}
	}
	return names, len(names) > 0
}

func (i pyImported) String() string {
	if i.alias != "" {
		return i.name + " as " + i.alias
	}
	return i.name
}

func (m *moves) pyFile(fp string, lines []string) {
	old := m.was(fp)
	// What is imported by its whole name, with no other name for it, is written with that
	// name where it is used.
	type renamed struct{ was, now string }
	var inText []renamed
	rewritten := map[int]bool{}
	for i, ln := range lines {
		t := strings.TrimLeft(ln, " \t")
		switch {
		case strings.HasPrefix(t, "from"):
			if at := rePyFromAt.FindStringSubmatchIndex(ln); at != nil {
				if now, ok := m.pyFrom(fp, old, lines, at, i); ok {
					m.rewrite(fp, lines, i, now)
					rewritten[i] = true
				}
			}
		case strings.HasPrefix(t, "import"):
			sub := rePyImportAt.FindStringSubmatch(ln)
			if sub == nil {
				continue
			}
			items, whole := pyNames(sub[2])
			if !whole {
				continue
			}
			changed := false
			for k, it := range items {
				if !m.pyMay(it.name) {
					continue
				}
				target, ok := m.pyAbs(it.name)
				if !ok {
					continue
				}
				moved := m.pyNow(target)
				if moved.path == target.path {
					continue
				}
				name, ok := m.pyName(moved)
				if !ok {
					m.leave(fp, i)
					continue
				}
				if it.alias == "" {
					inText = append(inText, renamed{it.name, name})
				}
				items[k].name, changed = name, true
			}
			if changed {
				parts := make([]string, len(items))
				for k, it := range items {
					parts[k] = it.String()
				}
				now := sub[1] + "import " + strings.Join(parts, ", ")
				if sub[3] != "" {
					now += "  " + sub[3]
				}
				m.rewrite(fp, lines, i, now+carriage(ln))
				rewritten[i] = true
			}
		}
	}
	for _, r := range inText {
		re := regexp.MustCompile(`(^|[^\w.])` + regexp.QuoteMeta(r.was) + `($|[^\w])`)
		for i, ln := range lines {
			if rewritten[i] || !strings.Contains(ln, r.was) {
				continue
			}
			if t := strings.TrimLeft(ln, " \t"); strings.HasPrefix(t, "#") {
				continue
			}
			var out strings.Builder
			pos := 0
			for pos < len(ln) {
				loc := re.FindStringSubmatchIndex(ln[pos:])
				if loc == nil {
					out.WriteString(ln[pos:])
					break
				}
				// Advance past the matched name itself so shared delimiters (e.g. foo+foo)
				// are still seen on the next step without re-matching r.now (e.g. foo -> foo.bar).
				wasStart, wasEnd := pos+loc[3], pos+loc[4]
				out.WriteString(ln[pos:wasStart])
				out.WriteString(r.now)
				pos = wasEnd
			}
			m.rewrite(fp, lines, i, out.String())
		}
	}
}

func carriage(ln string) string {
	if strings.HasSuffix(ln, "\r") {
		return "\r"
	}
	return ""
}

// pyFrom returns what a `from … import …` line is to be, if not what it is. at is where the
// parts of the line are.
func (m *moves) pyFrom(fp, old string, lines []string, at []int, i int) (string, bool) {
	ln := lines[i]
	part := func(k int) string {
		if at[2*k] < 0 {
			return ""
		}
		return ln[at[2*k]:at[2*k+1]]
	}
	indent, dots, module, list, comment := part(1), part(2), part(3), part(4), part(5)
	names, whole := pyNames(list)
	if !whole && strings.HasPrefix(list, "(") {
		// The names go on in the lines below: they are read, to know what is named, and
		// the statement is not taken apart.
		for k := i + 1; k < len(lines) && k < i+pyMostNameLines; k++ {
			more, _, _ := strings.Cut(lines[k], "#")
			list += " " + strings.TrimSpace(more)
			if strings.Contains(more, ")") {
				names, _ = pyNames(list)
				break
			}
		}
	}
	relative := dots != ""
	var plain []string
	for _, n := range names {
		plain = append(plain, n.name)
	}
	if old == fp && !m.pyMay(module, plain...) {
		return "", false
	}
	var target pyTarget
	if relative {
		dir := filepath.Dir(old)
		for range len(dots) - 1 {
			dir = filepath.Dir(dir)
		}
		target = pyTarget{path: dir, dir: true}
		if module != "" {
			p := filepath.Join(dir, filepath.FromSlash(strings.ReplaceAll(module, ".", "/")))
			switch {
			case m.wasFile(p + ".py"):
				target = pyTarget{path: p}
			case m.wasDir(p):
				target = pyTarget{path: p, dir: true}
			default:
				return "", false
			}
		}
	} else {
		var ok bool
		if target, ok = m.pyAbs(module); !ok {
			return "", false
		}
	}
	spell := func(t pyTarget) (string, bool) {
		if relative {
			if s, ok := m.pyRelative(filepath.Dir(fp), t); ok {
				return s, true
			}
		}
		return m.pyName(t)
	}
	moved := m.pyNow(target)
	// The names that are modules of their own, and are no more where the rest is.
	var stay, gone []pyImported
	var goneTo []pyTarget
	for _, n := range names {
		if sub, ok := m.pyBelow(target, n.name); ok {
			to := m.pyNow(sub)
			if filepath.Dir(to.path) != moved.path || filepath.Base(to.path) != n.name {
				gone, goneTo = append(gone, n), append(goneTo, to)
				continue
			}
		}
		stay = append(stay, n)
	}
	was := dots + module
	if len(gone) == 0 {
		if target.dir && moved.path == target.path && !m.wasFile(filepath.Join(target.path, "__init__.py")) {
			below := false
			for _, n := range names {
				_, ok := m.pyBelow(target, n.name)
				below = below || ok
			}
			if !below {
				return "", false // the names were of nothing there: the line is left as broken as it was
			}
		}
		now, ok := spell(moved)
		if !ok {
			if moved.path != target.path {
				m.leave(fp, i)
			}
			return "", false
		}
		if now == was {
			return "", false
		}
		end := at[5]
		if at[7] >= 0 {
			end = at[7]
		}
		return ln[:at[4]] + now + ln[end:], true // the names as they are, on however many lines
	}
	if !whole {
		m.leave(fp, i)
		return "", false
	}
	var out []string
	if len(stay) > 0 {
		now, ok := spell(moved)
		if !ok {
			m.leave(fp, i)
			return "", false
		}
		parts := make([]string, len(stay))
		for k, n := range stay {
			parts[k] = n.String()
		}
		out = append(out, indent+"from "+now+" import "+strings.Join(parts, ", "))
	}
	for k, n := range gone {
		// The text below the imports goes on calling it what it was called.
		name, called := filepath.Base(goneTo[k].path), n.alias
		if called == "" && name != n.name {
			called = n.name
		}
		if called == name {
			called = "" // it has that name again
		}
		parent := pyTarget{path: filepath.Dir(goneTo[k].path), dir: true, root: goneTo[k].root}
		if now, ok := spell(parent); ok {
			out = append(out, indent+"from "+now+" import "+pyImported{name, called}.String())
		} else if whole, ok := m.pyName(goneTo[k]); ok && whole == name {
			out = append(out, indent+"import "+pyImported{name, called}.String()) // of no package now
		} else {
			m.leave(fp, i)
			return "", false
		}
	}
	if comment != "" {
		out[0] += "  " + comment
	}
	cr := carriage(ln)
	return strings.Join(out, cr+"\n") + cr, true
}

// --- Go ---

// goPackages finds the import paths of the folders that were moved, before and after.
func (m *moves) goPackages() {
	for _, d := range m.dirs {
		modRoot, modPath := m.goModule(d.To)
		if modRoot == "" || !strings.HasPrefix(d.From, modRoot+string(filepath.Separator)) {
			continue // of another module, or of none
		}
		was, _ := filepath.Rel(modRoot, d.From)
		now, _ := filepath.Rel(modRoot, d.To)
		m.goPkgs = append(m.goPkgs, [2]string{modPath + "/" + filepath.ToSlash(was), modPath + "/" + filepath.ToSlash(now)})
	}
}

// goModule finds the module that a folder is of, above it, and its path.
func (m *moves) goModule(dir string) (root, modPath string) {
	for dir = filepath.Dir(dir); ; dir = filepath.Dir(dir) {
		if raw, err := m.fsys.ReadFile(filepath.Join(dir, "go.mod")); err == nil {
			return dir, modfile.ModulePath([]byte(raw))
		}
		if dir == m.root || dir == filepath.Dir(dir) || !strings.HasPrefix(dir, m.root) {
			return "", ""
		}
	}
}

func (m *moves) goFile(fp, src string, lines []string) {
	may := false
	for _, p := range m.goPkgs {
		may = may || strings.Contains(src, p[0])
	}
	if !may {
		return
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, fp, src, parser.ImportsOnly)
	if f == nil || err != nil && len(f.Imports) == 0 {
		return
	}
	for _, imp := range f.Imports {
		was, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		for _, p := range m.goPkgs {
			now := ""
			if was == p[0] {
				now = p[1]
			} else if rest, ok := strings.CutPrefix(was, p[0]+"/"); ok {
				now = p[1] + "/" + rest
			} else {
				continue
			}
			if i := fset.Position(imp.Path.Pos()).Line - 1; i >= 0 && i < len(lines) {
				m.rewrite(fp, lines, i, strings.Replace(lines[i], imp.Path.Value, strconv.Quote(now), 1))
			}
			break
		}
	}
}
