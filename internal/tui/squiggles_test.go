package tui

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/ui"
)

func TestWhatAFindingIsAbout(t *testing.T) {
	line := "\tos.Remove(name) // gone"
	for _, c := range []struct {
		col, endCol int
		want        string
	}{
		{2, 0, "os.Remove"}, // a name, with what it is chosen from
		{5, 0, "Remove"},    // a name
		{11, 0, "("},        // a bracket alone
		{16, 0, ")"},
		{2, 17, "os.Remove(name)"},              // as far as the finding says
		{2, 1 << 20, "os.Remove(name) // gone"}, // one that goes on to other lines
		{0, 0, "os.Remove(name) // gone"},       // no place on the line
		{1, 0, "os.Remove(name) // gone"},       // in the blanks
		{90, 0, "os.Remove(name) // gone"},      // past the end
	} {
		start, end := problemSpan(line, c.col-1, c.endCol-1)
		if got := line[start:end]; got != c.want {
			t.Errorf("a finding at column %d to %d is about %q, want %q", c.col, c.endCol, got, c.want)
		}
	}
	for _, c := range []struct {
		line string
		col  int
		want string
	}{
		{`	fmt.Printf("%d\n", "text")`, 14, "%d"}, // a sign with the name after it
		{"	p := &value{}", 7, "&value"},
		{"	x := -1", 7, "-1"},
		{"	s := \"text\"", 7, "\""},
		{"	имя := 1", 2, "имя"},
	} {
		start, end := problemSpan(c.line, c.col-1, -1)
		if got := c.line[start:end]; got != c.want {
			t.Errorf("a finding at column %d of %q is about %q, want %q", c.col, c.line, got, c.want)
		}
	}
	if start, end := problemSpan("", 0, 0); start != end {
		t.Errorf("a finding on an empty line is about %d to %d", start, end)
	}
}

// What a finding is about is underlined in the code: what is wrong and what may be on every
// line, a suggestion on the line of the cursor; wavy where the terminal draws that.
func TestFindingsAreUnderlined(t *testing.T) {
	was := ui.Undercurl
	defer func() { ui.Undercurl = was }()

	root := t.TempDir()
	ownSettings(t, filepath.Join(root, "settings.json"))
	osfs := fs.NewOSFS()
	file := filepath.Join(root, "main.go")
	_ = osfs.WriteFile(file, "package main\n\nfunc main() {\n\tprintln(missing)\n\tflush()\n\tunused := 1\n}\n")
	var frames []string
	app := NewApp(osfs, 120, 40, OutputCallbacks{Write: func(ansi string) { frames = append(frames, ansi) }}, file)
	frame := func() string {
		app.Diagnostics[file] = []analysis.Diagnostic{
			{Code: "GO-TYPE", Severity: analysis.SevError, Message: "undefined: missing", FilePath: file, Line: 4, Col: 10},
			{Code: "GO-VET-ERRCHECK", Severity: analysis.SevInfo, Message: "the error is not checked", FilePath: file, Line: 5, Col: 2},
			{Code: "GO-VET-UNUSED", Severity: analysis.SevWarning, Message: "unused", FilePath: file, Line: 6, Col: 2, EndCol: 8},
		}
		frames = nil
		app.prevCanvasValid = false // the whole of it, not what changed
		app.Render()
		return strings.Join(frames, "")
	}
	app.Settings.ProblemUnderline = "wavy"
	app.applyTerminal()
	got := frame()
	if !strings.Contains(got, "4:3") || !strings.Contains(got, "58:5:203") || !strings.Contains(got, "58:5:214") {
		t.Fatalf("an error and a warning are not underlined in their colours:\n%q", got)
	}
	if strings.Contains(got, "58:5:244") {
		t.Errorf("a suggestion is underlined away from the cursor")
	}
	for _, c := range []struct{ colour, text string }{{"58:5:203", "missing"}, {"58:5:214", "unused"}} {
		i := strings.Index(got, c.colour)
		text := got[i:]
		text = text[strings.IndexByte(text, 'm')+1:]
		if !strings.HasPrefix(text, c.text) {
			t.Errorf("the underline %s is not under %q but at %q", c.colour, c.text, text[:min(len(text), 20)])
		}
	}
	app.HandleKey("4")
	app.HandleKey("j")
	if got := frame(); !strings.Contains(got, "58:5:244") {
		t.Errorf("a suggestion is not underlined on the line of the cursor:\n%q", got)
	}

	app.Settings.ProblemUnderline = "straight"
	app.applyTerminal()
	got = frame()
	if strings.Contains(got, "4:3") || strings.Contains(got, "58:5") {
		t.Fatalf("a wavy underline is written when a straight one is asked for:\n%q", got)
	}
	if !strings.Contains(got, "\x1b[4;38;5;252mmissing") {
		t.Errorf("there is no straight underline under what is wrong:\n%q", got)
	}

	app.Settings.ProblemUnderline = "off"
	app.applyTerminal()
	if got := frame(); strings.Contains(got, "4:3") || strings.Contains(got, "\x1b[4;38;5;252mmissing") {
		t.Errorf("findings are underlined when that is off:\n%q", got)
	}
	if marks := app.problemMarks("\tprintln(missing)", app.Diagnostics[file][:1], false); marks != nil {
		t.Errorf("there are marks when underlining is off: %v", marks)
	}
}
