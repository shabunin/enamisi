package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/config"
	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/platform"
)

func TestGoplsInTheEditor(t *testing.T) {
	if platform.ResolveTool("gopls") == "" {
		t.Skip("gopls is not installed")
	}
	root := t.TempDir()
	ownSettings(t, filepath.Join(root, ".config.json"))
	t.Setenv("ENAMISI_HISTORY_DIR", filepath.Join(root, ".history"))
	file := filepath.Join(root, "main.go")
	src := "package main\n\nfunc greet(name string, loud bool) string {\n\treturn \"hello, \" + name\n}\n\nfunc main() { println(greet(\"you\", true)) }\n"
	for name, text := range map[string]string{"go.mod": "module demo\n\ngo 1.22\n", "main.go": src} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var screen strings.Builder
	app := NewApp(fs.NewOSFS(), 120, 40, OutputCallbacks{Write: func(s string) { screen.WriteString(s) }}, root)
	t.Cleanup(analysis.StopGopls)
	app.OpenFile(file)
	found := func() *analysis.Diagnostic {
		for _, d := range app.Diagnostics[file] {
			if d.Code == "GOPLS-UNUSEDPARAMS" {
				return &d
			}
		}
		return nil
	}
	inspected := func() bool { return app.vetChecked[file] == src }

	// It is not asked if the user does not want it.
	if def := config.Default().Gopls; def != analysis.GoplsSave || app.Settings.Gopls != analysis.GoplsOff {
		t.Fatalf("gopls is %q by default, and %q here", def, app.Settings.Gopls)
	}
	if !pumpUntil(app, inspected) || found() != nil || analysis.GoplsRunning() {
		t.Fatalf("off: inspected %v, found %v, running %v", inspected(), found(), analysis.GoplsRunning())
	}
	app.executeExCommand("set gopls=always")
	if app.Settings.Gopls != analysis.GoplsOff || !strings.Contains(app.StatusMsg, "off, save, live") {
		t.Fatalf("a mode that there is not: %q, %q", app.Settings.Gopls, app.StatusMsg)
	}

	// For a check at a time: it tells, and is gone.
	app.executeExCommand("set gopls=save")
	if !pumpUntil(app, func() bool { return found() != nil }) {
		t.Fatalf("save: gopls did not tell of the unused parameter: %+v", app.Diagnostics[file])
	}
	if d := found(); d.Severity != analysis.SevInfo || d.Line != 3 || d.Fix == nil || app.problemCount() != 0 {
		t.Errorf("save: a suggestion with a fix, and no problem: %+v, %d problems", d, app.problemCount())
	}
	if analysis.GoplsRunning() {
		t.Error("save: gopls was kept running")
	}

	// Kept running: it tells the same, once.
	app.executeExCommand("set gopls=live")
	if found() != nil {
		t.Error("live: what was found in another way is still shown")
	}
	if !pumpUntil(app, func() bool { return found() != nil }) || !analysis.GoplsRunning() {
		t.Fatalf("live: found %v, running %v", found(), analysis.GoplsRunning())
	}
	n := 0
	for _, d := range app.Diagnostics[file] {
		if strings.HasPrefix(d.Code, "GOPLS-") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("live: told %d times: %+v", n, app.Diagnostics[file])
	}

	// Turned off: it goes, with what it found.
	app.executeExCommand("set gopls=off")
	if found() != nil || analysis.GoplsRunning() {
		t.Errorf("off: found %v, running %v", found(), analysis.GoplsRunning())
	}
}
