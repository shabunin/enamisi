package search

import (
	"errors"
	iofs "io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/vcs"
)

// Tree is the files of a project. They are listed when they are needed first.
type Tree struct {
	root  string
	once  sync.Once
	files []string
}

// NewTree returns the files below root, but for those that Git ignores, and for what tools put there.
func NewTree(root string) *Tree { return &Tree{root: filepath.Clean(root)} }

func (t *Tree) list() []string {
	t.once.Do(func() {
		ignored := vcs.GitIgnored(t.root)
		// With a slash, as it may be a link.
		_ = filepath.WalkDir(t.root+string(filepath.Separator), func(path string, d iofs.DirEntry, err error) error {
			switch {
			case err != nil && d != nil && d.IsDir():
				return iofs.SkipDir
			case err != nil:
			case d.IsDir():
				if filepath.Clean(path) != t.root && (ignored[path] || fs.SkippedDir(path)) {
					return iofs.SkipDir
				}
			case d.Type().IsRegular() && !ignored[path]:
				t.files = append(t.files, path)
			}
			return nil
		})
		slices.Sort(t.files)
	})
	return t.files
}

// rel returns a path of a file as seen from the root, or "" if it is not below it.
func (t *Tree) rel(path string) string {
	rel, err := filepath.Rel(t.root, path)
	if err != nil || !filepath.IsLocal(rel) {
		return ""
	}
	return filepath.ToSlash(rel)
}

// mask says which files to look in.
type mask struct{ in, not []*regexp.Regexp }

func (m mask) has(rel string) bool {
	match := func(re *regexp.Regexp) bool { return re.MatchString(rel) }
	return (len(m.in) == 0 || slices.ContainsFunc(m.in, match)) && !slices.ContainsFunc(m.not, match)
}

// parseMask reads globs and directories, separated by commas.
func parseMask(text string) (m mask, err error) {
	depth, start := 0, 0
	add := func(tok string) {
		tok, not := strings.CutPrefix(strings.TrimSpace(tok), "!")
		tok = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(tok), "./"), "/")
		if tok == "" {
			return
		}
		re, e := globRegexp(tok)
		if e != nil {
			err = e
			return
		}
		if not {
			m.not = append(m.not, re)
		} else {
			m.in = append(m.in, re)
		}
	}
	for i, r := range text {
		switch {
		case r == '{':
			depth++
		case r == '}':
			depth--
		case r == ',' && depth <= 0:
			add(text[start:i])
			start = i + 1
		}
	}
	add(text[start:])
	return m, err
}

// globRegexp translates a glob as in .gitignore: without a slash it is about names anywhere, and
// what it is about may be a directory.
func globRegexp(glob string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	if rest, ok := strings.CutPrefix(glob, "/"); ok {
		glob = rest
	} else if !strings.Contains(glob, "/") {
		b.WriteString("(?:.*/)?")
	}
	depth := 0
	for i := 0; i < len(glob); i++ {
		rest := glob[i:]
		switch c := glob[i]; {
		case strings.HasPrefix(rest, "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(rest, "**"):
			b.WriteString(".*")
			i++
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		case c == '{':
			depth++
			b.WriteString("(?:")
		case c == '}' && depth > 0:
			depth--
			b.WriteString(")")
		case c == ',' && depth > 0:
			b.WriteString("|")
		case c == '[' && strings.Contains(rest[1:], "]"):
			end := strings.Index(rest[1:], "]") + 1
			set := strings.ReplaceAll(rest[1:end], `\`, `\\`)
			if strings.HasPrefix(set, "!") {
				set = "^" + set[1:]
			}
			b.WriteString("[" + set + "]")
			i += end
		default:
			_, n := utf8.DecodeRuneInString(rest)
			b.WriteString(regexp.QuoteMeta(rest[:n]))
			i += n - 1
		}
	}
	b.WriteString("(?:/.*)?$")
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil, errors.New("not a pattern of file names: " + glob)
	}
	return re, nil
}
