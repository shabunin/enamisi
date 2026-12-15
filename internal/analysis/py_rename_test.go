package analysis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/platform"
)

// pyRename renames what is marked with ^ in one of the files, and returns all files afterwards, with
// those that changed, joined.
func pyRename(t *testing.T, files map[string]string, newName string) (map[string]string, RenameResult, error) {
	t.Helper()
	if platform.ResolveTool("python3") == "" {
		t.Skip("python3 is not installed")
	}
	return markedRename(t, files, newName, RenamePython)
}

type renamer func(fsys fs.FileSystem, projectRoot string, files []string, overrides map[string]string, filePath string, line, col int, oldName, newName string) (RenameResult, error)

func markedRename(t *testing.T, files map[string]string, newName string, rename renamer) (map[string]string, RenameResult, error) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	active, old := "", ""
	line, col := 0, 0
	after := make(map[string]string)
	for name, src := range files {
		path := filepath.Join(root, name)
		if i := strings.Index(src, "^"); i >= 0 && active == "" {
			src = src[:i] + src[i+1:]
			active = path
			line = strings.Count(src[:i], "\n")
			col = i - strings.LastIndex(src[:i], "\n") - 1
			end := i
			for end < len(src) && isIdentByte(src[end]) {
				end++
			}
			old = src[i:end]
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
		after[name] = src
	}
	res, err := rename(fs.NewOSFS(), root, paths, nil, active, line, col, old, newName)
	for path, src := range res.Files {
		rel, _ := filepath.Rel(root, path)
		after[filepath.ToSlash(rel)] = src
	}
	return after, res, err
}

func TestRenamePython(t *testing.T) {
	for _, c := range []struct {
		name       string
		files      map[string]string
		to         string
		want       map[string]string // what the files become
		wantErr    string
		wantPlaces int // not changed, but reported
	}{
		{
			name:  "a local variable and not its namesakes",
			files: map[string]string{"a.py": "x = 1\ndef f(y):\n    ^x = y\n    def g():\n        nonlocal x\n        x += 1\n        return [x for _ in y], [x for x in y], f'{x} x'  # x\n    return x, o.x, f(x=2)\nclass C:\n    x = x\n"},
			to:    "total",
			want:  map[string]string{"a.py": "x = 1\ndef f(y):\n    total = y\n    def g():\n        nonlocal total\n        total += 1\n        return [total for _ in y], [x for x in y], f'{total} x'  # x\n    return total, o.x, f(x=2)\nclass C:\n    x = x\n"},
		},
		{
			name: "a global across files",
			files: map[string]string{
				"pkg/__init__.py": "from .core import limit\n__all__ = ['limit']\n",
				"pkg/core.py":     "^limit = 1\ndef f(limit):\n    return limit\ndef g():\n    global limit\n    limit = 2\n",
				"main.py":         "import pkg.core\nimport pkg.core as pc\nfrom pkg import core, limit\nfrom pkg.core import limit as lim\nprint(limit, pkg.core.limit, pc.limit, core.limit, lim, other.limit)\n",
				"star.py":         "from pkg.core import *\nprint(limit)\n",
				"not.py":          "limit = 3\nprint(limit)\n",
			},
			to: "bound",
			want: map[string]string{
				"pkg/__init__.py": "from .core import bound\n__all__ = ['bound']\n",
				"pkg/core.py":     "bound = 1\ndef f(limit):\n    return limit\ndef g():\n    global bound\n    bound = 2\n",
				"main.py":         "import pkg.core\nimport pkg.core as pc\nfrom pkg import core, bound\nfrom pkg.core import bound as lim\nprint(bound, pkg.core.bound, pc.bound, core.bound, lim, other.limit)\n",
				"star.py":         "from pkg.core import *\nprint(bound)\n",
				"not.py":          "limit = 3\nprint(limit)\n",
			},
		},
		{
			name: "from where it is imported",
			files: map[string]string{
				"core.py": "def run(): pass\n",
				"main.py": "from core import run\n^run()\n",
			},
			to:   "go",
			want: map[string]string{"core.py": "def go(): pass\n", "main.py": "from core import go\ngo()\n"},
		},
		{
			name:  "an import of something else",
			files: map[string]string{"a.py": "import json, os.path\nfrom sys import argv\n^json.loads(argv[0])\n"},
			to:    "j",
			want:  map[string]string{"a.py": "import json as j, os.path\nfrom sys import argv\nj.loads(argv[0])\n"},
		},
		{
			name: "a method of a class and those that inherit it",
			files: map[string]string{
				"a.py": "class A:\n    def ^size(self):\n        return self.size\nclass Other:\n    size = 1\n",
				"b.py": "from a import A, Other\nclass B(A):\n    def size(self):\n        return super().size() + self.size()\ndef f(p: A, q: Other, r, size):\n    a, b = A(), 'x'\n    c = B()\n    return p.size() + q.size + r.size + c.size() + A.size + size\n",
			},
			to: "length",
			want: map[string]string{
				"a.py": "class A:\n    def length(self):\n        return self.length\nclass Other:\n    size = 1\n",
				"b.py": "from a import A, Other\nclass B(A):\n    def length(self):\n        return super().length() + self.length()\ndef f(p: A, q: Other, r, size):\n    a, b = A(), 'x'\n    c = B()\n    return p.length() + q.size + r.size + c.length() + A.length + size\n",
			},
			wantPlaces: 1,
		},
		{
			name:  "an attribute that only one class has",
			files: map[string]string{"a.py": "class A:\n    def __init__(self):\n        self.weight = 1\ndef f(a):\n    return a.^weight\n"},
			to:    "mass",
			want:  map[string]string{"a.py": "class A:\n    def __init__(self):\n        self.mass = 1\ndef f(a):\n    return a.mass\n"},
		},
		{
			name: "a parameter and the calls that name it",
			files: map[string]string{
				"a.py": "class A:\n    def __init__(self, n): self.n = n\n    def m(self, n=0): return n\ndef f(^n, *, k=1):\n    return n + k\nf(n=1)\ng(n=2)\n",
				"b.py": "import a\nfrom a import f, A\nf(n=3, k=n)\na.f(n=4)\nA(n=5).m(n=6)\n",
			},
			to: "count",
			want: map[string]string{
				"a.py": "class A:\n    def __init__(self, n): self.n = n\n    def m(self, n=0): return n\ndef f(count, *, k=1):\n    return count + k\nf(count=1)\ng(n=2)\n",
				"b.py": "import a\nfrom a import f, A\nf(count=3, k=n)\na.f(count=4)\nA(n=5).m(n=6)\n",
			},
		},
		{
			name:  "a parameter of a method",
			files: map[string]string{"a.py": "class A:\n    def __init__(self, ^n): self.n = n\nA(n=5).n\n"},
			to:    "count",
			want:  map[string]string{"a.py": "class A:\n    def __init__(self, count): self.n = count\nA(count=5).n\n"},
		},
		{
			name:  "a field of a data class",
			files: map[string]string{"a.py": "@dataclass\nclass P:\n    ^x: int = 0\nprint(P(x=1).x, Q(x=2))\n"},
			to:    "left",
			want:  map[string]string{"a.py": "@dataclass\nclass P:\n    left: int = 0\nprint(P(left=1).left, Q(x=2))\n"},
		},
		{
			name:  "names in annotations, patterns and handlers",
			files: map[string]string{"a.py": "class ^Node:\n    next: 'list[Node]'\ndef f(x: \"Node\") -> Node:\n    match x:\n        case Node(y=1) as z: return z\n    return 'Node'\n"},
			to:    "Item",
			want:  map[string]string{"a.py": "class Item:\n    next: 'list[Item]'\ndef f(x: \"Item\") -> Item:\n    match x:\n        case Item(y=1) as z: return z\n    return 'Node'\n"},
		},
		{
			name: "qualified string annotation does not corrupt later attribute",
			files: map[string]string{
				"mod.py": "class ^Foo:\n    pass\n",
				"use.py": "import mod\nx: \"mod.Foo\"\nclass Other:\n    Foo = 1\n",
			},
			to: "Bar",
			want: map[string]string{
				"mod.py": "class Bar:\n    pass\n",
				"use.py": "import mod\nx: \"mod.Bar\"\nclass Other:\n    Foo = 1\n",
			},
		},
		{
			name:  "prefixed string literals with matching 1-letter name",
			files: map[string]string{"a.py": "__all__ = [r\"r\"]\nclass ^r:\n    pass\nx: r\"r\"\n"},
			to:    "item",
			want:  map[string]string{"a.py": "__all__ = [r\"item\"]\nclass item:\n    pass\nx: r\"item\"\n"},
		},
		{
			name:  "exception and walrus",
			files: map[string]string{"a.py": "é = 'é'; try_ = 1\ntry:\n    pass\nexcept (OSError, ValueError) as ^err:\n    print(é, err, [err := 1 for _ in é], err)\n"},
			to:    "e",
			want:  map[string]string{"a.py": "é = 'é'; try_ = 1\ntry:\n    pass\nexcept (OSError, ValueError) as e:\n    print(é, e, [e := 1 for _ in é], e)\n"},
		},
		{name: "taken", files: map[string]string{"a.py": "def f():\n    ^a = 1\n    b = 2\n    return a + b\n"}, to: "b", wantErr: "already"},
		{name: "taken by a parameter", files: map[string]string{"a.py": "^a = 1\ndef f(b):\n    return a + b\n"}, to: "b", wantErr: "something else"},
		{name: "hides a built-in function", files: map[string]string{"a.py": "def f(^a):\n    return len(a)\n"}, to: "len", wantErr: "something else"},
		{name: "taken member", files: map[string]string{"a.py": "class A:\n    def ^a(self): self.b = 1\n"}, to: "b", wantErr: "already"},
		{name: "keyword", files: map[string]string{"a.py": "^a = 1\n"}, to: "class", wantErr: "not a valid"},
		{name: "built-in", files: map[string]string{"a.py": "^len(x)\n"}, to: "size", wantErr: "built into"},
		{name: "special", files: map[string]string{"a.py": "class A:\n    def ^__init__(self): pass\n"}, to: "init", wantErr: "special"},
		{name: "foreign", files: map[string]string{"a.py": "import os\nos.^getcwd()\n"}, to: "cwd", wantErr: "not defined in this project"},
		{name: "ambiguous", files: map[string]string{"a.py": "class A:\n    def go(self): pass\nclass B:\n    def go(self): pass\ndef f(x): x.^go()\n"}, to: "run", wantErr: "several classes"},
		{name: "broken", files: map[string]string{"a.py": "def f(:\n    ^x = 1\n"}, to: "y", wantErr: "syntax error"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, res, err := pyRename(t, c.files, c.to)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("got %v %q, want an error about %q", err, got, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for name, want := range c.want {
				if got[name] != want {
					t.Errorf("%s:\n%s\nwant:\n%s", name, got[name], want)
				}
			}
			if len(res.Left) != c.wantPlaces {
				t.Errorf("left %v", res.Left)
			}
		})
	}
}
