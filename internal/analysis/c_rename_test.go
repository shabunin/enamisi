package analysis

import (
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/platform"
)

func TestRenameC(t *testing.T) {
	shapes := map[string]string{
		"shape.h": "#ifndef SHAPE_H\n#define SHAPE_H\ntypedef struct point { int x, y; } point;\nstruct size { int x; };\n#define X_OF(p) ((p)->x)\n#define AREA 10\nint area(const point *p);\nextern int total;\nenum color { RED, GREEN };\n#endif\n",
		"shape.c": "#include \"shape.h\"\nint total;\nstatic int helper(int x) { return x; }\nint area(const point *p) { return helper(p->x) * p->y + AREA; }\n",
		"main.c":  "#include \"shape.h\"\nstatic int helper(void) { return RED; }\nint main(void) {\n\tpoint x = { .x = 1, .y = 2 };\n\tstruct size s = { .x = 3 };\n\treturn area(&x) + x.x + s.x + helper() + total;\n}\n",
		"own.c":   "static int total;\nint own(void) { return total; }\n",
	}
	with := func(file, old, marked string) map[string]string {
		out := make(map[string]string)
		for name, src := range shapes {
			out[name] = src
		}
		if !strings.Contains(out[file], old) {
			t.Fatalf("no %q in %s", old, file)
		}
		out[file] = strings.Replace(out[file], old, marked, 1)
		return out
	}
	for _, c := range []struct {
		name    string
		files   map[string]string
		to      string
		want    map[string][]string // parts of the files afterwards
		wantErr string
		cc      bool // it takes a compiler
	}{
		{
			name: "a local variable and not its namesakes",
			files: map[string]string{"a.c": `int x;
struct s { int x; };
int f(struct s *p, int n) {
	int y = x;
	int ^x = n; /* x */
	for (int x = 0; x < n; x++) { y += x; }
	if (x > 1) { int x = 2; y += x; }
	goto x;
x:
	p->x = x;
	return x + y + (struct s){ .x = x }.x;
}
int g(void) { return x; }
`},
			to:   "total",
			want: map[string][]string{"a.c": {"int x;", "int y = x;", "int total = n; /* x */", "for (int x = 0; x < n; x++) { y += x; }", "if (total > 1) { int x = 2; y += x; }", "goto x;", "p->x = total;", "return total + y", "(struct s){ .x = total }.x", "int g(void) { return x; }"}},
		},
		{
			name:  "a global and not a local with its name",
			files: map[string]string{"a.c": "int ^count;\n#define BUMP() (count++)\nint f(int count) { return count; }\nint g(void) {\n\tBUMP();\n\tint n = count;\n\t{ int count = 5; n += count; }\n#ifdef OTHER\n\tn += count;\n#else\n\tn -= count;\n#endif\n\treturn n + \"count\"[0];\n}\n"},
			to:    "number",
			want:  map[string][]string{"a.c": {"int number;", "(number++)", "f(int count) { return count; }", "int n = number;", "{ int count = 5; n += count; }", "n += number;", "n -= number;", "\"count\""}},
		},
		{
			name: "a function everywhere", files: with("main.c", "area(&x)", "^area(&x)"), to: "surface",
			want: map[string][]string{"shape.h": {"int surface(const"}, "shape.c": {"int surface(const"}, "main.c": {"surface(&x)"}},
		},
		{
			name: "a variable but not a private one", files: with("shape.h", "total", "^total"), to: "sum",
			want: map[string][]string{"shape.h": {"extern int sum;"}, "shape.c": {"int sum;"}, "main.c": {"+ sum;"}, "own.c": {"static int total;", "return total"}},
		},
		{
			name: "a private function", files: with("shape.c", "helper(p->x)", "^helper(p->x)"), to: "id",
			want: map[string][]string{"shape.c": {"static int id(", "return id("}, "main.c": {"static int helper(", "+ helper()"}},
		},
		{
			name: "a macro", files: with("shape.h", "AREA 10", "^AREA 10"), to: "EXTRA",
			want: map[string][]string{"shape.h": {"#define EXTRA 10"}, "shape.c": {"+ EXTRA;"}},
		},
		{
			name: "an enumerator", files: with("main.c", "RED", "^RED"), to: "BLUE",
			want: map[string][]string{"shape.h": {"{ BLUE, GREEN }"}, "main.c": {"return BLUE;"}},
		},
		{
			name: "a type but not the tag", files: with("main.c", "point x", "^point x"), to: "spot",
			want: map[string][]string{"shape.h": {"struct point {", "} spot;", "const spot *p"}, "shape.c": {"const spot *p"}, "main.c": {"spot x ="}},
		},
		{
			name: "a tag", files: with("main.c", "struct size s", "struct ^size s"), to: "extent",
			want: map[string][]string{"shape.h": {"struct extent {"}, "main.c": {"struct extent s"}},
		},
		{
			name: "a member that one struct has", files: with("shape.c", "p->y", "p->^y"), to: "top",
			want: map[string][]string{"shape.h": {"int x, top;"}, "shape.c": {"p->top"}, "main.c": {".top = 2"}},
		},
		{
			name: "a member that several structs have", files: with("main.c", "x.x", "x.^x"), to: "left", cc: true,
			want: map[string][]string{"shape.h": {"int left, y;", "struct size { int x; }"}, "shape.c": {"helper(p->left)"}, "main.c": {"point x = { .left = 1", "{ .x = 3 }", "x.left + s.x"}},
		},
		{
			name:  "a parameter in a prototype and a definition",
			files: map[string]string{"a.c": "int f(int n, int (*cb)(int n));\nint f(int ^n, int (*cb)(int n)) { return cb(n); }\n"},
			to:    "count",
			want:  map[string][]string{"a.c": {"int f(int n, int (*cb)(int n));", "int f(int count, int (*cb)(int n)) { return cb(count); }"}},
		},
		{
			name:  "a label",
			files: map[string]string{"a.c": "int f(int end) {\n\tif (end) goto ^end;\n\tend = 1;\nend:\n\treturn end;\n}\nvoid g(void) { goto end; end: ; }\n"},
			to:    "done",
			want:  map[string][]string{"a.c": {"goto done;", "done:", "return end;", "goto end; end: ;"}},
		},
		{
			name:  "macro parameters and loops",
			files: map[string]string{"a.c": "#define EACH(i, n) for (int i = 0; i < (n); i++)\nint f(int ^n) {\n\tint s = 0;\n\tEACH(k, n) { s += k + n; }\n\tEACH(n, 3) s += n;\n\treturn s;\n}\n"},
			to:    "max",
			want:  map[string][]string{"a.c": {"#define EACH(i, n) for (int i = 0; i < (n); i++)", "int f(int max)", "EACH(k, max) { s += k + max; }"}},
		},
		{
			name: "taken in the block", files: map[string]string{"a.c": "int f(void) { int ^a = 1, b = 2; return a + b; }\n"}, to: "b", wantErr: "already",
		},
		{
			name: "taken in an inner block", files: map[string]string{"a.c": "int f(void) { int ^a = 1; { int b = 2; return a + b; } }\n"}, to: "b", wantErr: "something else",
		},
		{
			name: "hides a global", files: map[string]string{"a.c": "int b;\nint f(void) { int ^a = 1; return a + b; }\n"}, to: "b", wantErr: "something else",
		},
		{name: "taken global", files: with("shape.h", "total", "^total"), to: "area", wantErr: "already"},
		{name: "taken member", files: with("shape.c", "p->y", "p->^y"), to: "x", wantErr: "already"},
		{name: "a macro's name", files: with("shape.c", "int x)", "int ^x)"), to: "AREA", wantErr: "macro"},
		{name: "a keyword", files: map[string]string{"a.c": "int ^a;\n"}, to: "while", wantErr: "not a valid"},
		{name: "a library's", files: map[string]string{"a.c": "#include <stdio.h>\nint f(void) { return ^puts(\"\"); }\n"}, to: "say", wantErr: "not declared"},
		{name: "a header's name", files: map[string]string{"a.c": "#include <stdio.h>\nint ^f(int c) { return getchar() + c; }\n"}, to: "puts", wantErr: "not compile", cc: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			if platform.ResolveTool("cc") == "" && c.cc {
				t.Skip("there is no C compiler")
			}
			got, _, err := markedRename(t, c.files, c.to, RenameC)
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("got %v %q, want an error about %q", err, got, c.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for name, parts := range c.want {
				for _, part := range parts {
					if !strings.Contains(got[name], part) {
						t.Errorf("no %q in %s:\n%s", part, name, got[name])
					}
				}
			}
		})
	}
}

func TestRenameAssembly(t *testing.T) {
	files := map[string]string{
		"a.s": ".globl ^work\nwork: # work\n\tmov $1, %eax\n.Lwork2:\n\tjmp .Lwork2 // work\nmsg: .ascii \"work\"\n\tret\n",
		"b.s": "\tcall work\n\tcall worker\n",
	}
	got, res, err := markedRename(t, files, "job", RenameAssembly)
	if err != nil || res.Count != 3 || got["b.s"] != "\tcall job\n\tcall worker\n" || !strings.HasPrefix(got["a.s"], ".globl job\njob: # work") && !strings.HasPrefix(got["a.s"], ".globl job\njob: ") || !strings.Contains(got["a.s"], "\"work\"") {
		t.Errorf("%v %q", err, got)
	}
	if _, _, err := markedRename(t, files, "worker", RenameAssembly); err == nil {
		t.Error("took a name that there is already")
	}
}
