package analysis

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/platform"
)

// withJedi writes a Python project and waits until Jedi has started.
func withJedi(t *testing.T, files map[string]string) (sem Sem, path func(string) string) {
	t.Helper()
	if platform.ResolveTool("python3") == "" {
		t.Skip("python3 is not installed")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path = func(name string) string { return filepath.Join(root, name) }
	for name, content := range files {
		if err := os.MkdirAll(filepath.Dir(path(name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path(name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	UseJedi()
	t.Cleanup(StopJedi)
	fsys := fs.NewOSFS()
	WarmPython(fsys, root, path("main.py"), files["main.py"])
	if !JediReady() {
		t.Skip("jedi is not installed")
	}
	return Sem{FS: fsys, Root: root, Index: IndexProject(fsys, root), Wait: 20 * time.Second}, path
}

const pyShapes = `"""What there is."""
import os


class Base:
    def area(self):
        return 0

    def name(self) -> str:
        """Says what it is."""
        return "base"


class Square(Base):
    def __init__(self, side):
        self.side = side

    def area(self):
        return self.side ** 2


class Circle(Base):
    def area(self):
        return 3


def make(side, color="red", *more):
    """Makes a square."""
    return Square(side)
`

const pyMain = `import json
import os.path as p
import wheel
from shapes import Square, make

sq = Square(2)
sq.area()
other = make(3)
other.side
json.dumps({})
p.join("a")
with open("x") as f:
    f.read()
for s in [Square(1)]:
    s.name()
"abc".upper()
їж = "ї"; їж.upper(); sq.side
wheel.turn()


def run(a, b: int):
    total = a + b * 2
    sq.area()
    return make(total)


run(1, 2)
`

func TestJedi(t *testing.T) {
	sem, path := withJedi(t, map[string]string{
		"main.py": pyMain, "shapes.py": pyShapes, "src/wheel/__init__.py": "def turn():\n    pass\n",
	})
	main := path("main.py")
	at := func(needle string, plus int) (line, col int) {
		i := strings.Index(pyMain, needle) + plus
		return strings.Count(pyMain[:i], "\n"), i - strings.LastIndex(pyMain[:i], "\n") - 1
	}

	t.Run("definition", func(t *testing.T) {
		for _, c := range []struct {
			needle string
			plus   int
			want   string
		}{
			{"sq.area", 4, "shapes.py:18 area"}, // and not that of Base or Circle
			{"other.side", 7, "shapes.py:16 side"},
			{"sq.side", 4, "shapes.py:16 side"},
			{"json.dumps", 6, "__init__.py dumps"},
			{"p.join", 3, "posixpath.py join"},
			{"f.read", 3, "typing.py read"},
			{"s.name()", 3, "shapes.py:9 name"},
			{"upper()", 1, "builtins.pyi upper"},
			{"Square,", 1, "shapes.py:14 Square"},
			{"turn", 1, "__init__.py:1 turn"},
			{"total)", 1, "main.py:22 total"},
			{"a + b", 4, "main.py:21 b"},
		} {
			line, col := at(c.needle, c.plus)
			d := sem.Definition(main, pyMain, line, col)
			got := "nothing"
			if d != nil {
				got = filepath.Base(d.FilePath)
				if strings.HasPrefix(d.FilePath, sem.Root) {
					got = fmt.Sprintf("%s:%d", got, d.Line)
				}
				got += " " + d.Name
			}
			if c.needle == "f.read" && got == "_io.pyi read" {
				got = c.want // Jedi 0.20 knows the file that open returns by the stub of _io
			}
			if got != c.want {
				t.Errorf("%s: %s, not %s", c.needle, got, c.want)
			}
		}
		line, col := at("other.side", 1)
		if d := sem.TypeDefinition(main, pyMain, line, col); d == nil || d.Name != "Square" || d.Line != 14 {
			t.Errorf("type: %+v", d)
		}
	})

	t.Run("hover", func(t *testing.T) {
		for _, c := range []struct {
			needle    string
			plus      int
			sig, also string
		}{
			{"sq.area", 4, "def area()", ""},
			{"sq.area", 0, "sq: Square", ""},
			{"other.side", 7, "side: int", ""},
			{"make(3)", 1, `def make(side, color="red", *more)`, "Makes a square."},
			{"Square(2)", 1, "class Square(side)", ""},
			{"s.name()", 3, "def name() -> str", "Says what it is."},
			{"total)", 1, "total: int", ""},
			{"json\n", 1, "module json", "JavaScript"},
			{"for s", 1, "keyword for", "iterate"},
		} {
			line, col := at(c.needle, c.plus)
			d := sem.Hover(main, pyMain, line, col)
			if d == nil || d.Signature != c.sig || !strings.Contains(d.Doc, c.also) {
				t.Errorf("%s: %+v", c.needle, d)
			}
		}
	})

	t.Run("complete", func(t *testing.T) {
		for _, c := range []struct{ marked, want string }{
			{"sq.|", "area() name() side"},
			{"sq.si|", "side"},
			{"sq.__i|", "__init__() __init_subclass__()"},
			{"x = make(1).ar|", "area()"},
			{"їж.upp|", "upper()"},
			{"make(co|)", "color="},
			{"from shapes import ma|", "make"},
			{"import wheel; wheel.|", "turn()"},
			{"def f(q):\n    q.|", ""},
			{"@mak|\ndef f(): pass", "make"},
		} {
			src, line, col := spot(t, pyMain+c.marked)
			items, ready := sem.Complete(main, src, line, col)
			var got []string
			for _, it := range items {
				got = append(got, it.InsertText)
			}
			list := strings.Join(got, " ")
			if c.marked == "make(co|)" && len(got) > 0 {
				list = got[0]
			}
			if list != c.want || !ready {
				t.Errorf("%s: %s", c.marked, list)
			}
		}
		src, line, col := spot(t, pyMain+"їж.upp|")
		items, _ := sem.Complete(main, src, line, col)
		if len(items) != 1 || items[0].ReplaceLen != 3 || items[0].Detail != "() -> str" || items[0].Kind != SymFunc {
			t.Errorf("%+v", items)
		}
	})

	t.Run("signature", func(t *testing.T) {
		for _, c := range []struct{ marked, label, param string }{
			{"make(|", `make(side, color="red", *more)`, "side"},
			{"make(1, |)", `make(side, color="red", *more)`, `color="red"`},
			{"make(1, 2, 3, |)", `make(side, color="red", *more)`, "*more"},
			{"make(color=|)", `make(side, color="red", *more)`, `color="red"`},
			{"Square(|", "Square(side)", "side"},
			{"1 + |", "", ""},
		} {
			src, line, col := spot(t, pyMain+c.marked)
			sig := sem.SignatureHelp(main, src, line, col)
			if sig == nil {
				if c.label != "" {
					t.Errorf("%s: nothing", c.marked)
				}
				continue
			}
			param := ""
			if sig.Active >= 0 && sig.Active < len(sig.Spans) {
				param = sig.Label[sig.Spans[sig.Active][0]:sig.Spans[sig.Active][1]]
			}
			if sig.Label != c.label || param != c.param {
				t.Errorf("%s: %+v, %q", c.marked, sig, param)
			}
		}
	})

	t.Run("references", func(t *testing.T) {
		line, col := at("sq.area", 4)
		name, refs := sem.References(main, pyMain, line, col)
		var got []string
		for _, r := range refs {
			s := fmt.Sprintf("%s:%d:%d %s", filepath.Base(r.FilePath), r.Line, r.Col, r.Func)
			if r.Decl {
				s += " decl"
			}
			got = append(got, s)
		}
		if list := strings.Join(got, ", "); name != "area" || list != "main.py:7:4 , main.py:23:8 run, shapes.py:18:9  decl" {
			t.Errorf("%s: %s", name, list)
		}
	})

	t.Run("calls", func(t *testing.T) {
		names := func(edges []CallHierarchyEdge) string {
			var out []string
			for _, e := range edges {
				out = append(out, fmt.Sprintf("%s %s:%d", e.FuncName, filepath.Base(e.FilePath), e.Line))
			}
			return strings.Join(out, ", ")
		}
		line, col := at("def run", 0)
		res := sem.CallHierarchy(main, pyMain, line, col)
		if res.TargetName != "run" || names(res.Callers) != "main.py main.py:27" || names(res.Callees) != "area shapes.py:18, make shapes.py:27" {
			t.Errorf("run: %+v", res)
		}
		line, col = at("make(total)", 1)
		res = sem.CallHierarchy(main, pyMain, line, col)
		if res.TargetName != "make" || names(res.Callers) != "main.py main.py:8, run main.py:24" || names(res.Callees) != "Square shapes.py:14" {
			t.Errorf("make: %+v", res)
		}
	})
}

func TestJediSeesUnsavedFiles(t *testing.T) {
	const main = "from other import Thing\n\nThing().|\n"
	sem, path := withJedi(t, map[string]string{"main.py": "", "other.py": "class Thing:\n    old = 1\n"})
	src, line, col := spot(t, main)
	ask := func() string {
		items, _ := sem.Complete(path("main.py"), src, line, col)
		var got []string
		for _, it := range items {
			got = append(got, it.Label)
		}
		return strings.Join(got, " ")
	}
	if got := ask(); got != "old" {
		t.Errorf("on disk: %s", got)
	}
	sem.Unsaved = map[string]string{path("other.py"): "# more\n# lines\nclass Thing:\n    fresh = 1\n"}
	if got := ask(); got != "fresh" {
		t.Errorf("in the editor: %s", got)
	}
	d := sem.Definition(path("main.py"), "from other import Thing\nThing.fresh\n", 1, 7)
	if d == nil || d.Line != 4 || d.Col != 5 {
		t.Errorf("in the editor: %+v", d)
	}
	// Typed on: what Jedi knew of the file is brought up to date, not read anew, and is of
	// the text as it is now.
	sem.Unsaved = map[string]string{path("other.py"): "# more\n# lines\nclass Thing:\n    fresh = 1\n\n    def newer(self, a, b):\n        pass\n"}
	if got := ask(); got != "fresh newer" {
		t.Errorf("in the editor, after more was typed: %s", got)
	}
	if sig := sem.SignatureHelp(path("main.py"), "from other import Thing\nThing().newer(1, \n", 1, 17); sig == nil || sig.Label != "newer(a, b)" || sig.Active != 1 {
		t.Errorf("the signature of what was typed in the other file: %+v", sig)
	}
	sem.Unsaved = nil
	if got := ask(); got != "old" {
		t.Errorf("discarded: %s", got)
	}
	if err := os.WriteFile(path("other.py"), []byte("class Thing:\n    saved = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := ask(); got != "saved" {
		t.Errorf("saved: %s", got)
	}
}

func TestJediRunsNothingOfTheProject(t *testing.T) {
	bad := "open(%q, 'w').close()\n"
	sem, path := withJedi(t, map[string]string{"main.py": "import json\njson.\n"})
	ran := path("ran")
	for _, name := range []string{"json.py", "jedi.py", "main.py", "sitecustomize.py", "re.py"} {
		src := fmt.Sprintf(bad, ran)
		if err := os.WriteFile(path(name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	StopJedi()
	t.Chdir(sem.Root)
	UseJedi()
	const src = "import json, re\njson.\n"
	WarmPython(sem.FS, sem.Root, path("main.py"), src)
	if !JediReady() {
		t.Fatal("jedi is not ready")
	}
	sem.Complete(path("main.py"), src, 1, 5)
	if _, err := os.Stat(ran); err == nil {
		t.Error("what is in the project was run")
	}
}

func TestJediIsStartedAgain(t *testing.T) {
	sem, path := withJedi(t, map[string]string{"main.py": "x = 1\n"})
	jediClient().Stop()
	if d := sem.Hover(path("main.py"), "x = 1\n", 0, 0); d != nil && d.Signature == "x: int" {
		t.Error("it was not stopped")
	}
	WarmPython(sem.FS, sem.Root, path("main.py"), "x = 1\n")
	if d := sem.Hover(path("main.py"), "x = 1\n", 0, 0); d == nil || d.Signature != "x: int" {
		t.Errorf("%+v", d)
	}
}

func TestJediKnowsWhichClassExtendsWhich(t *testing.T) {
	files := map[string]string{
		"main.py": "import zoo\n",
		"base.py": `class Animal:
    def speak(self):
        return ""

    def legs(self):
        return 4


class Loud:
    pass
`,
		"zoo.py": `import base
from base import Animal as Beast, Loud


class Dog(base.Animal):
    def speak(self):
        return "woof"


class Puppy(Dog, Loud):
    def speak(self):
        return "yip"


class Cat(Beast):
    pass


class Shelf(dict):
    Animal = 1


class Farm:
    class Animal:  # another one of the name
        pass


class Calf(Farm.Animal):
    pass


class Trouble(ValueError):
    pass
`,
	}
	sem, path := withJedi(t, files)
	at := func(file, line, word string) (string, string) {
		t.Helper()
		lines := strings.Split(files[file], "\n")
		for i, ln := range lines {
			if strings.Contains(ln, line) {
				name, found := sem.Implementations(path(file), files[file], i, strings.Index(ln, word))
				var out []string
				for _, m := range found {
					out = append(out, fmt.Sprintf("%s|%s|%s:%d", m.Label, m.Relation, filepath.Base(m.FilePath), m.Line))
				}
				return name, strings.Join(out, "\n")
			}
		}
		t.Fatalf("no line %q in %s", line, file)
		return "", ""
	}
	// Those that extend it, each under the one it extends: by another name as well, and not
	// those that only have a name like it.
	name, got := at("base.py", "class Animal:", "Animal")
	want := "class Dog|subclass|zoo.py:5\n  class Puppy|subclass|zoo.py:10\nclass Cat|subclass|zoo.py:15"
	if name != "Animal" || got != want {
		t.Errorf("%s:\n%s\nwant:\n%s", name, got, want)
	}
	// Those that it extends, nearest first.
	name, got = at("zoo.py", "class Puppy(Dog, Loud):", "Puppy")
	want = "class Dog|superclass|zoo.py:5\n  class Animal|superclass|base.py:1\nclass Loud|superclass|base.py:9"
	if name != "Puppy" || got != want {
		t.Errorf("%s:\n%s\nwant:\n%s", name, got, want)
	}
	// A method: the one it overrides, and those that override it.
	if _, got = at("zoo.py", "        return \"woof\"", "return"); got != "" {
		t.Errorf("not at a class or a method: %s", got)
	}
	name, got = at("zoo.py", "class Dog(base.Animal):", "Dog")
	if !strings.Contains(got, "class Animal|superclass|base.py:1") || !strings.Contains(got, "class Puppy|subclass|zoo.py:10") {
		t.Errorf("%s:\n%s", name, got)
	}
	lines := strings.Split(files["zoo.py"], "\n")
	_, found := sem.Implementations(path("zoo.py"), files["zoo.py"], 5, strings.Index(lines[5], "speak"))
	var methods []string
	for _, m := range found {
		methods = append(methods, fmt.Sprintf("%s|%s|%s:%d:%d", m.Label, m.Relation, filepath.Base(m.FilePath), m.Line, m.Col))
	}
	if got, want := strings.Join(methods, "\n"), "def Animal.speak|overridden|base.py:2:9\ndef Puppy.speak|overrides|zoo.py:11:9"; got != want {
		t.Errorf("methods:\n%s\nwant:\n%s", got, want)
	}
	// What it has of the language is told as well.
	if _, got = at("zoo.py", "class Trouble(ValueError):", "Trouble"); !strings.HasPrefix(got, "class ValueError|superclass|builtins.pyi") || !strings.Contains(got, "class Exception|superclass") {
		t.Errorf("of the language:\n%s", got)
	}
}
