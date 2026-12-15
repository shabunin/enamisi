package analysis

import (
	"slices"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/platform"
)

// selected returns the content without the marks « and », and what is between them; a lone | is
// the cursor.
func selected(t *testing.T, marked string) (string, Selection) {
	t.Helper()
	if src, line, col := strings.Cut(marked, "|"); col {
		_, l, c := spot(t, marked)
		return src + line, Selection{l, c, l, c}
	}
	a, b := strings.Index(marked, "«"), strings.Index(marked, "»")
	if a < 0 || b < a {
		t.Fatalf("no selection in %q", marked)
	}
	src := marked[:a] + marked[a+len("«"):b] + marked[b+len("»"):]
	pos := func(i int) (int, int) { return strings.Count(src[:i], "\n"), i - strings.LastIndex(src[:i], "\n") - 1 }
	l1, c1 := pos(a)
	l2, c2 := pos(b - len("«"))
	return src, Selection{l1, c1, l2, c2}
}

func TestRefactorPython(t *testing.T) {
	if platform.ResolveTool("python3") == "" {
		t.Skip("python3 is not installed")
	}
	for _, c := range []struct {
		kind, name, marked, want string
	}{
		{"extract-function", "scaled", `class Shape:
    def area(self, scale: int):
        # the area
        «a = self.side * scale
        b = a + 1»
        return a, b
`, `class Shape:
    def scaled(self, scale: int):
        a = self.side * scale
        b = a + 1
        return a, b

    def area(self, scale: int):
        # the area
        a, b = self.scaled(scale)
        return a, b
`},
		{"extract-function", "first", `def find(xs):
    «for x in xs:
        if x:
            return x
    return None»
`, `def first(xs):
    for x in xs:
        if x:
            return x
    return None


def find(xs):
    return first(xs)
`},
		{"extract-function", "count", `def total(items):
    n = 0
    for it in items:
        «n += it»
    return n
`, `def count(n, it):
    n += it
    return n


def total(items):
    n = 0
    for it in items:
        n = count(n, it)
    return n
`},
		{"extract-function", "twice", "def f(a):\n    return sum(«x * 2 for x in a»)\n", "def twice(a):\n    return (x * 2 for x in a)\n\n\ndef f(a):\n    return sum(twice(a))\n"},
		{"extract-function", "load", "async def f(a):\n    return «await a.get()» + 1\n", "async def load(a):\n    return await a.get()\n\n\nasync def f(a):\n    return await load(a) + 1\n"},
		{"extract-variable", "size", "def f(a):\n    return g(«len(a) * 2», 1)\n", "def f(a):\n    size = len(a) * 2\n    return g(size, 1)\n"},
		{"extract-variable", "x", "print(«ʼї» + 1)\n", "x = ʼї\nprint(x + 1)\n"},
		{"inline", "", "def f(a):\n    s|ize = a * 2\n    return g(size, -size)\n", "def f(a):\n    return g(a * 2, -(a * 2))\n"},
		{"inline", "", "def f(a):\n    n = a + 1\n    return n|.bit_length()\n", "def f(a):\n    return (a + 1).bit_length()\n"},
	} {
		src, sel := selected(t, c.marked)
		res, err := refactorPython(c.kind, "/x.py", src, sel.Line, sel.Col, sel, c.name)
		if err != nil || res.Files["/x.py"] != c.want {
			t.Errorf("%s %s: %v\n%s", c.kind, c.marked, err, res.Files["/x.py"])
		}
	}

	for _, c := range []struct{ kind, marked, why string }{
		{"extract-function", "def f(xs):\n    for x in xs:\n        «if x:\n            break»\n", "a `break` of a loop"},
		{"extract-function", "def f(x):\n    «if x:\n        return 1»\n    return 2\n", "returns in some cases"},
		{"extract-function", "def f(x):\n    if x:\n        y = 1\n    «print(y)»\n", "`y` may have no value"},
		{"extract-function", "def f(x):\n    «y = x»\n    def g():\n        return y\n    return g\n", "`y` is also used by a function"},
		{"extract-function", "def f():\n    try:\n        «a = 1\n        b = g()»\n    except E:\n        pass\n    return a\n", "where errors are handled"},
		{"extract-function", "class A:\n    «x = 1»\n", "body of a class"},
		{"extract-function", "def f():\n    «yield 1»\n", "`yield`"},
		{"extract-function", "def f(x):\n    «x = 1»; y = 2\n    return x\n", "on a line with others"},
		{"extract-variable", "def f(a):\n    return a and «a.b»\n", "only in some cases"},
		{"extract-variable", "def f(a):\n    while «a.next()»:\n        pass\n", "the condition of a loop"},
		{"extract-variable", "def f(a):\n    return [«x + 1» for x in a]\n", "inside a comprehension"},
		{"extract-variable", "print(f(), «g()»)\n", "evaluated before `f()`"},
		{"extract-variable", "def f(a):\n    «a = 1»\n", "select an expression"},
		{"extract-variable", "def f(a):\n    v = «a»\n    return v\n", "there is a 'v' already"},
		{"inline", "def f(a):\n    x| = []\n    x.append(a)\n    return x\n", "several of it"},
		{"inline", "def f(a):\n    x| = g()\n    h()\n    return x\n", "may change its value"},
		{"inline", "def f(a):\n    x| = a\n    a = 2\n    return x\n", "changes before it is used"},
		{"inline", "def f(a):\n    x| = a\n    x = 2\n    return x\n", "gets a value in 2 places"},
		{"inline", "def f(a):\n    x| = a\n    return f\"{x=}\"\n", "formatted string"},
		{"inline", "x| = 1\nprint(x)\n", "not a local variable"},
		{"inline", "def f(a)\n    x| = 1\n", "syntax error in line 1"},
	} {
		src, sel := selected(t, c.marked)
		_, err := refactorPython(c.kind, "/x.py", src, sel.Line, sel.Col, sel, "v")
		if err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s %s: %v", c.kind, c.marked, err)
		}
	}

	src, sel := selected(t, "def f(a):\n    return «a + 1»\n")
	if got := PythonRefactorings(src, sel); !slices.Equal(got, []string{"extract-function", "extract-variable"}) {
		t.Errorf("applicable: %v", got)
	}
	src, sel = selected(t, "def f(a):\n    b = a + 1\n    return |b\n")
	if got := PythonRefactorings(src, sel); !slices.Equal(got, []string{"inline"}) {
		t.Errorf("applicable: %v", got)
	}
}
