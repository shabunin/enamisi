package tui

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/ui"
)

const semMainSrc = `package main

import "fmt"

type Shape interface{ Area() float64 }

type Square struct{ Side float64 }

func (s Square) Area() float64 { return s.Side * s.Side }

type Circle struct{ R float64 }

func (c Circle) Area() float64 { return 3 * c.R * c.R }

func main() {
	sq := Square{Side: 2}
	n := sq.Area()
	fmt.Println(n)
}
`

// semApp opens a small Go project whose packages are loaded, as they are in the editor a
// moment after it starts.
func semApp(t *testing.T) (*App, string) {
	t.Helper()
	root := t.TempDir()
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	ownSettings(t, filepath.Join(root, ".enamisi-config.json"))
	t.Setenv("ENAMISI_HISTORY_DIR", filepath.Join(root, ".local-history"))
	osfs := fs.NewOSFS()
	mainPath := filepath.Join(root, "main.go")
	_ = osfs.WriteFile(filepath.Join(root, "go.mod"), "module semdemo\n\ngo 1.24\n")
	_ = osfs.WriteFile(mainPath, semMainSrc)
	app := NewApp(osfs, 120, 40, OutputCallbacks{Write: func(string) {}}, root)
	analysis.WarmGo(osfs, root, []string{mainPath}, nil)
	app.OpenFile(mainPath)
	return app, mainPath
}

// at puts the cursor off bytes into the first occurrence of needle.
func cursorAt(t *testing.T, buf *editor.Buffer, needle string, off int) {
	t.Helper()
	for i, line := range buf.Lines {
		if j := strings.Index(line, needle); j >= 0 {
			buf.Cursor = editor.Pos{Line: i, Col: j + off}
			return
		}
	}
	t.Fatalf("%q is not in the buffer", needle)
}

func TestSemanticNavigation(t *testing.T) {
	app, mainPath := semApp(t)
	buf := app.ActiveBuffer()

	// The method of the variable's type, not the first method with that name.
	cursorAt(t, buf, "sq.Area()", 3)
	app.GotoDefinition()
	if got := app.ActiveBuffer().Cursor.Line + 1; got != 9 {
		t.Errorf("gd on sq.Area() went to line %d, want 9 (Square.Area): %s", got, app.StatusMsg)
	}

	cursorAt(t, buf, "sq.Area()", 3)
	app.OpenFindReferences()
	if app.Overlay != OverlayRefs || len(app.PaletteItems) != 2 {
		t.Errorf("references to Square.Area: %d, want its declaration and one use: %+v", len(app.PaletteItems), app.PaletteItems)
	}
	app.Overlay = OverlayNone

	cursorAt(t, buf, "sq.Area()", 0)
	app.GotoTypeDefinition()
	if got := app.ActiveBuffer().Cursor.Line + 1; got != 7 || app.ActiveFile != mainPath {
		t.Errorf("type definition of sq went to line %d, want 7 (Square)", got)
	}

	cursorAt(t, buf, "fmt.Println", 4)
	app.ShowHoverDocs()
	if app.Overlay != OverlayHover || app.HoverDoc == nil || !strings.Contains(app.HoverDoc.Signature, "func Println(a ...any)") {
		t.Errorf("hover on fmt.Println: %+v", app.HoverDoc)
	}
}

func TestSemanticCompletionAddsImport(t *testing.T) {
	app, _ := semApp(t)
	buf := app.ActiveBuffer()
	cursorAt(t, buf, "fmt.Println(n)", 0)
	buf.Cursor.Col = len(buf.Lines[buf.Cursor.Line])
	app.HandleKey("o")
	for _, r := range "sq." {
		app.HandleKey(string(r))
	}
	// The dot alone opens the list of members.
	var labels []string
	for _, c := range app.Completions {
		labels = append(labels, c.Label)
	}
	if app.Overlay != OverlayComplete || strings.Join(labels, " ") != "Side Area" {
		t.Fatalf("members of sq: %v (%s)", labels, app.StatusMsg)
	}
	app.HandleKey("\x1b")
	app.HandleKey("\x1b")

	app.Settings.AutoComplete = false
	app.HandleKey("o")
	for _, r := range "sq." {
		app.HandleKey(string(r))
	}
	if app.Overlay != OverlayNone {
		t.Errorf("the list opened although auto_complete is off")
	}
	app.HandleKey("\x1b")
	app.HandleKey("u")
	app.Settings.AutoComplete = true

	app.HandleKey("o")
	for _, r := range "_ = strings.ToUp" {
		app.HandleKey(string(r))
	}
	app.TriggerAutocomplete()
	if app.Overlay != OverlayComplete || len(app.Completions) == 0 || app.Completions[0].Label != "ToUpper" || app.Completions[0].AddImport != "strings" {
		t.Fatalf("completions of an unimported package: %+v", app.Completions)
	}
	app.HandleKey("\r")
	got := buf.Content()
	if !strings.Contains(got, "import (\n\t\"fmt\"\n\t\"strings\"\n)") || !strings.Contains(got, "_ = strings.ToUpper()") {
		t.Errorf("after accepting:\n%s", got)
	}
	if line := buf.Lines[buf.Cursor.Line]; !strings.HasSuffix(line[:buf.Cursor.Col], "ToUpper(") {
		t.Errorf("cursor is not between the parentheses: %q col %d", line, buf.Cursor.Col)
	}
}

func TestSemanticDecorAndSignature(t *testing.T) {
	app, mainPath := semApp(t)
	buf := app.ActiveBuffer()
	d := app.SemDecor[mainPath]
	if d == nil {
		t.Fatal("no semantic decoration for the open file")
	}
	kinds := map[string]string{}
	for _, toks := range d.tokens {
		for _, tok := range toks {
			kinds[tok.Name] = tok.Kind
		}
	}
	if kinds["Square"] != "type" || kinds["Shape"] != "interface" || kinds["Area"] != "method" || kinds["Side"] != "field" || kinds["fmt"] != "package" {
		t.Errorf("token kinds: %v", kinds)
	}
	cursorAt(t, buf, "n := sq.Area()", 0)
	if hint := d.hints[buf.Cursor.Line]; hint != "n float64" {
		t.Errorf("hint for n: %q (%v)", hint, d.hints)
	}
	if plain := ui.StripANSI(app.RenderFrame()); !strings.Contains(plain, "‣ n float64") {
		t.Errorf("the type hint is not on screen:\n%s", plain)
	}
	app.Settings.InlayHints = false
	if plain := ui.StripANSI(app.RenderFrame()); strings.Contains(plain, "‣ n float64") {
		t.Error("the type hint is shown although the setting is off")
	}

	buf.Cursor.Col = len(buf.Lines[buf.Cursor.Line])
	app.HandleKey("o")
	for _, r := range `fmt.Printf("%d", ` {
		app.HandleKey(string(r))
	}
	// It is asked for a moment after the key, in the background.
	pumpUntil(app, func() bool { return app.signatureTip() != nil })
	sig := app.signatureTip()
	if sig == nil || !strings.Contains(sig.Label, "Printf(format string, a ...any)") || sig.Active != 1 {
		t.Fatalf("signature tip: %+v", sig)
	}
	if plain := ui.StripANSI(app.RenderFrame()); !strings.Contains(plain, "Printf(format string, a ...any)") {
		t.Errorf("the signature is not on screen:\n%s", plain)
	}
	app.HandleKey("\x1b")
	if app.signatureTip() != nil {
		t.Error("the signature tip stays after leaving insert mode")
	}
}

func TestGoRefactoringCommands(t *testing.T) {
	app, mainPath := semApp(t)
	buf := app.ActiveBuffer()

	// Circle is used by nothing but its own method: it goes, with the method.
	cursorAt(t, buf, "type Circle", 5)
	app.executeExCommand("safe-delete")
	if got := buf.Content(); strings.Contains(got, "Circle") {
		t.Fatalf("after :safe-delete (%s):\n%s", app.StatusMsg, got)
	}
	// Square is used: the uses are listed instead.
	cursorAt(t, buf, "type Square", 5)
	app.executeExCommand("safe-delete")
	if app.Overlay != OverlayRefs || len(app.PaletteItems) == 0 || !strings.Contains(buf.Content(), "type Square") {
		t.Fatalf("after :safe-delete of a used type: overlay %v, %d refs (%s)", app.Overlay, len(app.PaletteItems), app.StatusMsg)
	}
	app.Overlay = OverlayNone

	cursorAt(t, buf, "n := sq.Area()", 0)
	app.executeExCommand("inline")
	if got := buf.Content(); !strings.Contains(got, "\tfmt.Println(sq.Area())\n") || strings.Contains(got, "n :=") {
		t.Fatalf("after :inline (%s):\n%s", app.StatusMsg, got)
	}

	cursorAt(t, buf, "type Square", 5)
	app.executeExCommand("implement fmt.Stringer")
	if got := buf.Content(); !strings.Contains(got, "// String implements fmt.Stringer.\nfunc (s Square) String() string {") {
		t.Fatalf("after :implement (%s):\n%s", app.StatusMsg, got)
	}

	cursorAt(t, buf, "func (s Square) Area", 16)
	app.executeExCommand("move shapes.go")
	moved, err := app.FS.ReadFile(filepath.Join(filepath.Dir(mainPath), "shapes.go"))
	if err != nil || !strings.Contains(moved, "package main\n\nfunc (s Square) Area() float64") || strings.Contains(buf.Content(), "func (s Square) Area") {
		t.Fatalf("after :move (%s): %v\n%s", app.StatusMsg, err, moved)
	}

	// The menu offers what applies where the cursor is.
	cursorAt(t, buf, "type Square", 5)
	var ids []string
	for _, act := range app.refactoringActions(buf) {
		ids = append(ids, act.ID)
	}
	if got := strings.Join(ids, " "); got != "go-implement go-extract-interface go-move go-safe-delete" {
		t.Errorf("refactorings offered on a type: %s", got)
	}
}

// A file changed by another program is taken in without a save or a manual refresh.
func TestExternalChangeIsNoticed(t *testing.T) {
	app, mainPath := semApp(t)
	root := filepath.Dir(mainPath)
	other := filepath.Join(root, "other.go")
	if err := app.FS.WriteFile(other, "package main\n\nfunc Extra() int { return 1 }\n"); err != nil {
		t.Fatal(err)
	}
	if len(app.Index.ByName["Extra"]) != 0 {
		t.Fatal("the new file is known before the change is reported")
	}
	app.onProjectChanged(root, []string{other})
	if len(app.Index.ByName["Extra"]) != 1 {
		t.Errorf("Extra is not in the index after the change was reported: %v", app.Index.ByName["Extra"])
	}

	// The open file, rewritten on disk, is reloaded; and the Go engine sees the new content.
	next := strings.Replace(semMainSrc, "fmt.Println(n)", "fmt.Println(n, Extra())", 1)
	if err := app.FS.WriteFile(mainPath, next); err != nil {
		t.Fatal(err)
	}
	app.onProjectChanged(root, []string{mainPath})
	buf := app.ActiveBuffer()
	if !strings.Contains(buf.Content(), "Extra()") {
		t.Fatalf("the open buffer was not reloaded: %s", app.StatusMsg)
	}
	cursorAt(t, buf, "Extra()", 0)
	app.GotoDefinition()
	if app.ActiveFile != other {
		t.Errorf("gd on Extra went to %s (%s)", app.ActiveFile, app.StatusMsg)
	}
	for _, d := range app.Diagnostics[mainPath] {
		if d.Severity == analysis.SevError {
			t.Errorf("unexpected error: %+v", d)
		}
	}
}

// `:signature` offers the parameters there are in the command line, where they can be edited, and
// changes every call, also in buffers with unsaved edits.
func TestChangeSignatureCommand(t *testing.T) {
	app, mainPath := semApp(t)
	other := filepath.Join(filepath.Dir(mainPath), "other.go")
	if err := app.FS.WriteFile(other, "package main\n\nfunc scale(n int) int { return n }\n\nvar x = scale(1)\n"); err != nil {
		t.Fatal(err)
	}
	app.OpenFile(other)
	buf := app.ActiveBuffer()
	buf.Lines = append(buf.Lines[:len(buf.Lines)-1], "", "var unsaved = scale(2)", "")
	buf.Dirty = true

	cursorAt(t, buf, "func scale", 6)
	app.executeExCommand("signature")
	if app.Overlay != OverlayExCmd || app.OverlayQuery != "signature (n int)" {
		t.Fatalf("command line: %q (%s)", app.OverlayQuery, app.StatusMsg)
	}
	for _, key := range []string{",", " ", "by int = 10", "\x1b[H", "\x1b[F", "\x1b[D", "\x7f", "\x7f", "3", "0", "\r"} {
		app.HandleKey(key)
	}
	want := "package main\n\nfunc scale(n int, by int) int { return n }\n\nvar x = scale(1, 30)\n\nvar unsaved = scale(2, 30)\n"
	if got := buf.Content(); got != want {
		t.Fatalf("after :signature (%s):\n%s", app.StatusMsg, got)
	}
	if disk, _ := app.FS.ReadFile(other); strings.Contains(disk, "unsaved") || !buf.Dirty {
		t.Error("unsaved edits were saved")
	}
}

// Selected code becomes a function from the command line and from the menu of actions.
func TestExtractCommands(t *testing.T) {
	app, mainPath := semApp(t)
	file := filepath.Join(filepath.Dir(mainPath), "other.go")
	src := "package main\n\nfunc scale(n int) int {\n\tm := n * 2\n\tm += 5\n\treturn m\n}\n"
	if err := app.FS.WriteFile(file, src); err != nil {
		t.Fatal(err)
	}
	app.OpenFile(file)
	buf := app.ActiveBuffer()
	keys := func(list ...string) {
		for _, k := range list {
			app.HandleKey(k)
		}
	}
	cursorAt(t, buf, "m := n", 0)
	keys("V", "j", ":", "extract-function x-y", "\r")
	if !strings.Contains(app.StatusMsg, "valid Go identifier") || buf.Content() != src || buf.Anchor == nil {
		t.Fatalf("with a bad name (%s):\n%s", app.StatusMsg, buf.Content())
	}
	keys(":", "extract-function double", "\r")
	want := "package main\n\nfunc scale(n int) int {\n\tm := double(n)\n\treturn m\n}\n\nfunc double(n int) int {\n\tm := n * 2\n\tm += 5\n\treturn m\n}\n"
	if got := buf.Content(); got != want {
		t.Fatalf("after :extract-function (%s):\n%s", app.StatusMsg, got)
	}
	if buf.Anchor != nil || app.Vim.Mode != editor.VimNormal || buf.Cursor.Line != 3 {
		t.Errorf("selection %v, mode %v, cursor %v", buf.Anchor, app.Vim.Mode, buf.Cursor)
	}

	cursorAt(t, buf, "n * 2", 0)
	keys("v", "l", "l", "l", "l", "\r")
	for i, act := range app.CodeActionCtx.Actions {
		if act.ID == "go-extract-variable" {
			app.CodeActionIdx = i
		}
	}
	keys("\r", "twice", "\r")
	if got := buf.Content(); !strings.Contains(got, "\ttwice := n * 2\n\tm := twice\n") {
		t.Fatalf("after extracting a variable (%s):\n%s", app.StatusMsg, got)
	}
}

func TestDocsShowADeclarationLineByLine(t *testing.T) {
	app, _ := semApp(t)
	cursorAt(t, app.ActiveBuffer(), "Square struct", 0)
	app.ShowHoverDocs()
	if app.Overlay != OverlayHover || app.HoverDoc == nil {
		t.Fatalf("no docs: %s", app.StatusMsg)
	}
	// Each line of the struct has a row of its own inside the frame, and so has its size.
	shown := ui.StripANSI(app.RenderFrame())
	for _, row := range []string{`│ type Square struct \{ +│`, `│ +Side float64 +│`, `│ \} +│`, `│ // 8 bytes +│`, `│ Package: main `} {
		if !regexp.MustCompile(row).MatchString(shown) {
			t.Errorf("no row %q for %q", row, app.HoverDoc.Signature)
		}
	}
	// A long declaration is cut, but not what is said of it.
	var long []string
	for i := range 30 {
		long = append(long, "\tf"+strconv.Itoa(i)+" int")
	}
	rows := hoverSignatureRows("type T struct {\n"+strings.Join(long, "\n")+"\n}\n// here: T[int]\n// 240 bytes", 10)
	if len(rows) != 10 || rows[0] != "type T struct {" || rows[1] != "    f0 int" || rows[7] != "    …" || rows[8] != "// here: T[int]" || rows[9] != "// 240 bytes" {
		t.Errorf("%d rows: %q", len(rows), rows)
	}
}
