package tui

import (
	"os"
	"path/filepath"
	"testing"

	"charm-ide/internal/fs"
	"charm-ide/internal/ui"
	"charm-ide/internal/vimperator"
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
