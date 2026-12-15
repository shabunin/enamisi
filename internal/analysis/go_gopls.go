package analysis

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/shabunin/enamisi/internal/gosem"
	"github.com/shabunin/enamisi/internal/lsp"
	"github.com/shabunin/enamisi/internal/platform"
)

// gopls, the language server of the Go team, runs analyzers that are not ours to import: those of
// staticcheck, and its own, such as the one for parameters that are not used. If the user asks
// for it, it is asked what else is wrong with a file, and nothing more: what code means, the
// editor knows by itself.

// The ways gopls is used, as the setting names them.
const (
	GoplsOff  = "off"
	GoplsSave = "save" // started for a check and ended after it, so that it keeps no memory
	GoplsLive = "live" // kept running, so that it answers sooner
)

var goplsServers struct {
	mu     sync.Mutex
	by     map[string]*cServer // those kept running, by root of the project
	turns  int
	latest map[string]int // the last check asked for, by file: an earlier one of it gives way
	one    sync.Mutex     // held by the check that runs
}

// goplsPatience is how long a check may take. gopls reads a large project for minutes the first
// time; what it has read it keeps on disk.
const goplsPatience = 3 * time.Minute

// reGoplsMistake matches the analyzers of gopls that find mistakes. What the others find is
// advice.
var reGoplsMistake = regexp.MustCompile(`^(SA\d+|atomicalign|cgocall|embed|yield|recursiveiter)$`)

// reGoplsAdvice matches those of them that are advice all the same: a value that nothing reads
// is seldom a mistake, and what could run faster is none.
var reGoplsAdvice = regexp.MustCompile(`^(SA4006|SA6\d+)$`)

// goplsDeep names the checks of staticcheck that gopls leaves off for what they cost it, and
// that it is asked for here. Tried on 41 projects they say little, and what they say is so. Not
// among them are the one for empty branches, which staticcheck leaves off itself, and the one for
// nil pointers, SA5011, which its author calls broken.
var goplsDeep = strings.Fields(`
	SA1000 SA1002 SA1003 SA1007 SA1010 SA1011 SA1014 SA1015 SA1017 SA1018 SA1020 SA1021 SA1023
	SA1024 SA1025 SA1026 SA1027 SA1028 SA1029 SA1030 SA1031 SA1032 SA2002 SA2003 SA4005 SA4006
	SA4008 SA4009 SA4010 SA4012 SA4015 SA4017 SA4018 SA4023 SA4031 SA5000 SA5005 SA5007 SA5010
	SA5012 SA6000 SA6001 SA6002 SA6003 SA9005 SA9007 SA9008 S1011 S1025 S1029`)

// GoplsFindings returns what gopls finds wrong with a Go file beyond ours, the findings of our own
// analyzers. unsaved holds the files that are being edited, project the files of the project.
// It returns nothing if gopls is not asked for, or not installed, or if a newer check of the file
// waits.
func GoplsFindings(mode, root, file, src string, unsaved map[string]string, project []string, ours []Diagnostic) []Diagnostic {
	if mode != GoplsLive {
		StopGopls()
	}
	if mode != GoplsLive && mode != GoplsSave || DetectLang(file) != LangGo {
		return nil
	}
	bin := platform.ResolveTool("gopls")
	if bin == "" {
		return nil
	}
	goplsServers.mu.Lock()
	if goplsServers.latest == nil {
		goplsServers.latest = make(map[string]int)
	}
	goplsServers.turns++
	turn := goplsServers.turns
	goplsServers.latest[file] = turn
	goplsServers.mu.Unlock()
	goplsServers.one.Lock()
	defer goplsServers.one.Unlock()
	goplsServers.mu.Lock()
	overtaken := goplsServers.latest[file] != turn
	goplsServers.mu.Unlock()
	if overtaken {
		return nil
	}
	root = cRoot(root, file)
	if rel, err := filepath.Rel(root, file); err != nil || strings.HasPrefix(rel, "..") {
		root = filepath.Dir(file)
	}
	var client *lsp.Client
	if mode == GoplsLive {
		client = goplsFor(bin, root)
	} else if client, _ = lsp.Start(lsp.Gopls(bin, goplsDeep...), root, nil); client != nil {
		defer client.Stop()
	}
	if client == nil {
		return nil
	}
	files := lsp.Files{}
	for path, text := range unsaved {
		files[path] = text
	}
	files[file] = src
	ctx, cancel := context.WithTimeout(context.Background(), goplsPatience)
	defer cancel()
	if mode == GoplsLive {
		client.Changed(project)
	}
	list, err := client.Check(ctx, files, file)
	if err != nil {
		return nil
	}
	quiet := gosem.Quiet(file, src)
	var found []Diagnostic
	var theirs []lsp.Diagnostic
	for _, d := range list {
		if out, ok := goplsFinding(file, d); ok && !quiet(out.Line) && !sameFinding(ours, out) {
			found, theirs = append(found, out), append(theirs, d)
		}
	}
	if len(found) == 0 {
		return nil
	}
	// The fixes come a moment later than the findings, and without them the findings still hold.
	soon, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	if fixes, err := client.Fixes(soon, files, file, theirs); err == nil {
		for i, fix := range fixes {
			if fix != nil && i < len(found) {
				found[i].Fix = linesFix(fix.Title, src, lsp.Apply(src, fix.Edits))
			}
		}
	}
	return found
}

// goplsFinding returns a finding of gopls as one of ours, unless it is not for it to tell: errors
// are the type checker's, of code that nothing uses we know more, and the analyzers that we run
// as well are newer here, and see the text as it is.
func goplsFinding(file string, d lsp.Diagnostic) (Diagnostic, bool) {
	source := d.Source
	if source == "" || source == "compiler" || source == "syntax" || source == "unusedfunc" || strings.Contains(source, " ") {
		return Diagnostic{}, false
	}
	if gosem.RunsAnalyzer(source) || gosem.RunsAnalyzer(strings.TrimSuffix(source, "s")) { // composites, copylocks
		return Diagnostic{}, false
	}
	out := Diagnostic{
		Code: "GOPLS-" + strings.ToUpper(source), Severity: SevInfo, FilePath: file,
		Line: d.Range.Start.Line + 1, Col: d.Range.Start.Col + 1, EndCol: endColOf(d.Range),
	}
	out.Message, _, _ = strings.Cut(strings.TrimSpace(d.Message), "\n")
	if (d.Severity == 1 || d.Severity == 2) && reGoplsMistake.MatchString(source) && !reGoplsAdvice.MatchString(source) {
		out.Severity = SevWarning
	}
	return out, out.Message != ""
}

// endColOf is where on its first line the range of a finding ends: far to the right, when it goes
// on to other lines.
func endColOf(r lsp.Range) int {
	if r.End.Line > r.Start.Line {
		return 1 << 20
	}
	if r.End.Col > r.Start.Col {
		return r.End.Col + 1
	}
	return 0
}

// sameFinding reports whether ours has what gopls found, in the same words: an analyzer may go by
// another name there.
func sameFinding(ours []Diagnostic, d Diagnostic) bool {
	for _, o := range ours {
		if o.Line == d.Line && o.Message == d.Message {
			return true
		}
	}
	return false
}

// goplsFor returns the gopls that is kept running for a project, which is started if it is not
// running, or nil.
func goplsFor(bin, root string) *lsp.Client {
	goplsServers.mu.Lock()
	defer goplsServers.mu.Unlock()
	if goplsServers.by == nil {
		goplsServers.by = make(map[string]*cServer)
	}
	s := goplsServers.by[root]
	if s == nil {
		s = &cServer{}
		goplsServers.by[root] = s
	}
	if s.client != nil && s.client.Running() {
		return s.client
	}
	// One that does not stay up is not started over and over.
	if s.starts >= 5 && time.Since(s.started) < time.Minute {
		return nil
	}
	if time.Since(s.started) > time.Minute {
		s.starts = 0
	}
	if s.client != nil {
		s.client.Stop()
	}
	s.started = time.Now()
	s.starts++
	s.client, _ = lsp.Start(lsp.Gopls(bin, goplsDeep...), root, nil)
	return s.client
}

// GoplsRunning reports whether a gopls is kept running.
func GoplsRunning() bool {
	goplsServers.mu.Lock()
	defer goplsServers.mu.Unlock()
	for _, s := range goplsServers.by {
		if s.client != nil && s.client.Running() {
			return true
		}
	}
	return false
}

// StopGopls ends those that are kept running.
func StopGopls() {
	goplsServers.mu.Lock()
	defer goplsServers.mu.Unlock()
	for _, s := range goplsServers.by {
		if s.client != nil {
			s.client.Stop()
		}
	}
	goplsServers.by = nil
}
