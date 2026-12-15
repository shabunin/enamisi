package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/shabunin/enamisi/internal/analysis"
)

// Checks of a whole Go module: the functions that nothing reaches, and the known vulnerabilities
// that its code reaches. Each is made by a process of its own, shortly after a file of the module
// is first opened, and no more often than once in a while: it reads all that the module depends
// on. The functions are looked for again after a file of the module is saved, the
// vulnerabilities when what the module requires has changed.

const (
	moduleCheckFirst = 2 * time.Second  // after the first file is opened, when much else is loaded
	moduleCheckPause = 15 * time.Second // the least time from the end of a check to the next
)

const (
	checkUnused = "unused"
	checkVulns  = "vulnerabilities"
)

// moduleCheck is the state of one check of one module.
type moduleCheck struct {
	running bool
	waiting bool      // a timer will start it
	again   bool      // it is to run once more when it has ended
	changed bool      // a file of the module was saved since it last started
	ran     bool      // it has ended at least once
	ended   time.Time // when it last ended
	err     string    // why it last told nothing
	stamp   string    // what the module required when it last ran
	report  bool      // the user asked: say what it found when it ends
}

// moduleRoot is the module that a file is of, remembered by directory.
func (a *App) moduleRoot(fp string) string {
	dir := filepath.Dir(fp)
	if root, ok := a.moduleRoots[dir]; ok {
		return root
	}
	root := analysis.GoModuleRoot(fp)
	if a.moduleRoots == nil {
		a.moduleRoots = map[string]string{}
	}
	a.moduleRoots[dir] = root
	return root
}

// scheduleModuleChecks asks for the checks of the module of a file that was opened or saved.
func (a *App) scheduleModuleChecks(fp string) {
	base := filepath.Base(fp)
	if !a.Settings.LiveDiagnostics || !a.FS.IsOS() || analysis.DetectLang(fp) != analysis.LangGo && base != "go.mod" && base != "go.sum" {
		return
	}
	if base == "go.mod" || base == "go.sum" {
		delete(a.moduleRoots, filepath.Dir(fp)) // it may be new
	}
	root := a.moduleRoot(fp)
	if root == "" {
		return
	}
	if a.Settings.UnusedFunctions && (analysis.WorkerProgram != "" || a.unusedFuncs != nil) {
		a.runModuleCheck(checkUnused, root, false)
	}
	if a.Settings.Vulnerabilities && analysis.HasGovulncheck() {
		a.runModuleCheck(checkVulns, root, false)
	}
}

// moduleSaved notes that a file was saved, for the checks of its module that look at its code.
func (a *App) moduleSaved(fp string) {
	if analysis.DetectLang(fp) != analysis.LangGo && filepath.Base(fp) != "go.mod" {
		return
	}
	if root := a.moduleRoot(fp); root != "" {
		if c := a.moduleChecks[checkUnused+" "+root]; c != nil {
			c.changed = true
		}
	}
}

// requiredStamp tells what a module requires apart: its go.mod and go.sum as they are on disk.
func requiredStamp(root string) string {
	var b strings.Builder
	for _, name := range []string{"go.mod", "go.sum"} {
		if st, err := os.Stat(filepath.Join(root, name)); err == nil {
			fmt.Fprintf(&b, "%d.%d ", st.Size(), st.ModTime().UnixNano())
		}
	}
	return b.String()
}

// runModuleCheck starts a check of the module at root: at once if now, else when its time has
// come. One that runs is not started again until it has ended.
func (a *App) runModuleCheck(kind, root string, now bool) {
	key := kind + " " + root
	c := a.moduleChecks[key]
	if c == nil {
		c = &moduleCheck{}
		if a.moduleChecks == nil {
			a.moduleChecks = map[string]*moduleCheck{}
		}
		a.moduleChecks[key] = c
	}
	stamp := requiredStamp(root)
	if !now && (c.ran || c.running) && (kind == checkUnused && !c.changed || kind == checkVulns && c.stamp == stamp) {
		return // what was looked at, or is being, is what is there
	}
	if c.running {
		c.again = true
		return
	}
	if !now {
		wait := moduleCheckFirst
		if c.ran {
			wait = moduleCheckPause - time.Since(c.ended)
		}
		if wait > 0 {
			if !c.waiting {
				c.waiting = true
				time.AfterFunc(wait, func() {
					a.PostAsync(func() {
						if c.waiting {
							c.waiting = false
							a.runModuleCheck(kind, root, true)
						}
					})
				})
			}
			return
		}
	}
	if kind == checkUnused && !a.Settings.UnusedFunctions || kind == checkVulns && !a.Settings.Vulnerabilities {
		return // turned off while it waited
	}
	c.running, c.waiting, c.again, c.changed, c.stamp = true, false, false, false, stamp
	a.background("check of the module", func() {
		var funcs []analysis.UnusedFunc
		var vulns []analysis.GoVuln
		var err error
		if kind == checkUnused {
			funcs, err = analysis.FindUnusedFunctions(root)
		} else {
			vulns, err = analysis.FindGoVulnerabilities(root)
		}
		a.PostAsync(func() {
			c.running, c.ran, c.ended, c.err = false, true, time.Now(), ""
			switch {
			case err != nil:
				c.err = err.Error() // what was found before stays: it is told of where it still is
			case kind == checkUnused:
				byFile := map[string][]analysis.UnusedFunc{}
				for _, f := range funcs {
					byFile[f.File] = append(byFile[f.File], f)
				}
				if a.unusedFuncs == nil {
					a.unusedFuncs = map[string]map[string][]analysis.UnusedFunc{}
				}
				a.unusedFuncs[root] = byFile
			default:
				if a.goVulns == nil {
					a.goVulns = map[string][]analysis.GoVuln{}
				}
				a.goVulns[root] = vulns
			}
			a.showModuleFindings()
			if c.report {
				c.report = false
				a.StatusMsg = a.moduleCheckSummary(kind, root)
			}
			if c.again {
				c.again = false
				a.runModuleCheck(kind, root, false)
			}
			a.Render()
		})
	})
}

// withModuleFindings adds to the findings of a file what the checks of its module found in it.
func (a *App) withModuleFindings(fp string, diags []analysis.Diagnostic) []analysis.Diagnostic {
	theirs := func(d analysis.Diagnostic) bool {
		return d.Code == analysis.CodeGoUnusedFunc || d.Code == analysis.CodeGoVuln
	}
	if slices.ContainsFunc(diags, theirs) {
		diags = slices.DeleteFunc(slices.Clone(diags), theirs)
	}
	if !a.Settings.LiveDiagnostics || len(a.unusedFuncs) == 0 && len(a.goVulns) == 0 {
		return diags
	}
	root := a.moduleRoot(fp)
	if root == "" {
		return diags
	}
	var more []analysis.Diagnostic
	src := ""
	if funcs := a.unusedFuncs[root][fp]; a.Settings.UnusedFunctions && len(funcs) > 0 {
		src = a.readCurrentContent(fp)
		for _, d := range analysis.UnusedFuncDiagnostics(fp, src, funcs) {
			// What is unused in its package is told of already.
			if !slices.ContainsFunc(diags, func(o analysis.Diagnostic) bool { return o.Line == d.Line && o.Code == "GO-VET-UNUSED" }) {
				more = append(more, d)
			}
		}
	}
	if vulns := a.goVulns[root]; a.Settings.Vulnerabilities && len(vulns) > 0 {
		if src == "" {
			src = a.readCurrentContent(fp)
		}
		more = append(more, analysis.GoVulnDiagnostics(fp, src, root, vulns)...)
	}
	if len(more) == 0 {
		return diags
	}
	return analysis.MergeDiagnostics(diags, more)
}

// showModuleFindings puts what the checks of the modules found into the findings of every file
// it is about, and takes out what they no longer find.
func (a *App) showModuleFindings() {
	files := map[string]bool{}
	for fp, list := range a.Diagnostics {
		for _, d := range list {
			if d.Code == analysis.CodeGoUnusedFunc || d.Code == analysis.CodeGoVuln {
				files[fp] = true
				break
			}
		}
	}
	for _, byFile := range a.unusedFuncs {
		for fp := range byFile {
			files[fp] = true
		}
	}
	for root, vulns := range a.goVulns {
		for _, v := range vulns {
			files[v.File] = true
			files[filepath.Join(root, "go.mod")] = true
		}
	}
	for fp := range files {
		if list := a.withModuleFindings(fp, a.Diagnostics[fp]); len(list) > 0 {
			a.Diagnostics[fp] = list
		} else {
			delete(a.Diagnostics, fp)
		}
	}
}

// moduleCheckSummary says in a line what a check of the module at root found.
func (a *App) moduleCheckSummary(kind, root string) string {
	c := a.moduleChecks[kind+" "+root]
	if c != nil && c.err != "" {
		return "Refused: " + c.err
	}
	if kind == checkUnused {
		n, files := 0, 0
		for _, funcs := range a.unusedFuncs[root] {
			n += len(funcs)
			files++
		}
		if n == 0 {
			return "Every function of the module is reached"
		}
		return fmt.Sprintf("Nothing reaches %s in %s — see Problems", counted(n, "function"), counted(files, "file"))
	}
	vulns := a.goVulns[root]
	if len(vulns) == 0 {
		return "The code reaches no known vulnerability"
	}
	ids := map[string]bool{}
	for _, v := range vulns {
		ids[v.ID] = true
	}
	names := make([]string, 0, len(ids))
	for id := range ids {
		names = append(names, id)
	}
	sort.Strings(names)
	if len(names) == 1 {
		return fmt.Sprintf("The code reaches a known vulnerability: %s — see Problems", names[0])
	}
	return fmt.Sprintf("The code reaches %d known vulnerabilities: %s — see Problems", len(names), strings.Join(names, ", "))
}

// counted is a number of things: 1 file, 2 files.
func counted(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// CheckModuleNow runs a check of the module of the active file at once and says what it found:
// :unused and :vulncheck.
func (a *App) CheckModuleNow(kind string) {
	root := ""
	if a.ActiveFile != "" {
		root = a.moduleRoot(a.ActiveFile)
	}
	if root == "" {
		root = a.moduleRoot(filepath.Join(a.ProjectRoot, "go.mod"))
	}
	switch {
	case root == "" || !a.FS.IsOS():
		a.StatusMsg = "Refused: no Go module here"
		return
	case kind == checkVulns && !analysis.HasGovulncheck():
		a.StatusMsg = "Refused: " + analysis.ErrNoGovulncheck.Error()
		return
	case kind == checkUnused && !a.Settings.UnusedFunctions:
		a.StatusMsg = "Refused: it is turned off"
		a.tip("TURNED OFF", ":set unused_functions", "Turn It On")
		return
	case kind == checkVulns && !a.Settings.Vulnerabilities:
		a.StatusMsg = "Refused: it is turned off"
		a.tip("TURNED OFF", ":set vulnerabilities", "Turn It On")
		return
	}
	a.runModuleCheck(kind, root, true)
	if c := a.moduleChecks[kind+" "+root]; c != nil && c.running {
		c.report = true
		a.StatusMsg = "Looking for functions that nothing reaches…"
		if kind == checkVulns {
			a.StatusMsg = "Asking govulncheck which known vulnerabilities the code reaches…"
		}
	}
}

// moduleChecksChanged is called when a setting of the checks of modules is changed.
func (a *App) moduleChecksChanged() {
	if !a.Settings.UnusedFunctions {
		a.unusedFuncs = nil
	}
	if !a.Settings.Vulnerabilities {
		a.goVulns = nil
		for key, c := range a.moduleChecks {
			if strings.HasPrefix(key, checkVulns+" ") {
				c.ran = false // asked again when it is turned on
			}
		}
	}
	a.showModuleFindings()
	if a.ActiveFile != "" {
		a.scheduleModuleChecks(a.ActiveFile)
	}
}
