package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/fs"
)

// The field for the new name starts with the old one. Ctrl+U and Ctrl+W empty it, as they do
// the command line: a long name does not have to be deleted letter by letter.
func TestRenameFieldIsEmptiedAtOnce(t *testing.T) {
	root := t.TempDir()
	fp := filepath.Join(root, "main.go")
	src := "package main\n\nfunc aVeryLongNameIndeed() int { return 1 }\n\nfunc main() { _ = aVeryLongNameIndeed() }\n"
	if err := os.WriteFile(fp, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module demo\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, clear := range []string{"\x15", "\x17"} {
		app := NewApp(fs.NewOSFS(), 120, 36, OutputCallbacks{Write: func(string) {}}, root)
		app.OpenFile(fp)
		buf := app.ActiveBuffer()
		buf.Cursor.Line, buf.Cursor.Col = 2, 6
		app.executeExCommand("rename")
		if app.Overlay != OverlayRename || app.RenameQuery != "aVeryLongNameIndeed" {
			t.Fatalf("the field does not start with the old name: overlay %v, %q (%s)", app.Overlay, app.RenameQuery, app.StatusMsg)
		}
		app.HandleKey(clear)
		if app.RenameQuery != "" || app.Overlay != OverlayRename {
			t.Fatalf("%q left %q in the field (overlay %v)", clear, app.RenameQuery, app.Overlay)
		}
		for _, r := range "short" {
			app.HandleKey(string(r))
		}
		app.HandleKey("\r")
		if !pumpUntil(app, func() bool { return strings.Contains(strings.Join(buf.Lines, "\n"), "func short() int") }) {
			t.Fatalf("the function was not renamed: %s\n%s", app.StatusMsg, strings.Join(buf.Lines, "\n"))
		}
		if got := strings.Join(buf.Lines, "\n"); strings.Contains(got, "aVeryLongNameIndeed") || !strings.Contains(got, "_ = short()") {
			t.Fatalf("after the rename:\n%s", got)
		}
		if err := os.WriteFile(fp, []byte(src), 0o644); err != nil { // for the next round
			t.Fatal(err)
		}
	}
}
