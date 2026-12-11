package analysis

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// pyProblems returns the problems found in src, as "CODE name" with the name the message quotes.
func pyProblems(t *testing.T, file, src string) ([]string, []Diagnostic) {
	t.Helper()
	diags := AnalyzePythonNative(file, src)
	var got []string
	for _, d := range diags {
		name := d.Message
		if _, rest, ok := strings.Cut(d.Message, "'"); ok {
			name, _, _ = strings.Cut(rest, "'")
		}
		got = append(got, d.Code+" "+name)
	}
	return got, diags
}

func TestPythonProblemsLikePyflakes(t *testing.T) {
	if ResolveNativeTool("python3") == "" {
		t.Skip("python3 not installed")
	}
	cases := []struct {
		name, file, src string
		want            []string // nil: none at all
	}{
		{"global binds in the module", "m.py", `
def setup(mod):
    global helper
    helper = mod

def use():
    return helper()
`, nil},
		{"names in __all__ are used", "m.py", `
from os import path, sep
__all__ = ["path"]
__all__ += ["sep"]
`, nil},
		{"import x as x is a re-export", "m.py", "from os import path as path\nimport json as json\n", nil},
		{"future imports are not unused", "m.py", "from __future__ import annotations\n", nil},
		{"a string annotation uses the name", "m.py", `
from typing import cast, TYPE_CHECKING
if TYPE_CHECKING:
    from decimal import Decimal
    from fractions import Fraction
def f(x: "Decimal"):
    return cast("Fraction", x)
`, nil},
		{"one of two ways to have a module", "m.py", `
try:
    import fcntl
except ImportError:
    fcntl = None
`, nil},
		{"an import in a class is an attribute", "m.py", "class C:\n    from os.path import join\n", nil},
		{"noqa and pylint comments", "m.py", `
import os  # noqa
import sys  # noqa: F401
import json  # pylint: disable=unused-import
import re  # noqa: E501
`, []string{"PY-IMPORT re"}},
		{"what is unpacked may go unused", "m.py", `
def f(pair):
    key, value = pair
    a, b = 1, 2
    return value + b
`, []string{"PY-UNUSED a"}},
		{"x += 1 reads x", "m.py", "def f():\n    n = 0\n    n += 1\n", nil},
		{"locals() reads them all", "m.py", "def f():\n    n = 1\n    return locals()\n", nil},
		{"nonlocal shares the cell", "m.py", "def f():\n    a = 1\n    def g():\n        nonlocal a\n    return g\n", nil},
		{"an unused exception", "m.py", "try:\n    pass\nexcept OSError as e:\n    pass\n", []string{"PY-UNUSED e"}},
		{"names set through globals()", "m.py", "globals().update({'X': 1})\nprint(X)\n", nil},
		{"a guess guarded by NameError", "m.py", "try:\n    unicode\nexcept NameError:\n    unicode = str\n", nil},
		{"__path__ in a package", "__init__.py", "print(__path__)\n", nil},
		{"__path__ elsewhere", "m.py", "print(__path__)\n", []string{"PY-UNDEF __path__"}},
		{"__class__ and type parameters", "m.py", `
class C:
    def f(self):
        return __class__, __qualname__
    __module__
def first[T](xs: list[T]) -> T:
    return xs[0]
type Pair[K] = tuple[K, K]
`, []string{"PY-UNDEF __qualname__"}},
		{":= in a comprehension binds outside it", "m.py", "def f(xs):\n    if any((m := x) for x in xs):\n        return m\n", nil},
		{"an exception after its block", "m.py", `
def f(load):
    try:
        load()
    except OSError as e:
        print(e)
    return str(e)
`, []string{"PY-UNDEF e"}},
		{"an exception bound again", "m.py", `
def f(load):
    e = None
    try:
        load()
    except OSError as e:
        print(e)
    return e
`, nil},
		{"a real mistake", "m.py", "def f():\n    return undefined_thing\n", []string{"PY-UNDEF undefined_thing"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, _ := pyProblems(t, "/p/"+c.file, strings.TrimPrefix(c.src, "\n"))
			if !slices.Equal(got, c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestPythonFixesKeepTheCode(t *testing.T) {
	if ResolveNativeTool("python3") == "" {
		t.Skip("python3 not installed")
	}
	cases := []struct{ name, src, want string }{
		{"one of two names", "from os import path, sep\nprint(sep)\n", "from os import sep\nprint(sep)\n"},
		{"a line of its own in parentheses", "from os import (\n    path,\n    sep,\n)\nprint(sep)\n", "from os import (\n    sep,\n)\nprint(sep)\n"},
		{"the whole import", "import os\nimport sys\nprint(sys)\n", "import sys\nprint(sys)\n"},
		{"the first line", "import os\nprint(1)\n", "print(1)\n"},
		{"the only statement of a block", "def f():\n    import os\nf()\n", "def f():\n    pass\nf()\n"},
		{"a bare except on one line", "try:\n    pass\nexcept: pass\n", "try:\n    pass\nexcept Exception: pass\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, diags := pyProblems(t, "/p/m.py", c.src)
			var fixes []*QuickFix
			for _, d := range diags {
				if d.Fix != nil {
					fixes = append(fixes, d.Fix)
				}
			}
			if len(fixes) != 1 {
				t.Fatalf("want one fix, got %+v", diags)
			}
			lines, ok := fixes[0].Apply(strings.Split(c.src, "\n"))
			if got := strings.Join(lines, "\n"); !ok || got != c.want {
				t.Errorf("fixed:\n%s\nwant:\n%s", got, c.want)
			}
		})
	}
}

// The checks run in python3 with -I: a module of the project named like one they use is not run.
func TestPythonChecksRunNothingOfTheProject(t *testing.T) {
	if ResolveNativeTool("python3") == "" {
		t.Skip("python3 not installed")
	}
	dir := t.TempDir()
	ran := filepath.Join(dir, "ran")
	for _, mod := range []string{"json", "ast", "re"} {
		if err := os.WriteFile(filepath.Join(dir, mod+".py"), []byte("open("+strings.ReplaceAll(`"`+ran+`"`, `\`, `\\`)+", 'w')\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	got, _ := pyProblems(t, filepath.Join(dir, "m.py"), "import os\n")
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("a module of the project was run")
	}
	if !slices.Equal(got, []string{"PY-IMPORT os"}) {
		t.Errorf("got %q", got)
	}
}

func TestNoRenameOfKeywords(t *testing.T) {
	for _, c := range []struct {
		file, src string
		line, col int
		offered   bool
	}{
		{"/p/m.py", "try:\n    pass\nexcept: pass\n", 2, 0, false},
		{"/p/m.py", "match = 1\n", 0, 0, true},
		{"/p/m.c", "int main(void) { while (1) {} }\n", 0, 17, false},
		{"/p/m.c", "int size(void);\n", 0, 4, true},
	} {
		ctx := AnalyzeCodeActions(nil, c.file, c.src, c.line, c.col, 0, 0, 0, 0, false, nil, nil, nil)
		offered := false
		for _, a := range ctx.Actions {
			if a.ID == "rename-symbol" {
				offered = true
			}
		}
		if offered != c.offered {
			t.Errorf("%s at %d:%d (%q): rename offered %v", c.file, c.line, c.col, ctx.Token, offered)
		}
	}
}
