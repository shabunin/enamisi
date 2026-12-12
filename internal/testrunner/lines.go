package testrunner

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Cover tells whether a line ran when the coverage was measured. Of a line with both, a part ran.
type Cover uint8

const (
	Ran Cover = 1 << iota
	Missed
)

// mark notes of a line of a file whether it ran.
func (r *SuiteReport) mark(file string, line int, ran bool) {
	if r.Lines == nil {
		r.Lines = map[string]map[int]Cover{}
	}
	if r.Lines[file] == nil {
		r.Lines[file] = map[int]Cover{}
	}
	if ran {
		r.Lines[file][line] |= Ran
	} else {
		r.Lines[file][line] |= Missed
	}
}

// goModules tells where the modules of a directory are: the paths that the files of a coverage
// profile begin with.
func goModules(ctx context.Context, dir, goBin string) map[string]string {
	out, err := run(ctx, dir, nil, goBin, "list", "-m", "-f", "{{.Path}}\t{{.Dir}}")
	if err != nil {
		return nil
	}
	modules := map[string]string{}
	for _, ln := range out {
		if path, where, ok := strings.Cut(ln, "\t"); ok && where != "" {
			modules[path] = where
		}
	}
	return modules
}

// goSourceFile is the file that a coverage profile names by the import path of its package.
func goSourceFile(modules map[string]string, name string) string {
	if filepath.IsAbs(name) {
		return name
	}
	best := ""
	for path := range modules {
		if (name == path || strings.HasPrefix(name, path+"/")) && len(path) > len(best) {
			best = path
		}
	}
	if best == "" {
		return ""
	}
	return filepath.Join(modules[best], filepath.FromSlash(strings.TrimPrefix(name, best)))
}

var reCoverBlock = regexp.MustCompile(`^(.+):(\d+)\.(\d+),(\d+)\.(\d+) \d+ (\d+)$`)

// goCoverLines reads from a coverage profile which lines ran. The profile tells of blocks of
// statements, which begin and end in the middle of lines: a line belongs to the block that its
// first character is in, as `if failed {` belongs to what runs before the braces.
func goCoverLines(rep *SuiteReport, profile string, modules map[string]string) {
	f, err := os.Open(profile)
	if err != nil {
		return
	}
	defer f.Close()
	type block struct {
		fromLine, fromCol, toLine, toCol int
		ran                              bool
	}
	blocks := map[string]map[[4]int]*block{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		m := reCoverBlock.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		var n [5]int
		for i := range n {
			n[i], _ = strconv.Atoi(m[i+2])
		}
		file := goSourceFile(modules, m[1])
		if file == "" {
			continue
		}
		if blocks[file] == nil {
			blocks[file] = map[[4]int]*block{}
		}
		key := [4]int{n[0], n[1], n[2], n[3]}
		b := blocks[file][key]
		if b == nil {
			b = &block{fromLine: n[0], fromCol: n[1], toLine: n[2], toCol: n[3]}
			blocks[file][key] = b
		}
		b.ran = b.ran || n[4] > 0 // a block is told of once for each package that was tested
	}
	for file, of := range blocks {
		src, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		lines := strings.Split(string(src), "\n")
		for _, b := range of {
			for line := b.fromLine; line <= b.toLine && line <= len(lines); line++ {
				text := lines[line-1]
				col := len(text) - len(strings.TrimLeft(text, " \t")) + 1
				if strings.TrimSpace(text) == "" || line == b.fromLine && col < b.fromCol || line == b.toLine && col >= b.toCol {
					continue
				}
				rep.mark(file, line, b.ran)
			}
		}
	}
}
