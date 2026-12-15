package tui_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/tui"
	"github.com/shabunin/enamisi/internal/vcs"
)

// The Git panel is some 20 cells wide where it is docked. Its prompt was drawn in its last row:
// of a commit message 5 letters were seen, and the question before a file's changes are thrown
// away read "nges?". The prompt has a window of its own when the panel has no room for it.
func TestGitPromptIsReadInANarrowPanel(t *testing.T) {
	if !vcs.GitAvailable() {
		t.Skip("git not installed")
	}
	t.Setenv("ENAMISI_CONFIG_DIR", filepath.Join(t.TempDir(), "cfg"))
	t.Setenv("ENAMISI_HISTORY_DIR", filepath.Join(t.TempDir(), "hist"))
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	file := filepath.Join(repo, "notes.txt")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("one\n")
	git("init", "-q")
	git("config", "user.name", "CharmDev")
	git("config", "user.email", "dev@charm.sh")
	git("add", ".")
	git("commit", "-q", "-m", "first")
	write("one\ntwo\n")

	app := tui.NewApp(fs.NewOSFS(), 100, 30, tui.OutputCallbacks{}, repo)
	screen := func() string { return tui.StripANSI(app.RenderFrame()) }
	keys := func(ks ...string) {
		for _, k := range ks {
			app.HandleKey(k)
		}
	}
	keys(" ", "G")
	screen()

	// A question is read whole, and says what is thrown away.
	keys("x")
	if app.Git.PromptMode != "discard" {
		t.Fatalf("x asked nothing: the prompt is %q", app.Git.PromptMode)
	}
	if s := screen(); !strings.Contains(s, "Discard changes to notes.txt?") {
		t.Errorf("the question is not on the screen:\n%s", s)
	}
	clickHitbox(t, app, "git-act", "prompt-cancel")
	if raw, _ := os.ReadFile(file); app.Git.PromptMode != "" || string(raw) != "one\ntwo\n" {
		t.Fatalf("after No the prompt is %q and the file %q", app.Git.PromptMode, raw)
	}

	// A message is seen as it is typed, and its end when it is longer than the window.
	keys("s", "c")
	long := "Tell in one long line what the second line of the notes is there for, and why it stays"
	for _, ch := range long {
		keys(string(ch))
	}
	s := screen()
	if !strings.Contains(s, "Commit 1 staged file(s)") || !strings.Contains(s, long[len(long)-50:]) {
		t.Errorf("the end of the message is not on the screen:\n%s", s)
	}
	keys("\x17")
	if want := strings.TrimSuffix(long, "stays"); app.Git.PromptInput != want {
		t.Errorf("after Ctrl+W the message is %q, want %q", app.Git.PromptInput, want)
	}
	keys("\x15")
	if app.Git.PromptInput != "" {
		t.Errorf("after Ctrl+U the message is %q", app.Git.PromptInput)
	}
	for _, ch := range "Add a second line" {
		keys(string(ch))
	}
	if s := screen(); !strings.Contains(s, "Message: Add a second line") {
		t.Errorf("the message is not on the screen:\n%s", s)
	}
	clickHitbox(t, app, "git-act", "prompt-confirm")
	if got := git("log", "-1", "--format=%s"); got != "Add a second line" {
		t.Fatalf("the last commit is %q", got)
	}

	// A panel that has room keeps its prompt in its last row.
	write("one\ntwo\nthree\n")
	keys("r", "m", "s", "c", "x")
	if s := screen(); app.Git.PromptMode != "commit" || strings.Contains(s, "Commit 1 staged file(s)") || !strings.Contains(s, "MSG: x") {
		t.Errorf("the prompt %q of a wide panel is not in its last row:\n%s", app.Git.PromptMode, s)
	}
	keys("\x1b")

	// A file Git does not track is removed by x, and the question says so.
	git("reset", "-q", "--hard")
	keys("m")
	if err := os.WriteFile(filepath.Join(repo, "new.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	keys("r", "x")
	if s := screen(); !strings.Contains(s, "Delete new.txt?") {
		t.Errorf("the question about a file that is not tracked is not on the screen:\n%s", s)
	}
	keys("n")
}
