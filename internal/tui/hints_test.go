package tui

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/ui"
	"github.com/shabunin/enamisi/internal/vimperator"
)

// A jump hint is drawn over the name it jumps to: in the cell the editor draws that name in,
// after text in any alphabet and with tabs of any width.
func TestJumpHintsAreOverTheirNames(t *testing.T) {
	t.Cleanup(func() { ui.SetRenderSettings("charm", 4) })
	lines := []string{
		"\tfmt.Println(\"привет, мир\", name, other)",
		"\tимя := значение + другое",
		"\tlog.Printf(\"日本語 %d\", count) // 数",
		"\t\tx := '世' + width",
		"plain := ascii(text)",
	}
	for _, tab := range []int{2, 4, 8} {
		ui.SetRenderSettings("charm", tab)
		for _, line := range lines {
			for _, tok := range vimperator.ExtractVisibleCodeTokens(line) {
				if want := byteColToDisplayCol(line, tok.RawCol, tab); tok.DisplayCol != want {
					t.Errorf("tabs of %d, %q: the hint of %q is in cell %d, the name in cell %d", tab, line, tok.Symbol, tok.DisplayCol, want)
				}
			}
		}
	}
	ui.SetRenderSettings("charm", 4)

	// In the editor: the hint of a name that comes after Cyrillic text is where the name is.
	root := t.TempDir()
	fp := filepath.Join(root, "main.go")
	src := "package main\n\nimport \"fmt\"\n\nfunc main() {\n\tname := 1\n\tfmt.Println(\"привет, мир\", name)\n}\n"
	if err := os.WriteFile(fp, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	app := NewApp(fs.NewOSFS(), 120, 36, OutputCallbacks{Write: func(string) {}}, root)
	app.OpenFile(fp)
	app.HandleKey("f")
	if app.Overlay != OverlayVimperator {
		t.Fatalf("f did not show the jump hints: overlay %v", app.Overlay)
	}
	line := "\tfmt.Println(\"привет, мир\", name)"
	found := false
	for _, target := range app.VimpTargets {
		if target.IsCode && target.Symbol == "name" && target.Line == 6 {
			found = true
			if want := byteColToDisplayCol(line, target.CodeCol, 4); target.DisplayCol != want || line[target.CodeCol:target.CodeCol+4] != "name" {
				t.Fatalf("the hint of name is in cell %d, the name in cell %d (byte %d)", target.DisplayCol, want, target.CodeCol)
			}
		}
	}
	if !found {
		t.Fatalf("no hint for name on line 7: %+v", app.VimpTargets)
	}
}

// Going back after a jump puts the cursor where it was: on the line and at the place in it,
// and says where that is.
func TestGoingBackRestoresThePlaceInTheLine(t *testing.T) {
	root := t.TempDir()
	fp := filepath.Join(root, "main.go")
	src := "package main\n\nfunc helper() int { return 1 }\n\nfunc main() {\n\tx := 1 + helper()\n\t_ = x\n}\n"
	if err := os.WriteFile(fp, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module demo\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app := NewApp(fs.NewOSFS(), 120, 36, OutputCallbacks{Write: func(string) {}}, root)
	app.OpenFile(fp)
	buf := app.ActiveBuffer()
	buf.Cursor.Line, buf.Cursor.Col = 5, 10 // on helper, in main
	app.GotoDefinition()
	if buf.Cursor.Line != 2 {
		t.Fatalf("go to definition left the cursor on line %d: %s", buf.Cursor.Line+1, app.StatusMsg)
	}
	app.NavigateBack()
	if buf.Cursor.Line != 5 || buf.Cursor.Col != 10 {
		t.Fatalf("back at line %d, byte %d: want line 6, byte 10", buf.Cursor.Line+1, buf.Cursor.Col)
	}
	if app.StatusMsg != "Back to main.go:6" {
		t.Fatalf("the status line says %q", app.StatusMsg)
	}
	// The line was cut short in the meantime: the cursor is on it, as far as it goes.
	app.GotoDefinition()
	buf.Lines[5] = "\tx := 1"
	app.NavigateBack()
	if buf.Cursor.Line != 5 || buf.Cursor.Col > len(buf.Lines[5]) {
		t.Fatalf("back in a line that was cut: line %d, byte %d of %d", buf.Cursor.Line+1, buf.Cursor.Col, len(buf.Lines[5]))
	}
}
