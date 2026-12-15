package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/vcs"
)

// The name of a file is what tells the rows of the project panel apart: a path that does not
// fit loses its directories first.
func TestTailOfPath(t *testing.T) {
	for _, c := range []struct {
		rel   string
		width int
		want  string
	}{
		{"main.go", 20, "main.go"},
		{"internal/analysis/c_clangd.go", 40, "internal/analysis/c_clangd.go"},
		{"internal/analysis/c_clangd.go", 22, "…/analysis/c_clangd.go"},
		{"internal/analysis/c_clangd.go", 21, "…/c_clangd.go"},
		{"internal/analysis/c_clangd.go", 13, "…/c_clangd.go"},
		{"internal/analysis/c_clangd.go", 12, "c_clangd.go"},
		{"internal/analysis/c_clangd.go", 4, "c_clangd.go"}, // the row cuts what is left
	} {
		if got := tailOfPath(c.rel, c.width); got != c.want {
			t.Errorf("tailOfPath(%q, %d) = %q, want %q", c.rel, c.width, got, c.want)
		}
	}
}

// narrowApp opens a project whose files lie deep, in a terminal of the given size.
func narrowApp(t *testing.T, cols, rows int) *App {
	t.Helper()
	t.Setenv("ENAMISI_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	root := t.TempDir()
	for _, name := range []string{"internal/analysis/c_clangd.go", "internal/analysis/c_rename.go", "internal/analysis/go_types.go"} {
		fp := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fp, []byte("package analysis\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return NewApp(fs.NewOSFS(), cols, rows, OutputCallbacks{Write: func(string) {}}, root)
}

func TestProjectPanelKeepsFileNamesInSight(t *testing.T) {
	app := narrowApp(t, 80, 24)
	frame := StripANSI(app.RenderFrame())
	for _, name := range []string{"c_clangd.go", "c_rename.go", "go_types.go"} {
		if !strings.Contains(frame, name) {
			t.Errorf("the project panel does not show %s:\n%s", name, frame)
		}
	}
}

// The leader menu is there to tell its keys: in a terminal too low for one column it has as
// many columns as it takes, and leaves none out.
func TestLeaderMenuShowsEveryKey(t *testing.T) {
	_, hints := editor.LeaderHintMenu("space")
	for _, size := range [][2]int{{200, 50}, {120, 36}, {80, 24}, {60, 20}} {
		app := narrowApp(t, size[0], size[1])
		app.HandleKey(" ")
		frame := StripANSI(app.RenderFrame())
		if !strings.Contains(frame, "SPACE LEADER") {
			t.Fatalf("%dx%d: no leader menu:\n%s", size[0], size[1], frame)
		}
		for _, h := range hints {
			key := h.Key
			if key == " " {
				key = "␣"
			}
			// The key and the first letters of what it does, as a label may be cut.
			cell := " " + key + strings.Repeat(" ", 4-len([]rune(key))) + h.Label[:min(len(h.Label), 6)]
			if !strings.Contains(frame, cell) {
				t.Errorf("%dx%d: the leader menu leaves out %q (%s):\n%s", size[0], size[1], h.Key, h.Label, frame)
				break
			}
		}
	}
}

func TestOneRowPanesAndGitShrinkDoNotPanic(t *testing.T) {
	app := narrowApp(t, 120, 36)
	app.OutputLines = []string{"line 1", "line 2"}
	for _, tab := range []string{"output", "debugger", "profiler", "tests", "problems", "terminal"} {
		app.BottomTab = tab
		lines := app.renderToolPane(tab, Rect{X: 0, Y: 1, W: 80, H: 1})
		if len(lines) != 1 {
			t.Errorf("bottom tab %q with H=1: got %d lines", tab, len(lines))
		}
	}

	app.Git.Status = vcs.GitRepoStatus{
		GitInstalled: true,
		InRepo:       true,
		RepoRoot:     app.ProjectRoot,
		Files: []vcs.GitFileStatus{
			{RelPath: "a.go", AbsPath: filepath.Join(app.ProjectRoot, "a.go"), Unstaged: true},
			{RelPath: "b.go", AbsPath: filepath.Join(app.ProjectRoot, "b.go"), Unstaged: true},
		},
	}
	if lines := app.renderGitSidebar(Rect{X: 0, Y: 1, W: 80, H: 1}); len(lines) != 1 {
		t.Errorf("git sidebar with H=1: got %d lines", len(lines))
	}

	// Simulate external change shrinking Git status files while Git.Idx pointed at the last item.
	app.SidebarTab = "git"
	app.Focus = "git"
	app.Git.Tab = gitTabChanges
	app.Git.Idx = 1
	shrunk := app.Git.Status
	shrunk.Files = shrunk.Files[:1]
	app.applyWorkspaceScan(workspaceResult{
		index:   app.Index,
		targets: app.RunTargets,
		git:     &shrunk,
	})
	if app.Git.Idx != 0 {
		t.Fatalf("expected Git.Idx clamped to 0 after shrink, got %d", app.Git.Idx)
	}
	app.refreshGitPreview()
}
