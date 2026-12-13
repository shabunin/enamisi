package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm-ide/internal/analysis"
	"charm-ide/internal/fs"
)

// The tests look at what a key did as soon as it is handled, on machines of any speed and under
// the race detector: no file is too slow for them, unless a test says so.
func init() {
	slowAnalysis, slowGoCheck = time.Hour, time.Hour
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
	app.HandleKey("k")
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
	app.HandleKey("k")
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
	app.HandleKey("k")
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
