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
)

func TestJediInTheEditor(t *testing.T) {
	root := t.TempDir()
	ownSettings(t, filepath.Join(root, ".config.json"))
	t.Setenv("ENAMISI_HISTORY_DIR", filepath.Join(root, ".history"))
	files := map[string]string{
		"shapes.py": "class Base:\n    def area(self):\n        return 0\n\n\nclass Square(Base):\n    def area(self):\n        return 4\n\n    def grow(self, by, twice=False):\n        return by\n",
		"main.py":   "from shapes import Square\n\nsq = Square()\nsq.area()\n\n\ndef run(a):\n    return a + 1\n",
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(root, "main.py")
	app := NewApp(fs.NewOSFS(), 120, 40, OutputCallbacks{Write: func(string) {}}, root)
	app.OpenFile(file)
	app.UseJedi()
	t.Cleanup(analysis.StopJedi)
	buf := app.ActiveBuffer()
	if !pumpUntil(app, func() bool { return analysis.JediReady() || !app.jediStarting }) || !analysis.JediReady() {
		t.Skip("jedi is not installed")
	}

	cursorAt(t, buf, "area()", 0)
	app.GotoDefinition()
	if b := app.ActiveBuffer(); b.FilePath != filepath.Join(root, "shapes.py") || b.Cursor.Line != 6 {
		t.Errorf("gd went to %s %+v: %s", b.FilePath, b.Cursor, app.StatusMsg)
	}
	app.OpenFile(file)

	// Typing.
	buf.Cursor = editor.Pos{Line: 4, Col: 0}
	app.HandleKey("i")
	for _, c := range "sq." {
		app.HandleKey(string(c))
	}
	if app.Overlay != OverlayComplete || len(app.Completions) != 2 || app.Completions[0].Label != "area" {
		t.Fatalf("after a dot: %q %+v", app.Overlay, app.Completions)
	}
	app.HandleKey("g")
	app.HandleKey("\r")
	for _, c := range "1, " {
		app.HandleKey(string(c))
	}
	if buf.Lines[4] != "sq.grow(1, )" {
		t.Fatalf("typed %q", buf.Lines[4])
	}
	app.signatureTip()
	if !pumpUntil(app, func() bool { return app.sigInfo != nil }) || app.sigInfo.Label != "grow(by, twice=False)" || app.sigInfo.Active != 1 {
		t.Errorf("signature %+v", app.sigInfo)
	}
	app.HandleKey("\x1b")

	// Typing on while Jedi thinks.
	defer func(was time.Duration) { completeWithin = was }(completeWithin)
	completeWithin = time.Nanosecond
	buf.Cursor = editor.Pos{Line: 4, Col: len(buf.Lines[4])}
	app.HandleKey("o")
	for _, c := range "sq.ar" {
		app.HandleKey(string(c))
	}
	if !pumpUntil(app, func() bool { return app.Overlay == OverlayComplete }) || len(app.Completions) != 1 || app.Completions[0].Label != "area" {
		t.Errorf("typed on: %q %+v", app.Overlay, app.Completions)
	}
	app.HandleKey("\x1b")
	app.HandleKey("\x1b")
	app.HandleKey("u")

	cursorAt(t, buf, "area()", 0)
	app.OpenFindReferences()
	if !pumpUntil(app, func() bool { return app.Overlay == OverlayRefs }) || len(app.PaletteItems) != 2 {
		t.Errorf("references: %s %+v", app.StatusMsg, app.PaletteItems)
	}
	app.HandleKey("\x1b")

	// Extraction, by its name.
	cursorAt(t, buf, "a + 1", 0)
	anchor := buf.Cursor
	buf.Anchor = &anchor
	buf.Cursor.Col += len("a + 1")
	app.extract("extract-variable", "more")
	if !pumpUntil(app, func() bool { return strings.Contains(buf.Content(), "return more") }) || !strings.Contains(buf.Content(), "    more = a + 1\n") {
		t.Errorf("%s\n%s", app.StatusMsg, buf.Content())
	}
}
