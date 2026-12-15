package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/platform"
)

// pumpUntil runs what other goroutines have for the UI, until it is so.
func pumpUntil(app *App, what func() bool) bool {
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); {
		if what() {
			return true
		}
		select {
		case fn := <-app.Events:
			fn()
		case <-time.After(10 * time.Millisecond):
		}
	}
	return false
}

func TestClangdInTheEditor(t *testing.T) {
	if platform.ResolveTool("clangd") == "" {
		t.Skip("clangd is not installed")
	}
	root := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	ownSettings(t, filepath.Join(root, ".config.json"))
	t.Setenv("ENAMISI_HISTORY_DIR", filepath.Join(root, ".history"))
	file := filepath.Join(root, "box.c")
	src := strings.Join([]string{
		"struct box { int count; struct box *next; };",
		"static int total;",
		"int add(int first, int second) { return first + second; }",
		"int main(void) {",
		"\tstruct box b = { 1, 0 };",
		"\ttotal = add(b.count, 2) * 3;",
		"\tlong unused;",
		"\t",
		"}", ""}, "\n")
	if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	var screen strings.Builder
	app := NewApp(fs.NewOSFS(), 120, 40, OutputCallbacks{Write: func(s string) { screen.WriteString(s) }}, root)
	app.OpenFile(file)
	app.UseClangd()
	t.Cleanup(analysis.StopClangd)
	buf := app.ActiveBuffer()
	shown := func() string {
		screen.Reset()
		app.prevCanvasValid = false
		app.Render()
		return StripANSI(screen.String())
	}

	if !pumpUntil(app, func() bool { return app.SemDecor[file] != nil }) {
		t.Fatal("no highlighting")
	}
	if toks := app.semTokensFor(file, 5); len(toks) < 3 || toks[0] != (analysis.SemToken{Col: 1, Name: "total", Kind: "global"}) {
		t.Errorf("highlighting: %+v", toks)
	}

	cursorAt(t, buf, "count, 2", 0)
	app.GotoDefinition()
	if buf.Cursor != (editor.Pos{Line: 0, Col: 17}) {
		t.Errorf("gd went to %+v: %s", buf.Cursor, app.StatusMsg)
	}

	// Typing.
	buf.Cursor = editor.Pos{Line: 7, Col: 1}
	app.HandleKey("a")
	for _, c := range "b.next->" {
		app.HandleKey(string(c))
	}
	if app.Overlay != OverlayComplete || len(app.Completions) != 2 {
		t.Fatalf("after an arrow: %q %+v", app.Overlay, app.Completions)
	}
	app.HandleKey("c")
	app.HandleKey("\r")
	for _, c := range " = add(1, " {
		app.HandleKey(string(c))
	}
	if buf.Lines[7] != "\tb.next->count = add(1, )" {
		t.Fatalf("typed %q", buf.Lines[7])
	}
	app.signatureTip()
	if !pumpUntil(app, func() bool { return app.sigInfo != nil }) || app.sigInfo.Label != "int add(int first, int second)" || app.sigInfo.Active != 1 {
		t.Errorf("signature %+v", app.sigInfo)
	}
	app.HandleKey("2")
	app.HandleKey(")")
	app.HandleKey("\x1b")

	// A missing semicolon, and how to mend it. What clangd said of the line while it was typed
	// stays with the line until it has looked at the text as it is: that fix is for another
	// text, and does not apply.
	var fix *analysis.QuickFix
	var mended []string
	if !pumpUntil(app, func() bool {
		for _, d := range app.Diagnostics[file] {
			if d.Fix != nil && strings.Contains(d.Fix.Title, ";") {
				if lines, ok := d.Fix.Apply(buf.Lines); ok {
					fix, mended = d.Fix, lines
				}
			}
		}
		return fix != nil
	}) {
		t.Fatalf("no fix: %+v", app.Diagnostics[file])
	}
	if mended[7] != "\tb.next->count = add(1, 2);" {
		t.Errorf("the fix: %+v", fix)
	}

	cursorAt(t, buf, "add(b", 0)
	app.OpenFindReferences()
	if len(app.PaletteItems) != 3 || !strings.Contains(shown(), "declaration") {
		t.Errorf("references: %+v", app.PaletteItems)
	}
	app.HandleKey("\x1b")

	// Extraction, by its name.
	cursorAt(t, buf, "add(b", 0)
	anchor := buf.Cursor
	buf.Anchor = &anchor
	buf.Cursor.Col += len("add(b.count, 2)")
	app.extract("extract-variable", "sum")
	if !pumpUntil(app, func() bool { return strings.Contains(buf.Content(), "sum * 3") }) || !strings.Contains(buf.Content(), "int sum = add(b.count, 2);") {
		t.Errorf("%s\n%s", app.StatusMsg, buf.Content())
	}
}
