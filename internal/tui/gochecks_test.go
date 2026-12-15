package tui

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/deadcode"
)

func TestChecksOfTheWholeModule(t *testing.T) {
	// In a test the search is done here, and govulncheck is played: no other program is started.
	find, vulns, has := analysis.FindUnusedFunctions, analysis.FindGoVulnerabilities, analysis.HasGovulncheck
	t.Cleanup(func() {
		analysis.FindUnusedFunctions, analysis.FindGoVulnerabilities, analysis.HasGovulncheck = find, vulns, has
	})
	searches := 0
	analysis.FindUnusedFunctions = func(root string) ([]analysis.UnusedFunc, error) {
		searches++
		return deadcode.Find(root)
	}
	analysis.HasGovulncheck = func() bool { return true }
	asked := 0
	analysis.FindGoVulnerabilities = func(root string) ([]analysis.GoVuln, error) {
		asked++
		return []analysis.GoVuln{{
			ID: "GO-2022-1059", Summary: "Denial of service", Module: "example.com/dep", Version: "v1.0.0", Fixed: "v1.0.1",
			Symbol: "Used", File: filepath.Join(root, "main.go"), Line: 5,
		}}, nil
	}

	app, root := newProject(t, map[string]string{
		"go.mod":                 "module sample\n\ngo 1.24\n\nrequire example.com/dep v1.0.0\n",
		"main.go":                "package main\n\nimport \"sample/internal/shapes\"\n\nfunc main() { shapes.Used() }\n",
		"internal/shapes/sh.go":  "package shapes\n\nfunc Used() {}\n\nfunc Spare() int { return 1 }\n",
		"internal/shapes/doc.go": "// Package shapes is a sample.\npackage shapes\n",
	})
	main, shapes, mod := filepath.Join(root, "main.go"), filepath.Join(root, "internal", "shapes", "sh.go"), filepath.Join(root, "go.mod")
	of := func(file, code string) string {
		var out []string
		for _, d := range app.Diagnostics[file] {
			if d.Code == code {
				out = append(out, fmt.Sprintf("%d %s", d.Line, d.Message))
			}
		}
		return strings.Join(out, "\n")
	}
	app.OpenFile(main)

	// They are off in a test until it turns them on; then they are asked for by themselves.
	if app.Settings.UnusedFunctions || app.Settings.Vulnerabilities || searches+asked != 0 {
		t.Fatalf("at first: %v %v, %d searches, %d questions", app.Settings.UnusedFunctions, app.Settings.Vulnerabilities, searches, asked)
	}
	app.executeExCommand("unused")
	if !strings.Contains(app.StatusMsg, "turned off") {
		t.Errorf("off: %q", app.StatusMsg)
	}
	app.executeExCommand("set unused_functions")
	app.executeExCommand("unused")
	if !pumpUntil(app, func() bool { return of(shapes, analysis.CodeGoUnusedFunc) != "" }) {
		t.Fatalf("nothing told of Spare: %q, %v", app.StatusMsg, app.Diagnostics)
	}
	if got := of(shapes, analysis.CodeGoUnusedFunc); got != "5 function Spare is never called: nothing in the project reaches it" {
		t.Errorf("told: %q", got)
	}
	if !strings.Contains(app.StatusMsg, "Nothing reaches 1 function in 1 file") || app.problemCount() != 1 {
		t.Errorf("status %q, %d problems", app.StatusMsg, app.problemCount())
	}

	// It is told of where the function is now, and no more once something calls it.
	app.OpenFile(shapes)
	buf := app.ActiveBuffer()
	buf.Cursor.Line, buf.Cursor.Col = 0, 0
	press(app, "O")
	typeKeys(app, "// Shapes.")
	press(app, "\x1b")
	if !pumpUntil(app, func() bool { return strings.HasPrefix(of(shapes, analysis.CodeGoUnusedFunc), "6 ") }) {
		t.Errorf("after a line was added above: %q", of(shapes, analysis.CodeGoUnusedFunc))
	}
	app.OpenFile(main)
	buf = app.ActiveBuffer()
	buf.ReplaceAll(strings.Replace(buf.Content(), "shapes.Used() }", "shapes.Used(); shapes.Spare() }", 1))
	app.executeExCommand("w")
	app.executeExCommand("unused")
	if !pumpUntil(app, func() bool {
		return of(shapes, analysis.CodeGoUnusedFunc) == "" && strings.Contains(app.StatusMsg, "Every function")
	}) {
		t.Errorf("after it is called: %q, %q", of(shapes, analysis.CodeGoUnusedFunc), app.StatusMsg)
	}

	// The vulnerabilities are told of where the code calls towards them, and in go.mod.
	app.executeExCommand("set vulnerabilities")
	app.executeExCommand("vulncheck")
	if !pumpUntil(app, func() bool { return of(mod, analysis.CodeGoVuln) != "" }) {
		t.Fatalf("no vulnerability told of: %q", app.StatusMsg)
	}
	if got := of(mod, analysis.CodeGoVuln); got != "5 example.com/dep v1.0.0 has a vulnerability that the code reaches: GO-2022-1059; fixed in v1.0.1" {
		t.Errorf("in go.mod: %q", got)
	}
	if got := of(main, analysis.CodeGoVuln); got != "5 GO-2022-1059: Denial of service (example.com/dep v1.0.0, fixed in v1.0.1)" {
		t.Errorf("in main.go: %q", got)
	}
	if !strings.Contains(app.StatusMsg, "reaches a known vulnerability: GO-2022-1059") {
		t.Errorf("status: %q", app.StatusMsg)
	}
	// Opening a file starts nothing again. Saving one does not ask govulncheck again, as what the
	// module requires is the same, but the functions are to be looked for once more.
	before := asked
	unused := app.moduleChecks[checkUnused+" "+root]
	app.scheduleModuleChecks(shapes)
	if unused.waiting || unused.running {
		t.Errorf("a file was opened, and the functions are looked for again: %+v", unused)
	}
	buf = app.ActiveBuffer()
	buf.ReplaceAll(buf.Content() + "\n// saved\n")
	app.executeExCommand("w")
	if c := app.moduleChecks[checkVulns+" "+root]; c == nil || c.waiting || c.running || asked != before {
		t.Errorf("asked again for the same go.mod: %+v, %d", c, asked-before)
	}
	if !unused.waiting || !unused.changed {
		t.Errorf("a file was saved, and the functions are not looked for again: %+v", unused)
	}

	// Turned off, what they found is gone.
	app.executeExCommand("set novulnerabilities")
	app.executeExCommand("set nounused_functions")
	if of(mod, analysis.CodeGoVuln) != "" || of(main, analysis.CodeGoVuln) != "" || len(app.Diagnostics[mod]) != 0 {
		t.Errorf("off: %q %q", of(mod, analysis.CodeGoVuln), of(main, analysis.CodeGoVuln))
	}
	app.executeExCommand("vulncheck")
	if !strings.Contains(app.StatusMsg, "turned off") {
		t.Errorf("off: %q", app.StatusMsg)
	}
}
