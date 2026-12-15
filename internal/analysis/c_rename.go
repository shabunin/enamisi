package analysis

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	iofs "io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/platform"
)

// RenameC renames the C name at line/col (0-based, byte column) of filePath wherever it refers to
// the same thing. If there is a C compiler, the files must compile to the same code afterwards,
// or the rename is refused.
func RenameC(fsys fs.FileSystem, projectRoot string, files []string, overrides map[string]string, filePath string, line, col int, oldName, newName string) (RenameResult, error) {
	var none RenameResult
	if !reCName.MatchString(newName) || isCKeyword(newName) {
		return none, fmt.Errorf("%q is not a valid C name", newName)
	}
	sources := make(map[string]string)
	for _, fp := range append([]string{filePath}, files...) {
		if lang := DetectLang(fp); lang != LangC {
			continue
		}
		src, open := overrides[fp]
		if !open {
			var err error
			if src, err = fsys.ReadFile(fp); err != nil {
				continue
			}
		}
		sources[fp] = src
	}
	p := parseCProject(sources)
	r := &cRenamer{project: p, root: projectRoot, file: p.files[filePath], old: oldName, new: newName, edits: make(map[string]map[int]bool)}
	if r.file == nil {
		return none, errors.New("this is not a C file")
	}
	for fp, f := range p.files {
		if f.macros[newName] {
			return none, fmt.Errorf("%s is a macro in %s", newName, r.rel(fp))
		}
	}
	use, err := r.at(line, col)
	if err != nil {
		return none, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	check := newCChecker(ctx, r, sources)
	defer check.close()
	switch use.space {
	case cMember:
		err = r.member(use, check)
	case cLabel:
		err = r.local(use, use.scope)
	default:
		if scope := r.file.where(use); scope != r.file.root {
			err = r.local(use, scope)
		} else {
			err = r.global(use)
		}
	}
	if err != nil {
		return none, err
	}
	res := RenameResult{Files: r.apply()}
	for fp, offs := range r.edits {
		res.Count += len(offs)
		if err := r.sameMeaning(fp, res.Files[fp]); err != nil {
			return none, err
		}
	}
	if err := check.sameCode(res.Files); err != nil {
		return none, err
	}
	if r.extern {
		re := regexp.MustCompile(`\b` + regexp.QuoteMeta(oldName) + `\b`)
		for _, fp := range files {
			if DetectLang(fp) != LangASM {
				continue
			}
			src, _ := fsys.ReadFile(fp)
			for i, ln := range strings.Split(src, "\n") {
				if re.MatchString(ln) {
					res.Left = append(res.Left, fmt.Sprintf("%s:%d", r.rel(fp), i+1))
				}
			}
		}
	}
	return res, nil
}

var reCName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type cRenamer struct {
	project  cProject
	root     string
	file     *cFile // with the cursor
	old, new string
	edits    map[string]map[int]bool // offsets by file
	extern   bool                    // other languages may use the name
}

func (r *cRenamer) rel(fp string) string { return fs.Rel(r.root, fp) }

func (r *cRenamer) edit(f *cFile, u cUse) {
	if r.edits[f.path] == nil {
		r.edits[f.path] = make(map[int]bool)
	}
	r.edits[f.path][u.off] = true
}

// at returns the use at a place, or else the declaration in the file.
func (r *cRenamer) at(line, col int) (cUse, error) {
	off := col
	for i, ln := range strings.SplitAfter(r.file.src, "\n") {
		if i == line {
			break
		}
		off += len(ln)
	}
	for _, u := range r.file.uses {
		if u.text == r.old && u.off <= off && off <= u.off+len(u.text) {
			return u, nil
		}
	}
	for _, u := range r.file.uses {
		if u.text == r.old && u.space == cOrdinary && u.decl && u.scope == r.file.root {
			return u, nil
		}
	}
	return cUse{}, fmt.Errorf("put the cursor on %s", r.old)
}

// apply returns the files with the edits made.
func (r *cRenamer) apply() map[string]string {
	out := make(map[string]string)
	for fp, offs := range r.edits {
		src := r.project.files[fp].src
		var sorted []int
		for off := range offs {
			sorted = append(sorted, off)
		}
		sort.Ints(sorted)
		var b strings.Builder
		last := 0
		for _, off := range sorted {
			b.WriteString(src[last:off])
			b.WriteString(r.new)
			last = off + len(r.old)
		}
		b.WriteString(src[last:])
		out[fp] = b.String()
	}
	return out
}

// local renames something in one function or block.
func (r *cRenamer) local(target cUse, scope *cScope) error {
	if target.space <= cTag {
		if d, ok := scope.decls[target.space][r.new]; ok {
			return fmt.Errorf("there is already a %s in line %d", r.new, 1+strings.Count(r.file.src[:d.off], "\n"))
		}
	}
	for _, u := range r.file.uses {
		if u.space != target.space || r.file.where(u) != scope {
			continue
		}
		if u.text == r.new {
			return fmt.Errorf("there is already a %s in line %d", r.new, 1+strings.Count(r.file.src[:u.off], "\n"))
		}
		if u.text == r.old {
			r.edit(r.file, u)
		}
	}
	return nil
}

// global renames something that is declared outside of functions.
func (r *cRenamer) global(target cUse) error {
	space := target.space
	declares := func(f *cFile, name string) (cDecl, bool) {
		d, ok := f.root.decls[space][name]
		return d, ok
	}
	var all, here []string
	seen := r.project.sees(r.file.path)
	for fp, f := range r.project.files {
		if _, ok := declares(f, r.old); ok {
			all = append(all, fp)
			if seen[fp] {
				here = append(here, fp)
			}
		}
	}
	if len(here) == 0 {
		here = all
	}
	if len(here) == 0 {
		return fmt.Errorf("%s is not declared in this project", r.old)
	}
	object := true
	static := false
	for _, fp := range here {
		d, _ := declares(r.project.files[fp], r.old)
		object = object && d.object && space == cOrdinary
		static = static || d.static
	}
	r.extern = object && !static

	// The files that see the declaration, and the headers that these include, which may count on it.
	sharing := make(map[string]bool)
	for fp := range r.project.files {
		sees := r.project.sees(fp)
		if slices.ContainsFunc(here, func(h string) bool { return sees[h] }) {
			maps.Copy(sharing, sees)
		}
	}
	for fp, f := range r.project.files {
		shares := sharing[fp]
		if !shares {
			d, ok := declares(f, r.old)
			if !r.extern || ok && d.static {
				continue
			}
		}
		for _, u := range f.uses {
			if u.space != space || f.where(u) != f.root {
				continue
			}
			switch u.text {
			case r.old:
				r.edit(f, u)
			case r.new:
				if shares || u.decl {
					return fmt.Errorf("there is already a %s in %s, line %d", r.new, r.rel(fp), 1+strings.Count(f.src[:u.off], "\n"))
				}
			}
		}
	}
	return nil
}

// member renames a member of a struct or union.
func (r *cRenamer) member(target cUse, check *cChecker) error {
	type owner struct {
		file   string
		number int
	}
	owners := make(map[owner]cUse)
	has := make(map[owner]bool) // the new name
	for fp, f := range r.project.files {
		for _, u := range f.uses {
			if u.space == cMember && u.decl {
				switch u.text {
				case r.old:
					owners[owner{fp, u.owner}] = u
				case r.new:
					has[owner{fp, u.owner}] = true
				}
			}
		}
	}
	taken := fmt.Errorf("the struct already has a member %s", r.new)
	if len(owners) == 0 {
		return fmt.Errorf("%s is not declared in this project", r.old)
	}
	if len(owners) == 1 {
		for o := range owners {
			if has[o] {
				return taken
			}
			for fp, f := range r.project.files {
				if !r.project.sees(fp)[o.file] {
					continue
				}
				for _, u := range f.uses {
					if u.space == cMember && u.text == r.old {
						r.edit(f, u)
					}
				}
			}
		}
		return nil
	}

	// Several structs have such a member, so the compiler must say which one is used where.
	var last error
	for o, decl := range owners {
		if target.decl && (o.file != r.file.path || o.number != target.owner) {
			continue
		}
		r.edits = make(map[string]map[int]bool)
		r.edit(r.project.files[o.file], decl)
		if err := check.followErrors(); err != nil {
			last = err
			continue
		}
		if r.edits[r.file.path][target.off] {
			if has[o] {
				return taken
			}
			return nil
		}
	}
	if last == nil {
		last = errors.New("cannot tell which struct it belongs to")
	}
	return fmt.Errorf("several structs have a member %s: %w", r.old, last)
}

// sameMeaning checks that every name in a file still refers to the same.
func (r *cRenamer) sameMeaning(fp, src string) error {
	before := r.project.files[fp]
	types := map[string]bool{r.new: true}
	for _, f := range r.project.files {
		for t := range f.types {
			types[t] = true
		}
	}
	old, now := parseC(fp, before.src, types), parseC(fp, src, types)
	bad := len(old.uses) != len(now.uses)
	for i := 0; !bad && i < len(old.uses); i++ {
		bad = old.uses[i].space != now.uses[i].space || old.where(old.uses[i]).number != now.where(now.uses[i]).number
	}
	if bad {
		return fmt.Errorf("%s would mean something else in %s", r.new, r.rel(fp))
	}
	return nil
}

// cChecker asks the compiler about the project's files and what would become of them. For that it
// makes a directory that is like the project.
type cChecker struct {
	ctx     context.Context
	r       *cRenamer
	cc      string
	dir     string
	sources map[string]string
	fine    map[string]bool // which files compile as they are
}

const maxCheckedFiles = 30_000

func newCChecker(ctx context.Context, r *cRenamer, sources map[string]string) *cChecker {
	c := &cChecker{ctx: ctx, r: r, sources: sources, fine: make(map[string]bool)}
	if st, err := os.Stat(r.root); err != nil || !st.IsDir() {
		return c
	}
	cc, _ := platform.ResolveCCompiler()
	if cc == "" {
		return c
	}
	dir, err := os.MkdirTemp("", "enamisi-rename-")
	if err != nil {
		return c
	}
	n := 0
	err = filepath.WalkDir(r.root, func(p string, d iofs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(r.root, p)
		if d.IsDir() {
			if p != r.root && (strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dir, rel), 0o700)
		}
		if n++; n > maxCheckedFiles || ctx.Err() != nil {
			return errors.New("too many files")
		}
		if _, ok := sources[p]; ok {
			return nil
		}
		return standIn(p, filepath.Join(dir, rel), d)
	})
	c.dir = dir
	if err == nil {
		err = c.write(sources)
	}
	if err == nil {
		c.cc = cc
	}
	return c
}

// standIn puts a file at another place for the compiler to read: a link, or a copy where links
// cannot be made. On Windows symbolic links take a right that users do not have by default, and
// hard links stay on one drive.
func standIn(file, at string, d iofs.DirEntry) error {
	if os.Symlink(file, at) == nil {
		return nil
	}
	if !d.Type().IsRegular() || os.Link(file, at) == nil {
		return nil
	}
	if info, err := d.Info(); err != nil || info.Size() > maxCopiedFile {
		return nil // not what a C file includes
	}
	src, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	return os.WriteFile(at, src, 0o600)
}

const maxCopiedFile = 4 << 20

func (c *cChecker) close() {
	if c.dir != "" {
		_ = os.RemoveAll(c.dir)
	}
}

func (c *cChecker) write(files map[string]string) error {
	for fp, src := range files {
		rel, err := filepath.Rel(c.r.root, fp)
		if err != nil || strings.HasPrefix(rel, "..") {
			continue
		}
		if err := os.WriteFile(filepath.Join(c.dir, rel), []byte(src), 0o600); err != nil {
			return err
		}
	}
	return nil
}

// compile runs the compiler on a file of the copy.
func (c *cChecker) compile(fp string, args ...string) (out, msgs string, err error) {
	rel, err := filepath.Rel(c.r.root, fp)
	if err != nil {
		return "", "", err
	}
	flags := CIncludeFlags(fp)
	for i, f := range flags {
		if rest, ok := fs.Inside(c.r.root, f); ok || f == c.r.root {
			flags[i] = filepath.Join(c.dir, rest)
		}
	}
	args = append(args, "-w", "-x", "c")
	if platform.IsGCC(c.cc) {
		args = append(args, "-fdiagnostics-column-unit=byte")
	}
	cmd := platform.Background(c.ctx, c.cc, append(append(args, flags...), rel)...)
	cmd.Dir = c.dir
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	return stdout.String(), stderr.String(), err
}

// affected returns the source files that are, or include, one of some files.
func (c *cChecker) affected(changed map[string]string) []string {
	var out []string
	for fp := range c.r.project.files {
		if filepath.Ext(fp) != ".c" {
			continue
		}
		for dep := range c.r.project.sees(fp) {
			if _, ok := changed[dep]; ok {
				out = append(out, fp)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// compiling returns those of the affected files that compile as they are. Others may be for another
// system.
func (c *cChecker) compiling(changed map[string]string) []string {
	var unknown []string
	affected := c.affected(changed)
	for _, fp := range affected {
		if _, ok := c.fine[fp]; !ok {
			unknown = append(unknown, fp)
		}
	}
	if len(unknown) > 0 {
		fine := make([]bool, len(unknown))
		if c.write(c.sources) == nil {
			each(unknown, func(i int, fp string) {
				_, _, err := c.compile(fp, "-fsyntax-only")
				fine[i] = err == nil
			})
		}
		for i, fp := range unknown {
			c.fine[fp] = fine[i]
		}
		_ = c.write(changed)
	}
	return slices.DeleteFunc(affected, func(fp string) bool { return !c.fine[fp] })
}

// each does something for many files at once.
func each(files []string, do func(i int, fp string)) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, runtime.NumCPU())
	for i, fp := range files {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			do(i, fp)
			<-slots
		}()
	}
	wg.Wait()
}

var reBlanks = regexp.MustCompile(`[ \t]+`)

// sameCode checks that files compile to the same code as before, apart from the name.
func (c *cChecker) sameCode(files map[string]string) error {
	if c.cc == "" {
		return nil
	}
	affected := c.compiling(files)
	// On macOS a name begins with one more underscore in assembly.
	names := regexp.MustCompile(`\b_?(?:` + regexp.QuoteMeta(c.r.old) + `|` + regexp.QuoteMeta(c.r.new) + `)\b`)
	code := func() ([]string, []error) {
		out, errs := make([]string, len(affected)), make([]error, len(affected))
		each(affected, func(i int, fp string) {
			asm, msgs, err := c.compile(fp, "-S", "-g0", "-O0", "-o", "-")
			if err != nil {
				errs[i] = errors.New(firstError(msgs, c.r))
			}
			// clang lines its comments up, so the length of a name moves them.
			out[i] = reBlanks.ReplaceAllString(names.ReplaceAllString(asm, "@"), " ")
		})
		return out, errs
	}
	if err := c.write(c.sources); err != nil {
		return nil
	}
	before, failed := code()
	if err := c.write(files); err != nil {
		return nil
	}
	after, errs := code()
	if c.ctx.Err() != nil {
		return errors.New("the compiler took too long to check it")
	}
	for i, fp := range affected {
		switch {
		case failed[i] != nil: // it did not compile before either
		case errs[i] != nil:
			return fmt.Errorf("it would not compile: %w", errs[i])
		case before[i] != after[i]:
			return fmt.Errorf("it would change what %s does", c.r.rel(fp))
		}
	}
	return nil
}

func firstError(msgs string, r *cRenamer) string {
	for _, ln := range strings.Split(msgs, "\n") {
		if strings.Contains(ln, "error:") {
			return ln
		}
	}
	return strings.TrimSpace(msgs)
}

var reCMemberError = regexp.MustCompile(`^((?:[A-Za-z]:[\\/])?[^:\n]+):(\d+):(\d+): (?:fatal )?error: (?:.*no member named ['"‘](\w+)|unknown field ['"‘](\w+)|field designator ['"‘](\w+))`)

// followErrors renames the uses of the member that the compiler does not find any more, until it
// is satisfied.
func (c *cChecker) followErrors() error {
	if c.cc == "" {
		return errors.New("that takes a C compiler")
	}
	for range 200 {
		files := c.r.apply()
		if err := c.write(c.sources); err != nil {
			return err
		}
		if err := c.write(files); err != nil {
			return err
		}
		affected := c.compiling(files)
		msgs := make([]string, len(affected))
		failed := false
		each(affected, func(i int, fp string) {
			if _, out, err := c.compile(fp, "-fsyntax-only"); err != nil {
				msgs[i] = out
			}
		})
		progress := false
		for _, ln := range strings.Split(strings.Join(msgs, "\n"), "\n") {
			m := reCMemberError.FindStringSubmatch(ln)
			if m == nil || m[4]+m[5]+m[6] != c.r.old {
				failed = failed || strings.Contains(ln, "error:")
				continue
			}
			failed = true
			fp := fs.Native(m[1])
			if !filepath.IsAbs(fp) {
				fp = filepath.Join(c.r.root, fp)
			} else {
				fp = strings.Replace(fp, c.dir, c.r.root, 1)
			}
			line, _ := strconv.Atoi(m[2])
			col, _ := strconv.Atoi(m[3])
			progress = c.renameMemberAt(filepath.Clean(fp), line, col) || progress
		}
		if !failed {
			return nil
		}
		if !progress {
			return errors.New("the compiler cannot tell them apart here")
		}
	}
	return errors.New("the compiler cannot tell them apart here")
}

// renameMemberAt renames the use that an error is about.
func (c *cChecker) renameMemberAt(fp string, line, col int) bool {
	f := c.r.project.files[fp]
	if f == nil {
		return false
	}
	start := 0
	for range line - 1 {
		n := strings.IndexByte(f.src[start:], '\n')
		if n < 0 {
			return false
		}
		start += n + 1
	}
	// The column is the one in the changed file.
	end := start + len(f.src[start:])
	if n := strings.IndexByte(f.src[start:], '\n'); n >= 0 {
		end = start + n
	}
	var candidates []cUse
	for _, u := range f.uses {
		if u.space != cMember || u.text != c.r.old || u.off < start || u.off >= end || c.r.edits[fp][u.off] || u.decl {
			continue
		}
		at := u.off - start + 1
		for off := range c.r.edits[fp] {
			if off >= start && off < u.off {
				at += len(c.r.new) - len(c.r.old)
			}
		}
		if at >= col-2 {
			candidates = append(candidates, u)
		}
	}
	if len(candidates) == 0 {
		return false
	}
	c.r.edit(f, candidates[0])
	return true
}
