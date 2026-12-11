package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenameByScope(t *testing.T) {
	needTools(t, "python3", "cc")
	for _, c := range []struct {
		name     string
		files    map[string]string
		open, at string // the cursor is at the beginning of this text
		old, new string
		want     map[string]string
		message  string
	}{
		{
			name: "python",
			files: map[string]string{
				"lib.py":  "def load(path):\n    size = len(path)\n    return size\n\ndef other(size):\n    return size  # size\n",
				"main.py": "from lib import load\nprint(load('x'))\n",
			},
			open: "lib.py", at: "load(path)", old: "load", new: "fetch",
			want: map[string]string{
				"lib.py":  "def fetch(path):\n    size = len(path)\n    return size\n\ndef other(size):\n    return size  # size\n",
				"main.py": "from lib import fetch\nprint(fetch('x'))\n",
			},
		},
		{
			name: "c",
			files: map[string]string{
				"lib.h":  "int work(int n);\n",
				"lib.c":  "#include \"lib.h\"\nint work(int n) { return n; }\n",
				"main.c": "#include \"lib.h\"\nint main(void) { int n = work(1); { int work = 2; n += work; } return n; }\n",
				"fast.s": "\tcall work\n",
			},
			open: "main.c", at: "work(1)", old: "work", new: "job",
			want: map[string]string{
				"lib.h":  "int job(int n);\n",
				"lib.c":  "#include \"lib.h\"\nint job(int n) { return n; }\n",
				"main.c": "#include \"lib.h\"\nint main(void) { int n = job(1); { int work = 2; n += work; } return n; }\n",
				"fast.s": "\tcall work\n",
			},
			message: "fast.s:1",
		},
		{
			name:  "c refuses",
			files: map[string]string{"main.c": "int b;\nint f(void) { int a = 1; return a + b; }\n"},
			open:  "main.c", at: "a = 1", old: "a", new: "b",
			want:    map[string]string{"main.c": "int b;\nint f(void) { int a = 1; return a + b; }\n"},
			message: "something else",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			app, root := newProject(t, c.files)
			file := filepath.Join(root, c.open)
			app.OpenFile(file)
			before := c.files[c.open][:strings.Index(c.files[c.open], c.at)]
			line := strings.Count(before, "\n")
			cursor := &app.ActiveBuffer().Cursor
			cursor.Line, cursor.Col = line, len(before)-strings.LastIndex(before, "\n")-1
			app.ApplyWorkspaceRename(c.old, c.new)
			message := app.StatusMsg
			if err := app.saveAll(false); err != nil {
				t.Fatal(err)
			}
			for name, want := range c.want {
				got, err := os.ReadFile(filepath.Join(root, name))
				if err != nil || string(got) != want {
					t.Errorf("%s: %v\n%s", name, err, got)
				}
			}
			if !strings.Contains(message, c.message) {
				t.Errorf("says %q", message)
			}
		})
	}
}

func TestFirstFile(t *testing.T) {
	for want, files := range map[string]map[string]string{
		"cmd/x/run.go": {"a.go": "package a\n", "cmd/x/run.go": "package main\n\nfunc main() {}\n"},
		"app.c":        {"CMakeLists.txt": "", "app.c": "int main(void) { return 0; }\n", "lib/b.c": "int main(void) { return 0; }\n"},
		"lib/b.py":     {"README.md": "", "lib/b.py": "x = 1\n"},
		"README.md":    {"README.md": "", "a/b.txt": ""},
	} {
		app, root := newProject(t, files)
		if app.ActiveFile != filepath.Join(root, want) || len(app.OpenTabs) != 1 {
			t.Errorf("%s: %v", want, app.OpenTabs)
		}
	}
	app, root := newProject(t, nil)
	if app.ActiveFile != "" {
		t.Errorf("%s in an empty %s", app.ActiveFile, root)
	}
}

func TestTypedCommandIsTheOneThatRuns(t *testing.T) {
	app, _ := newProject(t, map[string]string{"a.txt": "one\ntwo\n", "x/b.txt": "", "b.txt": "mine\n"})
	for _, q := range []string{"flame", "make", "test", "w", "e", "run"} {
		app.OpenCommandMenu()
		typeKeys(app, q)
		if items := app.filteredExCommands(); len(items) == 0 || strings.TrimSpace(items[0].InsertText) != q {
			t.Errorf(":%s offers %v", q, items[0].InsertText)
		}
		press(app, "\x1b")
	}
	app.executeExCommand("e a.txt")
	for _, c := range [][2]string{{":e b.txt", "b.txt"}, {":e a", "a.txt"}} {
		typeKeys(app, c[0])
		press(app, "\r")
		if filepath.Base(app.ActiveFile) != c[1] {
			t.Errorf("%s opens %s", c[0], app.ActiveFile)
		}
	}
	typeKeys(app, ":ze")
	press(app, "\r")
	if app.executeExCommand("ze") || !app.ZenMode {
		t.Error(":ze is not completed")
	}
}
