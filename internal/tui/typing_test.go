package tui

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/vcs"
)

// The tests look at what a key did as soon as it is handled, on machines of any speed and under
// the race detector: no file is too slow for them, unless a test says so.
func init() {
	slowAnalysis, slowGoCheck, slowRefresh = time.Hour, time.Hour, time.Hour
}

// heavy makes every file too slow to analyze at each key, until the test ends.
func heavy(t *testing.T) {
	t.Helper()
	was, pause := slowAnalysis, analysisPause
	slowAnalysis, analysisPause = 0, 20*time.Millisecond
	t.Cleanup(func() { slowAnalysis, analysisPause = was, pause })
}

func errorsOf(app *App, fp string) (n int) {
	for _, d := range app.Diagnostics[fp] {
		if d.Severity == analysis.SevError {
			n++
		}
	}
	return n
}

// A file that takes long to analyze is not analyzed at each key that is typed in it: once when
// typing pauses, and before the next command that is not a change.
func TestHeavyFileIsAnalyzedWhenTypingPauses(t *testing.T) {
	root := t.TempDir()
	fp := filepath.Join(root, "main.go")
	src := "package main\n\nfunc main() {\n}\n"
	if err := os.WriteFile(fp, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module demo\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app := NewApp(fs.NewOSFS(), 120, 36, OutputCallbacks{Write: func(string) {}}, root)
	app.OpenFile(fp)
	heavy(t)
	typeAll := func(s string) {
		for _, r := range s {
			app.HandleKey(string(r))
		}
	}
	app.HandleKey("G")
	app.HandleKey("O")
	typeAll("x") // the first change is analyzed, and found slow
	if !app.heavyFiles[fp] {
		t.Fatal("the file is not held for a heavy one")
	}
	outline := len(app.Index.ByFile[fp])
	typeAll(" := (")
	if app.analysisPending != fp {
		t.Fatal("no analysis is waiting for typing to pause")
	}
	if n := errorsOf(app, fp); n != 0 {
		t.Fatalf("%d errors are shown of text that is being typed: it was analyzed at a key", n)
	}
	// Typing pauses: the analysis is done by itself.
	if !pumpUntil(app, func() bool { return app.analysisPending == "" }) {
		t.Fatal("the analysis was never done")
	}
	// The check of a heavy file is done in the background, and its answer comes a moment later.
	if !pumpUntil(app, func() bool { return errorsOf(app, fp) > 0 }) {
		t.Fatal("after the pause the unfinished line is not reported")
	}
	// A command that is not a change has the analysis done before it.
	app.HandleKey("\x1b")
	app.HandleKey("d")
	app.HandleKey("d")
	app.HandleKey("G")
	app.HandleKey("o")
	typeAll("func more() {}")
	app.HandleKey("\x1b")
	if app.analysisPending != fp {
		t.Fatal("nothing waits after more typing")
	}
	app.HandleKey("G") // a key that only moves the cursor a step would not wait
	if app.analysisPending != "" {
		t.Fatal("a command found the analysis still waiting")
	}
	if n := errorsOf(app, fp); n != 0 {
		t.Fatalf("%d errors of a file that has none: %+v", n, app.Diagnostics[fp])
	}
	if got := len(app.Index.ByFile[fp]); got != outline+1 {
		t.Fatalf("the outline has %d names, want %d", got, outline+1)
	}
	if !strings.Contains(app.readCurrentContent(fp), "func more() {}") {
		t.Fatal("the text typed is not in the buffer")
	}
	// With nothing slow about it any more, the file is analyzed at each key again.
	slowAnalysis = time.Hour
	app.HandleKey("o")
	typeAll("y")
	app.HandleKey("\x1b")
	app.HandleKey("G")
	if app.heavyFiles[fp] {
		t.Fatal("a file that became quick is still held for a heavy one")
	}
}

// Ctrl+V selects a rectangle: the editor draws it, says so, and puts what is typed after I on
// every line of it, as one change.
func TestBlockModeInTheEditor(t *testing.T) {
	root := t.TempDir()
	fp := filepath.Join(root, "notes.txt")
	if err := os.WriteFile(fp, []byte("alpha\nbeta\ngamma\ndelta\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var screen strings.Builder
	app := NewApp(fs.NewOSFS(), 120, 36, OutputCallbacks{Write: func(s string) { screen.WriteString(s) }}, root)
	app.OpenFile(fp)
	for _, k := range []string{"l", "\x16", "j", "j", "l"} {
		app.HandleKey(k)
	}
	if app.VimMode != "V-BLOCK" {
		t.Fatalf("mode %q after Ctrl+V", app.VimMode)
	}
	if !strings.Contains(screen.String(), "V-BLOCK") {
		t.Error("the screen does not say V-BLOCK")
	}
	block, ok := app.Vim.Block(app.ActiveBuffer())
	if !ok || block.Top != 0 || block.Bottom != 2 || block.Left != 1 || block.Right != 3 {
		t.Fatalf("block %+v %v", block, ok)
	}
	for i, want := range [][2]int{{1, 3}, {1, 3}, {1, 3}, {-1, -1}} {
		if s, e := blockSelection(block, app.ActiveBuffer().Lines[i], i); s != want[0] || e != want[1] {
			t.Errorf("line %d is drawn selected from %d to %d, want %v", i, s, e, want)
		}
	}
	for _, k := range []string{"I", "-", ">", "\x1b"} {
		app.HandleKey(k)
	}
	if got, want := app.ActiveBuffer().Content(), "a->lpha\nb->eta\ng->amma\ndelta\n"; got != want {
		t.Fatalf("after I:\n got %q\nwant %q", got, want)
	}
	app.HandleKey("u")
	if got, want := app.ActiveBuffer().Content(), "alpha\nbeta\ngamma\ndelta\n"; got != want {
		t.Fatalf("after one undo:\n got %q\nwant %q", got, want)
	}
}

// The recovery copy of a large buffer is written in the background while the editor is in use.
// It is the same copy as one written at once, a save takes it away for good even while it is
// being written, and an older copy never takes the place of a newer one.
func TestRecoveryCopyOfALargeBuffer(t *testing.T) {
	root := t.TempDir()
	fp := filepath.Join(root, "big.txt")
	if err := os.WriteFile(fp, []byte(strings.Repeat("0123456789abcdef\n", bigRecovery/16)), 0o644); err != nil {
		t.Fatal(err)
	}
	app := NewApp(fs.NewOSFS(), 120, 36, OutputCallbacks{Write: func(string) {}}, root)
	app.OpenFile(fp)
	stored := func() string {
		data, err := os.ReadFile(recoveryPath(fp))
		if err != nil {
			return ""
		}
		var rec recoveryFile
		if json.Unmarshal(data, &rec) != nil {
			t.Fatal("the recovery copy is not whole")
		}
		return rec.Content
	}
	typeKeys := func(ks ...string) {
		for _, k := range ks {
			app.HandleKey(k)
		}
	}
	typeKeys("i", "o", "n", "e", "\x1b")
	app.WriteRecoverySoon()
	if !app.recBusy[fp] {
		t.Fatal("the copy of a large buffer was not left to the background")
	}
	if !pumpUntil(app, func() bool { return !app.recBusy[fp] }) {
		t.Fatal("the copy was never written")
	}
	if got := stored(); got != app.ActiveBuffer().Content() {
		t.Fatalf("the copy holds %d bytes, the buffer %d", len(got), len(app.ActiveBuffer().Content()))
	}
	// Saved while a copy is being written: no copy is left behind.
	typeKeys("i", "t", "w", "o", "\x1b")
	app.WriteRecoverySoon()
	typeKeys(":", "w", "\r")
	if app.ActiveBuffer().Dirty {
		t.Fatalf("not saved: %s", app.StatusMsg)
	}
	pumpUntil(app, func() bool { return !app.recBusy[fp] })
	if got := stored(); got != "" {
		t.Fatalf("a recovery copy of %d bytes is left of a file that was saved", len(got))
	}
	// A copy written at once, as when the terminal is gone, is not replaced by an older one
	// that the background was still writing.
	typeKeys("i", "3", "\x1b")
	app.WriteRecoverySoon()
	typeKeys("i", "4", "\x1b")
	app.WriteRecovery()
	newest := app.ActiveBuffer().Content()
	pumpUntil(app, func() bool { return !app.recBusy[fp] })
	if got := stored(); got != newest {
		t.Fatal("the newest copy was replaced by an older one")
	}
}

// When typing pauses, the outline of a heavy Go file is worked out in the background, and taken
// only if the text is still the same: what was worked out of older text is dropped.
func TestPausedOutlineIsOfTheTextAsItIs(t *testing.T) {
	root := t.TempDir()
	fp := filepath.Join(root, "main.go")
	if err := os.WriteFile(fp, []byte("package main\n\nfunc main() {\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module demo\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app := NewApp(fs.NewOSFS(), 120, 36, OutputCallbacks{Write: func(string) {}}, root)
	app.OpenFile(fp)
	heavy(t)
	analysisPause = time.Hour // the pause is made by the test
	typeAll := func(s string) {
		for _, r := range s {
			app.HandleKey(string(r))
		}
	}
	outline := func() string {
		var names []string
		for _, s := range app.Index.ByFile[fp] {
			names = append(names, s.Name)
		}
		return strings.Join(names, " ")
	}
	pump := func() { // what the background has sent by now, and a little later
		for end := time.Now().Add(300 * time.Millisecond); time.Now().Before(end); {
			select {
			case fn := <-app.Events:
				fn()
			case <-time.After(5 * time.Millisecond):
			}
		}
	}
	app.HandleKey("G")
	app.HandleKey("o")
	typeAll("func added() {}")
	if app.analysisPending != fp || strings.Contains(outline(), "added") {
		t.Fatalf("the analysis was not put off: pending %q, outline %q", app.analysisPending, outline())
	}

	// Typing goes on before the answer is there: it is of older text, and is not taken.
	app.settleWhenPaused(fp, app.analysisSeq)
	typeAll("\rfunc more() {}")
	pump()
	if app.analysisPending != fp || strings.Contains(outline(), "added") {
		t.Fatalf("an outline of older text was taken: pending %q, outline %q", app.analysisPending, outline())
	}

	// Typing pauses for good: the answer is taken, without a key or a command.
	app.settleWhenPaused(fp, app.analysisSeq)
	if !pumpUntil(app, func() bool { return app.analysisPending == "" }) {
		t.Fatal("the outline was never taken")
	}
	if got := outline(); got != "main added more" {
		t.Fatalf("outline %q, want main added more", got)
	}

	// A command that comes before the answer does the analysis at once, and the answer that
	// comes after it changes nothing.
	typeAll("\rfunc last() {}")
	app.settleWhenPaused(fp, app.analysisSeq)
	app.HandleKey("\x1b")
	app.HandleKey("G")
	if got := outline(); app.analysisPending != "" || got != "main added more last" {
		t.Fatalf("after a command: pending %q, outline %q", app.analysisPending, got)
	}
	pump()
	if got := outline(); got != "main added more last" {
		t.Fatalf("after the late answer: outline %q", got)
	}
}

// A Go package whose check took long once is checked in the background, when typing pauses. Once
// its check is quick again, it is checked at each key again: the first check of a package is
// slower than the others, and that must not last for the session.
func TestSlowGoPackageComesBack(t *testing.T) {
	was := slowGoCheck
	t.Cleanup(func() { slowGoCheck = was })
	root := t.TempDir()
	fp := filepath.Join(root, "main.go")
	if err := os.WriteFile(fp, []byte("package main\n\nfunc main() {\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module demo\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app := NewApp(fs.NewOSFS(), 120, 36, OutputCallbacks{Write: func(string) {}}, root)
	app.OpenFile(fp)

	// How long a check took moves the package one way or the other, and not in between.
	slowGoCheck = 10 * time.Millisecond
	for _, step := range []struct {
		took time.Duration
		slow bool
	}{{4 * time.Millisecond, false}, {7 * time.Millisecond, false}, {11 * time.Millisecond, true},
		{7 * time.Millisecond, true}, {4 * time.Millisecond, false}, {7 * time.Millisecond, false}} {
		app.goCheckTook(root, step.took)
		if app.slowGoDirs[root] != step.slow {
			t.Fatalf("after a check of %v: slow %v, want %v", step.took, app.slowGoDirs[root], step.slow)
		}
	}

	// A slow package is not checked at a key: the error is there once typing pauses.
	slowGoCheck = time.Hour // no check is slow from here on, on any machine
	app.slowGoDirs = map[string]bool{root: true}
	app.HandleKey("G")
	app.HandleKey("O")
	app.HandleKey("x")
	if n := errorsOf(app, fp); n != 0 {
		t.Fatalf("%d errors at once in a package that is checked in the background", n)
	}
	if !pumpUntil(app, func() bool { return errorsOf(app, fp) > 0 }) {
		t.Fatal("the background check never answered")
	}
	// That check was quick: the package is checked at each key again.
	if app.slowGoDirs[root] {
		t.Fatal("the package is still held for a slow one after a quick check")
	}
	app.HandleKey("\x7f")
	if n := errorsOf(app, fp); n != 0 {
		t.Fatalf("%d errors after the name was deleted: the key was not checked at once", n)
	}
	app.HandleKey("y")
	if n := errorsOf(app, fp); n == 0 {
		t.Fatal("no error at once after another name was typed")
	}
}

// After typing in a heavy file, a key that only moves the cursor does not wait for the analysis
// that was put off: it is done in the background when typing has paused. A command does wait,
// and so does a key that another key waits for, whatever it is by itself.
func TestCursorKeyDoesNotWaitForAnalysis(t *testing.T) {
	root := t.TempDir()
	fp := filepath.Join(root, "main.go")
	if err := os.WriteFile(fp, []byte("package main\n\nfunc main() {\n}\n\nfunc other() {\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module demo\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app := NewApp(fs.NewOSFS(), 120, 36, OutputCallbacks{Write: func(string) {}}, root)
	app.OpenFile(fp)
	heavy(t)
	outline := func() int { return len(app.Index.ByFile[fp]) }
	n := 0
	typeFunc := func() { // a new function at the end of the file, and back to NORMAL
		n++
		app.HandleKey("G")
		app.HandleKey("o")
		for _, r := range fmt.Sprintf("func more%d() {}", n) {
			app.HandleKey(string(r))
		}
		app.HandleKey("\x1b")
		if app.analysisPending != fp {
			t.Fatalf("nothing waits after typing function %d", n)
		}
	}
	app.HandleKey("G")
	app.HandleKey("O")
	app.HandleKey("x") // the first change is analyzed, and found slow
	app.HandleKey("\x7f")
	app.HandleKey("\x1b")
	before := outline()

	typeFunc()
	before = outline()
	for _, k := range []string{"k", "j", "h", "l", "w", "b", "0", "$", "\x1b[A", "3", "k", "\x1b", "i", "\x1b", ":"} {
		app.HandleKey(k)
		if app.analysisPending != fp || outline() != before {
			t.Fatalf("the key %q waited for the analysis: pending %q, outline %d, was %d", k, app.analysisPending, outline(), before)
		}
	}
	// A key typed in the command line is not a key of the text, and waits.
	app.HandleKey("\x1b")
	if app.analysisPending != "" || outline() != before+1 {
		t.Fatalf("leaving the command line: pending %q, outline %d, want %d", app.analysisPending, outline(), before+1)
	}
	// Typing has paused: the analysis is done by itself, without a key that waits for it.
	typeFunc()
	before = outline()
	app.HandleKey("k")
	if !pumpUntil(app, func() bool { return app.analysisPending == "" }) {
		t.Fatal("the analysis was never done")
	}
	if got := outline(); got != before+1 {
		t.Fatalf("the outline has %d names after the pause, want %d", got, before+1)
	}

	// A command waits, and a key that begins one.
	for _, k := range []string{"G", "n", "K", "g", "z", "d", "q", "\"", "m", "f", " ", "]", "v"} {
		typeFunc()
		before = outline()
		app.HandleKey(k)
		if app.analysisPending != "" {
			t.Fatalf("the key %q did not wait for the analysis", k)
		}
		if got := outline(); got != before+1 {
			t.Fatalf("after the key %q the outline has %d names, want %d", k, got, before+1)
		}
		app.HandleKey("\x1b")
		app.HandleKey("\x1b")
		app.Overlay, app.PendingLeader, app.foldPending, app.macroPending, app.macroRec = OverlayNone, "", false, 0, 0
		app.Vim.ClearPending()
		app.Vim.Mode, app.VimMode = editor.VimNormal, editor.VimNormal
		app.Focus = "editor"
	}

	// A key that another key waits for is a part of a command: j after g scrolls a page, after
	// d it deletes lines, after z it is for a fold. None of them is reached with the analysis
	// still waiting, as the key before it waited.
	for _, first := range []string{"g", "z", "d", "q", "\"", "m"} {
		typeFunc()
		app.HandleKey(first)
		if app.analysisPending != "" {
			t.Fatalf("after %q the analysis still waits", first)
		}
		if app.onlyMovesCursor("j") {
			t.Fatalf("j after %q is held for a key that only moves the cursor", first)
		}
		app.HandleKey("\x1b")
		app.HandleKey("\x1b")
		app.Overlay, app.PendingLeader, app.foldPending, app.macroPending, app.macroRec = OverlayNone, "", false, 0, 0
		app.Vim.ClearPending()
		app.Vim.Mode, app.VimMode = editor.VimNormal, editor.VimNormal
	}
	// A key that changes the text, or that may, is not one that only moves the cursor.
	for _, k := range []string{"x", "u", "p", "P", ".", "J", "D", "C", "s", "r", "~", "\x12", "G", "%", "\r", "\t"} {
		if app.onlyMovesCursor(k) {
			t.Fatalf("%q is held for a key that only moves the cursor", k)
		}
	}
	// In another panel, or with a list open, j is not a key of the text.
	app.Focus = "outline"
	if app.onlyMovesCursor("j") {
		t.Fatal("j in the outline is held for a key that only moves the cursor in the text")
	}
	app.Focus = "editor"
	app.Vim.Mode = editor.VimVisual
	if app.onlyMovesCursor("j") {
		t.Fatal("j in VISUAL mode is held for a key that only moves the cursor")
	}
}

// The lines of a text in no language that is known here are not joined into one text at a key:
// nothing reads it, and in a large file the joining was most of what a key cost. Not for Git
// either, which marks the lines that changed in a file it has a version of: it compares the
// lines as they are.
func TestTextOfNoLanguageIsNotJoinedAtAKey(t *testing.T) {
	root := t.TempDir()
	plain, tracked, code := filepath.Join(root, "notes.txt"), filepath.Join(root, "kept.txt"), filepath.Join(root, "main.go")
	for _, f := range []string{plain, tracked} {
		if err := os.WriteFile(f, []byte(strings.Repeat("a line of text\n", 50)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(code, []byte("package main\n\nfunc main() {\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module demo\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "kept.txt"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "kept"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("git %v: %v (%s)", args, err, out)
		}
	}
	app := NewApp(fs.NewOSFS(), 120, 36, OutputCallbacks{Write: func(string) {}}, root)
	typeIn := func(fp string) *editor.Buffer {
		app.OpenFile(fp)
		app.HandleKey("G")
		app.HandleKey("o")
		for _, r := range "more" {
			app.HandleKey(string(r))
		}
		if app.panicCount != 0 {
			t.Fatalf("internal error in %s: %s", fp, app.StatusMsg)
		}
		buf := app.ActiveBuffer()
		if buf == nil || buf.FilePath != fp || !strings.Contains(strings.Join(buf.Lines, "\n"), "more") {
			t.Fatalf("%s: the text typed is not in its buffer", fp)
		}
		return buf
	}
	if buf := typeIn(plain); buf.ContentJoined() {
		t.Fatal("the lines of a text that nothing reads were joined at a key")
	}
	if len(app.GitSigns[plain]) != 0 || len(app.Diagnostics[plain]) != 0 {
		t.Fatalf("signs %v and problems %v of a text that has none", app.GitSigns[plain], app.Diagnostics[plain])
	}
	app.HandleKey("\x1b")
	if buf := typeIn(tracked); buf.ContentJoined() {
		t.Fatal("the lines of a file that Git has a version of were joined at a key")
	}
	// The file ended with a line break: the empty line after it, and the one typed, are new.
	if got := app.GitSigns[tracked]; len(got) != 2 || got[51] != vcs.SignAdded || got[52] != vcs.SignAdded {
		t.Fatalf("the lines added to a file that Git has a version of are marked as %v", got)
	}
	app.HandleKey("\x1b")
	if buf := typeIn(code); !buf.ContentJoined() || errorsOf(app, code) == 0 {
		t.Fatalf("a Go file was not analyzed at a key: %d errors", errorsOf(app, code))
	}
}

// What is known of the lines of a file stays with them while a newer analysis is waited for:
// with a new line above, the problems, the outline, what can be run and the changed lines are
// one line further down at once, not when typing has paused.
func TestFindingsMoveWithTheirLines(t *testing.T) {
	root := t.TempDir()
	fp := filepath.Join(root, "main.go")
	committed := "package main\n\nfunc helper() int {\n\treturn 1\n}\n\nfunc main() {\n\t_ = helper()\n}\n"
	if err := os.WriteFile(fp, []byte(committed), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module demo\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("git %v: %v (%s)", args, err, out)
		}
	}
	// Line 8 is changed since the commit, and has an error.
	if err := os.WriteFile(fp, []byte(strings.Replace(committed, "_ = helper()", "_ = helper() + missing", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	app := NewApp(fs.NewOSFS(), 120, 36, OutputCallbacks{Write: func(string) {}}, root)
	app.OpenFile(fp)
	buf := app.ActiveBuffer()
	found := func() string {
		var all []string
		for _, d := range app.Diagnostics[fp] {
			if d.Severity == analysis.SevError {
				all = append(all, fmt.Sprintf("error %d", d.Line))
			}
		}
		for _, r := range app.RunTargets[fp] {
			all = append(all, fmt.Sprintf("run %s %d", r.Name, r.Line))
		}
		for _, s := range app.Index.ByFile[fp] {
			all = append(all, fmt.Sprintf("%s %d", s.Name, s.Line))
		}
		for line, sign := range app.GitSigns[fp] {
			all = append(all, fmt.Sprintf("sign %d at %d", sign, line))
		}
		slices.Sort(all)
		return strings.Join(all, ", ")
	}
	const at8 = "error 8, helper 3, main 7, run main 7, sign 2 at 8"
	if !pumpUntil(app, func() bool { return found() == at8 }) {
		t.Fatalf("at first: %s", found())
	}

	heavy(t)
	app.heavyFiles = map[string]bool{fp: true} // as a key that took too long leaves it
	buf.Cursor = editor.Pos{Line: 5}
	app.HandleKey("O") // a new line 6, above main
	if app.analysisPending != fp {
		t.Fatal("the analysis was not put off")
	}
	if got, want := found(), "error 9, helper 3, main 8, run main 8, sign 2 at 9"; got != want {
		t.Fatalf("with a new line above:\n got %s\nwant %s", got, want)
	}
	app.HandleKey("x") // a key that changes a line where it is moves nothing
	if got, want := found(), "error 9, helper 3, main 8, run main 8, sign 2 at 9"; got != want {
		t.Fatalf("after a letter: %s", got)
	}
	app.HandleKey("\x7f")
	app.HandleKey("\x7f") // the new line is joined to the one before: as it was
	if len(buf.Lines) != 10 || app.analysisPending != fp {
		t.Fatalf("%d lines, analysis pending for %q", len(buf.Lines), app.analysisPending)
	}
	if got := found(); got != at8 {
		t.Fatalf("with the line taken back:\n got %s\nwant %s", got, at8)
	}
	// The analysis, when it comes, finds the same.
	app.HandleKey("\x1b")
	app.settleAnalysis()
	if !pumpUntil(app, func() bool { return found() == at8 }) {
		t.Fatalf("after the analysis: %s", found())
	}
}

// The problems of a Go package that is checked in the background stay with their lines until
// the check answers: an error was underlined one line off while one typed new lines above it.
func TestProblemsOfASlowPackageMoveWithTheirLines(t *testing.T) {
	was := slowGoCheck
	slowGoCheck = -1 // a clock that ticks slowly may say that a check took no time
	t.Cleanup(func() { slowGoCheck = was })
	root := t.TempDir()
	fp := filepath.Join(root, "main.go")
	if err := os.WriteFile(fp, []byte("package main\n\nfunc main() {\n\t_ = missing\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module demo\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app := NewApp(fs.NewOSFS(), 120, 36, OutputCallbacks{Write: func(string) {}}, root)
	app.OpenFile(fp)
	errorAt := func() int {
		for _, d := range app.Diagnostics[fp] {
			if d.Severity == analysis.SevError {
				return d.Line
			}
		}
		return 0
	}
	if !pumpUntil(app, func() bool { return errorAt() == 4 && app.slowGoDirs[root] }) {
		t.Fatalf("at first: an error at line %d, the package slow: %v", errorAt(), app.slowGoDirs[root])
	}
	app.ActiveBuffer().Cursor = editor.Pos{Line: 1}
	app.HandleKey("O")
	if got := errorAt(); got != 5 {
		t.Fatalf("with a new line above, before the check answers: the error is at line %d", got)
	}
	for _, r := range "// a note" {
		app.HandleKey(string(r))
	}
	app.HandleKey("\r")
	if got := errorAt(); got != 6 {
		t.Fatalf("with two new lines above: the error is at line %d", got)
	}
	time.Sleep(2 * goCheckDebounce)
	if !pumpUntil(app, func() bool { return errorAt() == 6 }) || app.panicCount != 0 {
		t.Fatalf("after the check: the error is at line %d", errorAt())
	}
}

// What is known of a C or a Python file is worked out in the background, a moment after the
// last key. A key reads no whole file for it: the lines were joined, hashed and looked through
// at each one. What is known stays with its lines meanwhile, and what was typed is in the
// outline once typing pauses.
func TestCAndPythonKeysReadNoWholeFile(t *testing.T) {
	for name, c := range map[string]struct {
		text, typed string
		lines       int // how many lines the typed text makes
	}{
		"main.c":  {"#include <stdio.h>\n\nint helper(void) {\n\treturn 1;\n}\n\nint main(void) {\n\treturn helper();\n}\n", "int added(void) {\r", 3},
		"main.py": {"def helper():\n    return 1\n\n\ndef main():\n    return helper()\n\n\nif __name__ == \"__main__\":\n    main()\n", "def added(): return 2", 1},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			fp := filepath.Join(root, name)
			if err := os.WriteFile(fp, []byte(c.text), 0o644); err != nil {
				t.Fatal(err)
			}
			app := NewApp(fs.NewOSFS(), 120, 36, OutputCallbacks{Write: func(string) {}}, root)
			defer app.CloseTerminals()
			app.OpenFile(fp)
			buf := app.ActiveBuffer()
			// Where each function of the outline is, and each thing that can be run.
			found := func() map[string]int {
				at := map[string]int{}
				for _, s := range app.Index.ByFile[fp] {
					at[s.Name] = s.Line
				}
				for _, r := range app.RunTargets[fp] {
					at["run "+r.Name] = r.Line
				}
				return at
			}
			if !pumpUntil(app, func() bool { return found()["helper"] > 0 && found()["main"] > 0 }) {
				t.Fatalf("at first: %v", found())
			}
			before := found()
			above := before["main"] - 1 // counted from 0: the line of main

			buf.Cursor = editor.Pos{Line: above}
			app.HandleKey("O")
			if buf.ContentJoined() {
				t.Fatal("the lines were joined at a key that adds a line")
			}
			for what, line := range before {
				want := line
				if line > above {
					want++
				}
				if got := found()[what]; got != want {
					t.Errorf("with a new line above main, %s is at line %d, want %d", what, got, want)
				}
			}
			for _, r := range c.typed {
				app.HandleKey(string(r))
				if buf.ContentJoined() {
					t.Errorf("the lines were joined at the key %q", r)
				}
			}
			if app.panicCount != 0 {
				t.Fatalf("internal error: %s", app.StatusMsg)
			}
			if _, there := found()["added"]; there {
				t.Error("the outline was read off the text at a key")
			}
			if !pumpUntil(app, func() bool { return found()["added"] == above+1 && found()["main"] == before["main"]+c.lines }) {
				t.Fatalf("once typing paused, the outline is %v, of\n%s", found(), strings.Join(buf.Lines, "\n"))
			}
		})
	}
}

// A workspace of few files is refreshed at once, for it is quick. Few files may be large,
// though: one that took long is refreshed in the background from then on, and what is typed
// meanwhile does not wait for it.
func TestSlowWorkspaceIsRefreshedInTheBackground(t *testing.T) {
	root := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module demo\n\ngo 1.21\n")
	write("main.go", "package main\n\nfunc main() {}\n")
	app := NewApp(fs.NewOSFS(), 100, 30, OutputCallbacks{Write: func(string) {}}, root)
	defer app.CloseTerminals()
	wrong := func(name string) int { return errorsOf(app, filepath.Join(root, name)) }

	write("a.go", "package main\n\nfunc a() int { return \"a\" }\n")
	if app.RefreshWorkspace(); wrong("a.go") == 0 || app.slowToRefresh != "" {
		t.Fatalf("a quick workspace: %d errors in a.go at once, slow %q", wrong("a.go"), app.slowToRefresh)
	}

	was := slowRefresh
	slowRefresh = 0 // this one takes long
	defer func() { slowRefresh = was }()
	if app.RefreshWorkspace(); app.slowToRefresh != root {
		t.Fatal("a refresh that took long is not remembered")
	}
	write("b.go", "package main\n\nfunc b() int { return \"b\" }\n")
	if app.RefreshWorkspace(); wrong("b.go") != 0 {
		t.Fatal("a workspace that is slow to refresh was refreshed at once")
	}
	if !pumpUntil(app, func() bool { return wrong("b.go") > 0 }) {
		t.Fatal("the errors of b.go never came")
	}
}

// The check of a large Go file runs in the background, where the inspections and the signature
// of a call may be at work on its package at the same moment. It waits for them. It used to be
// told that the package was not ready, which was taken for packages that are not loaded: they
// were loaded and the workspace was refreshed, every three seconds of typing.
func TestBackgroundCheckDoesNotReloadThePackages(t *testing.T) {
	root := t.TempDir()
	fp := filepath.Join(root, "main.go")
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module demo\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fp, []byte(typingSource("go", 6000)), 0o644); err != nil {
		t.Fatal(err)
	}
	wasA, wasG := slowAnalysis, slowGoCheck
	slowAnalysis, slowGoCheck = 0, 0 // a file that waits for a pause, in a package checked in the background
	defer func() { slowAnalysis, slowGoCheck = wasA, wasG }()
	app := NewApp(fs.NewOSFS(), 100, 30, OutputCallbacks{Write: func(string) {}}, root)
	defer app.CloseTerminals()
	app.OpenFile(fp)
	buf := app.ActiveBuffer()
	pumpUntil(app, func() bool { return !app.goWarmInFlight && len(app.Events) == 0 })
	app.goWarmKey = ""
	refreshed := app.refreshSeq

	at := len(buf.Lines) / 2
	for !strings.Contains(buf.Lines[at], "return a + b") {
		at++
	}
	buf.Cursor = editor.Pos{Line: at}
	app.HandleKey("O")
	for _, k := range "v := f1(" {
		app.HandleKey(string(k))
	}
	// Checks, inspections and signatures of the same package, one upon another.
	for round := 0; round < 12; round++ {
		app.HandleKey("1")
		app.HandleKey(",")
		app.Render()
		for i := 0; i < 4; i++ {
			app.checkGoInBackground(fp, 0)
			app.scheduleGoVet(fp)
		}
		pumpUntil(app, func() bool { return len(app.Events) == 0 && app.signatureTip() != nil })
	}
	pumpUntil(app, func() bool { return len(app.Events) == 0 && !app.goWarmInFlight })
	if app.goWarmKey != "" || app.refreshSeq != refreshed {
		t.Fatalf("typing in a file whose packages are loaded: packages loaded again for %q, the workspace refreshed %d times",
			app.goWarmKey, app.refreshSeq-refreshed)
	}
	if app.panicCount != 0 {
		t.Fatalf("internal error: %s", app.StatusMsg)
	}
}

// When typing pauses in a large file its lines are joined into one text for the analysis. That
// is done in the background as well: in a file of 100,000 lines it took 3 to 4.6 ms, for which
// a key typed just then waited.
func TestPauseJoinsTheLinesInTheBackground(t *testing.T) {
	for name, added := range map[string]string{
		"main.go": "func added() {}",
		"prog.c":  "int added(void) { return 0; }",
		"tool.py": "def added(): pass",
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			fp := filepath.Join(root, name)
			kind := strings.TrimPrefix(filepath.Ext(name), ".")
			if err := os.WriteFile(fp, []byte(typingSource(kind, 400)), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module demo\ngo 1.21\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			app := NewApp(fs.NewOSFS(), 120, 36, OutputCallbacks{Write: func(string) {}}, root)
			defer app.CloseTerminals()
			app.OpenFile(fp)
			heavy(t)
			analysisPause = time.Hour // the pause of a Go file is made by the test
			buf := app.ActiveBuffer()
			app.HandleKey("G")
			app.HandleKey("o")
			for _, r := range added {
				app.HandleKey(string(r))
			}
			if buf.ContentJoined() {
				t.Fatal("a key joined the lines of a file whose analysis waits for a pause")
			}
			later := buf.Later() // the copy of the lines that all who ask from now on share
			if kind == "go" {
				app.settleWhenPaused(fp, app.analysisSeq)
				if buf.ContentJoined() {
					t.Fatal("the pause joined the lines before anything else was done")
				}
			}
			outlined := func() bool {
				for _, s := range app.Index.ByFile[fp] {
					if s.Name == "added" {
						return true
					}
				}
				return false
			}
			if !pumpUntil(app, func() bool { return buf.ContentJoined() && outlined() }) {
				t.Fatalf("the analysis never came: joined %v, outlined %v", buf.ContentJoined(), outlined())
			}
			// The buffer joins its lines into a copy of its own. That it has those which were
			// taken for later tells that it joined nothing: the text came from the background.
			if &buf.LinesRead()[0] != &later.Lines()[0] {
				t.Error("the lines were joined between two keys, and not in the background")
			}
			if app.panicCount != 0 {
				t.Fatalf("internal error: %s", app.StatusMsg)
			}
		})
	}
}

// The text that is joined for the analysis of a large file is the buffer's own as soon as it
// is joined, and not only when the analysis is done: the signature of a call waits for it.
func TestJoinedTextIsThereBeforeTheAnalysis(t *testing.T) {
	root := t.TempDir()
	fp := filepath.Join(root, "main.go")
	if err := os.WriteFile(fp, []byte(typingSource("go", 400)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module demo\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	app := NewApp(fs.NewOSFS(), 120, 36, OutputCallbacks{Write: func(string) {}}, root)
	defer app.CloseTerminals()
	app.OpenFile(fp)
	heavy(t)
	analysisPause = time.Hour // the pause is made by the test
	buf := app.ActiveBuffer()
	app.HandleKey("G")
	app.HandleKey("o")
	for _, r := range "func added() {}" {
		app.HandleKey(string(r))
	}
	app.settleWhenPaused(fp, app.analysisSeq)
	for end := time.Now().Add(20 * time.Second); !buf.ContentJoined() && time.Now().Before(end); {
		select {
		case fn := <-app.Events:
			fn()
		case <-time.After(5 * time.Millisecond):
		}
	}
	if !buf.ContentJoined() {
		t.Fatal("the text was never joined")
	}
	if app.analysisPending != fp {
		t.Fatal("the text came with the analysis, and not before it")
	}
	if !pumpUntil(app, func() bool { return app.analysisPending == "" }) {
		t.Fatal("the analysis never came")
	}
}
