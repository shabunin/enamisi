// Package search finds text in the files of a project.
package search

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

// Query says what to look for, and where.
type Query struct {
	Text   string
	Regexp bool
	Case   bool // otherwise small letters stand for capital ones too, if there are only small ones
	Word   bool
	Files  string // which files: globs and directories, separated by commas; with a ! those not to look in
}

// Match is a line with what was looked for.
type Match struct {
	Path  string
	Line  int      // from 1
	Text  string   // the line, without its end
	Spans [][2]int // where in Text
	Cut   bool     // Text is only a part of a line that is very long
}

const (
	longLine = 4096     // the length from which only a part of a line is kept
	bigFile  = 16 << 20 // the size from which files are left out
)

// Result is what was found.
type Result struct {
	Lines []Match
	More  bool // there are more
	Big   int  // how many files are too big to look in
}

// Find looks for text in files, or rather in those that are being edited as they are now. It
// returns at most limit lines: those of the first files.
func Find(ctx context.Context, tree *Tree, q Query, edited map[string]string, limit int) (Result, error) {
	var res Result
	if q.Text == "" {
		return res, nil
	}
	m, err := q.compile()
	if err != nil {
		return res, err
	}
	which, err := parseMask(q.Files)
	if err != nil {
		return res, err
	}
	files := slices.Clone(tree.list())
	for path := range edited {
		if tree.rel(path) != "" {
			files = append(files, path)
		}
	}
	slices.Sort(files)
	files = slices.Compact(files)

	// Files are handed out in order, so that what is found first is all there is up to some file.
	var mu sync.Mutex
	next := 0
	take := func() (path string, ok bool) {
		mu.Lock()
		defer mu.Unlock()
		for next < len(files) && len(res.Lines) <= limit && ctx.Err() == nil && err == nil {
			path = files[next]
			next++
			if which.has(tree.rel(path)) {
				return path, true
			}
		}
		return "", false
	}
	work := func() {
		defer func() {
			if p := recover(); p != nil {
				mu.Lock()
				err = fmt.Errorf("internal error: %v", p)
				mu.Unlock()
			}
		}()
		var r reader
		for {
			path, ok := take()
			if !ok {
				return
			}
			content, big := []byte(edited[path]), false
			if _, ok := edited[path]; !ok {
				content, big = r.read(path)
			}
			lines := m.lines(content, &r.small, limit+1)
			for i := range lines {
				lines[i].Path = path
			}
			mu.Lock()
			res.Lines = append(res.Lines, lines...)
			if big {
				res.Big++
			}
			mu.Unlock()
		}
	}
	var wg sync.WaitGroup
	for range max(1, runtime.NumCPU()) {
		wg.Go(work)
	}
	wg.Wait()
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return Result{}, err
	}
	slices.SortFunc(res.Lines, func(a, b Match) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line))
	})
	if len(res.Lines) > limit {
		res.Lines, res.More = res.Lines[:limit], true
	}
	return res, nil
}

// reader reads files, one after the other, into the same memory.
type reader struct{ buf, small []byte }

// read returns the text in a file, or nothing if it is not text, or so big that it is left out.
func (r *reader) read(path string) (content []byte, big bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, false
	}
	if st.Size() > bigFile {
		return nil, true
	}
	r.buf = slices.Grow(r.buf[:0], int(st.Size()))
	n, err := io.ReadFull(f, r.buf[:st.Size()])
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, false
	}
	content = r.buf[:n]
	if bytes.IndexByte(content[:min(n, 8000)], 0) >= 0 {
		return nil, false
	}
	return content, false
}

// --- Matching ---

// matcher finds a text, or a regular expression.
type matcher struct {
	re *regexp.Regexp // or else
	// a text, in small letters if they stand for capital ones
	text []byte
	fold bool
	word bool
}

func (q Query) compile() (*matcher, error) {
	fold := !q.Case && !hasCapital(q.Text, q.Regexp)
	ascii := !strings.ContainsFunc(q.Text, func(r rune) bool { return r > unicode.MaxASCII })
	expr := q.Text
	if !q.Regexp {
		if !fold || ascii {
			m := &matcher{text: []byte(q.Text), fold: fold, word: q.Word}
			if fold {
				m.text = bytes.ToLower(m.text)
			}
			return m, nil
		}
		expr = regexp.QuoteMeta(expr)
	}
	m := &matcher{}
	if q.Word {
		if q.Regexp {
			expr = `\b(?:` + expr + `)\b`
		} else {
			m.word = true
		}
	}
	flags := "(?m)"
	if fold {
		flags = "(?mi)"
	}
	// It is compiled without the rest first, so as to complain of nothing but what was typed.
	if _, err := regexp.Compile(q.Text); q.Regexp && err != nil {
		return nil, errors.New(strings.TrimPrefix(err.Error(), "error parsing regexp: "))
	}
	re, err := regexp.Compile(flags + expr)
	if err != nil {
		return nil, errors.New(strings.TrimPrefix(err.Error(), "error parsing regexp: "))
	}
	m.re = re
	return m, nil
}

// hasCapital reports whether there is a capital letter in a text, or in a regular expression, in
// which those after a backslash mean something else.
func hasCapital(text string, expr bool) bool {
	escaped := false
	for _, r := range text {
		switch {
		case expr && !escaped && r == '\\':
			escaped = true
			continue
		case !escaped && unicode.IsUpper(r):
			return true
		}
		escaped = false
	}
	return false
}

// lines returns the lines with a match, but not many more than limit. What is in small may be overwritten.
func (m *matcher) lines(content []byte, small *[]byte, limit int) (out []Match) {
	if bytes.IndexByte(content, '\r') >= 0 {
		content = bytes.ReplaceAll(content, []byte("\r\n"), []byte("\n"))
	}
	hay := content
	if m.fold {
		*small = lower((*small)[:0], content)
		hay = *small
	}
	line, counted := 1, 0 // the number of the line that starts at counted
	for pos := 0; pos < len(content) && len(out) < limit; {
		// No line before the one with the first match in the rest can have one: what matches in a
		// line alone matches here too.
		at := m.first(hay[pos:])
		if at < 0 {
			break
		}
		at += pos
		start := bytes.LastIndexByte(content[:at], '\n') + 1
		if start >= len(content) {
			break // after the end of the last line
		}
		end := len(content)
		if i := bytes.IndexByte(content[at:], '\n'); i >= 0 {
			end = at + i
		}
		if spans := m.spans(content[start:end], hay[start:end]); len(spans) > 0 {
			line += bytes.Count(content[counted:start], []byte("\n"))
			counted = start
			found := Match{Line: line, Spans: spans}
			found.keep(content[start:end])
			out = append(out, found)
		}
		pos = end + 1
	}
	return out
}

// lower appends text in small letters, but for letters that are not ASCII.
func lower(to, text []byte) []byte {
	to = append(to, text...)
	for i, c := range to {
		if 'A' <= c && c <= 'Z' {
			to[i] = c + 'a' - 'A'
		}
	}
	return to
}

// first returns where the first match may be, or -1.
func (m *matcher) first(hay []byte) int {
	if m.re == nil {
		return bytes.Index(hay, m.text)
	}
	if loc := m.re.FindIndex(hay); loc != nil {
		return loc[0]
	}
	return -1
}

// spans returns the matches in a line, which is hay in small letters if they stand for capital ones.
func (m *matcher) spans(line, hay []byte) (out [][2]int) {
	whole := func(start, end int) bool {
		before, _ := utf8.DecodeLastRune(line[:start])
		after, _ := utf8.DecodeRune(line[end:])
		return !m.word || !isWord(before) && !isWord(after)
	}
	if m.re != nil {
		for _, loc := range m.re.FindAllIndex(line, -1) {
			if whole(loc[0], loc[1]) {
				out = append(out, [2]int(loc))
			}
		}
		return out
	}
	if len(m.text) == 0 {
		return nil
	}
	for pos := 0; ; {
		i := bytes.Index(hay[pos:], m.text)
		if i < 0 {
			return out
		}
		start, end := pos+i, pos+i+len(m.text)
		if whole(start, end) {
			out = append(out, [2]int{start, end})
			pos = end
		} else {
			pos = start + 1
		}
	}
}

func isWord(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

// keep takes in a line. If it is very long, it takes only what is around the first match.
func (m *Match) keep(line []byte) {
	if len(line) <= longLine {
		m.Text = string(line)
		return
	}
	start, end := m.Spans[0][0], m.Spans[0][1]
	from, to := max(0, start-100), min(len(line), start+400)
	for from > 0 && !utf8.RuneStart(line[from]) {
		from--
	}
	for to < len(line) && !utf8.RuneStart(line[to]) {
		to++
	}
	m.Text = string(line[from:to])
	m.Spans = [][2]int{{start - from, min(end, to) - from}}
	m.Cut = true
}

// Replace returns lines with what is looked for replaced. In with, $1 or ${name} stands for a group
// of a regular expression.
func Replace(q Query, lines []string, with string) ([]string, error) {
	if q.Text == "" {
		return slices.Clone(lines), nil
	}
	m, err := q.compile()
	if err != nil {
		return nil, err
	}
	out := make([]string, len(lines))
	for i, ln := range lines {
		line := []byte(ln)
		hay := line
		if m.fold {
			hay = lower(nil, line)
		}
		var next []byte
		last := 0
		put := func(start, end int, text []byte) {
			next = append(append(next, line[last:start]...), text...)
			last = end
		}
		if q.Regexp {
			for _, loc := range m.re.FindAllSubmatchIndex(line, -1) {
				put(loc[0], loc[1], m.re.Expand(nil, []byte(with), line, loc))
			}
		} else {
			for _, s := range m.spans(line, hay) {
				put(s[0], s[1], []byte(with))
			}
		}
		out[i] = string(append(next, line[last:]...))
	}
	return out, nil
}
