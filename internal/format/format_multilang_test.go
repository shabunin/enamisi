package format

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/shabunin/enamisi/internal/platform"
)

func init() { toolTimeout = 2 * time.Minute } // all packages are tested at once, and start many programs

func need(t *testing.T, tool string) {
	t.Helper()
	if platform.ResolveTool(tool) == "" {
		t.Skip(tool + " is not installed")
	}
}

// same checks code, and that doing it again changes nothing.
func same(t *testing.T, do func(string) Result, src, want string) {
	t.Helper()
	res := do(src)
	if res.Err != nil || res.Code != want {
		t.Fatalf("got %v:\n%s\nwant:\n%s", res.Err, res.Code, want)
	}
	if again := do(res.Code); again.Err != nil || again.Changed {
		t.Errorf("not stable: %v\n%s", again.Err, again.Code)
	}
}

func TestPythonFormat(t *testing.T) {
	need(t, "python3")
	if platform.ResolveTool("ruff") != "" {
		t.Skip("ruff does it")
	}
	if platform.ResolveTool("black") != "" {
		t.Skip("black does it")
	}
	do := func(src string) Result { res, _ := FormatPython("/tmp/a.py", src); return res }
	same(t, do,
		"import os\ndef a(x):\n\tif x:\n\t  return  [1,\n\t\t2]   \n\ts = '''a  \n\tb\n\n\n\n'''\n# about b\n@dec\ndef b(): pass\n\n\n\n\n\nx = f'''{1}  \n\t'''\n\n\n",
		"import os\n\n\ndef a(x):\n    if x:\n        return  [1,\n\t\t2]\n    s = '''a  \n\tb\n\n\n\n'''\n\n\n# about b\n@dec\ndef b(): pass\n\n\nx = f'''{1}  \n\t'''\n")
	if res := do("def a(:\n"); res.Err == nil || res.Code != "def a(:\n" {
		t.Errorf("%+v", res)
	}
}

func TestPythonImports(t *testing.T) {
	need(t, "python3")
	if platform.ResolveTool("ruff") != "" {
		t.Skip("ruff does it")
	}
	do := func(src string) Result { res, _ := OrganizePythonImports("/tmp/a.py", src); return res }
	same(t, do,
		"\"\"\"Doc.\"\"\"\nfrom __future__ import annotations\nimport sys, os\nimport numpy as np\nfrom . import near\nfrom json import loads, dumps\nimport re  # noqa\n\nx = 1\nimport zlib; y = 2\n\ndef f(a: 'np.array'):\n    return sys.argv, dumps, near\n__all__ = ['exported']\nfrom a import exported\nfrom b import gone\n",
		"\"\"\"Doc.\"\"\"\nfrom __future__ import annotations\n\nimport sys\nfrom json import dumps\n\nimport numpy as np\n\nfrom . import near\nimport re  # noqa\n\nx = 1\nimport zlib; y = 2\n\ndef f(a: 'np.array'):\n    return sys.argv, dumps, near\n__all__ = ['exported']\nfrom a import exported\n")
	res, _ := OrganizePythonImports("/tmp/pkg/__init__.py", "from a import b\n")
	if res.Changed {
		t.Errorf("a package lost what it exports: %q", res.Code)
	}
}

func TestCIncludes(t *testing.T) {
	need(t, "cc")
	do := func(src string) Result { return OrganizeCIncludes(filepath.Join(t.TempDir(), "a.c"), src) }
	want := "/* about\n   malloc */\n#include <ctype.h>\n#include <stdint.h>\n#include <stdio.h>\n#include <stdlib.h>\n#include <string.h>\n\n#ifdef WIN\n#include <windows.h>\n#endif\n// uses exit and bool\nint main(void) {\n\tuint8_t x = 1;\n\tprintf(\"%d %zu\\n\", x, strlen(\"malloc\"));\n\treturn 0;\n}\n"
	if runtime.GOOS == "darwin" { // where <stdlib.h> has these types too, and the compiler misses nothing
		want = strings.Replace(want, "#include <stdint.h>\n", "", 1)
	}
	same(t, do,
		"/* about\n   malloc */\n#include <stdlib.h>\n#include <ctype.h>\n#include <stdlib.h>\n\n#ifdef WIN\n#include <windows.h>\n#endif\n// uses exit and bool\nint main(void) {\n\tuint8_t x = 1;\n\tprintf(\"%d %zu\\n\", x, strlen(\"malloc\"));\n\treturn 0;\n}\n",
		want)
	if res := do("int f(void);\n"); res.Err != nil || res.Changed {
		t.Errorf("%+v", res)
	}
	if res := do("int main(void) { puts(\"x\"); }\n"); !strings.HasPrefix(res.Code, "#include <stdio.h>\n\nint main") {
		t.Errorf("%+v", res)
	}
}

func TestAssemblyFormat(t *testing.T) {
	same(t, FormatASM,
		".text\n.global _start\n/* one;\n     two */\n_start:\nmov x0, #1 // stdout\nsvc #0\n\n\n",
		".text\n.global _start\n/* one;\n     two */\n_start:\n    mov     x0, #1                  // stdout\n    svc     #0\n")
	// In GNU x86 a semicolon separates statements, and a quote takes the next character.
	same(t, FormatASM,
		".text\nf:\nmovb $';', %al # semicolon\n.ascii \"a\\\"; b\"\n",
		".text\nf:\n    movb    $';', %al               # semicolon\n    .ascii  \"a\\\"; b\"\n")
	// Go's assembler keeps TEXT at the start of the line and indents by a tab.
	same(t, FormatASM,
		"#include \"textflag.h\"\n\n  TEXT ·add(SB), NOSPLIT, $0-24\n    MOVQ a+0(FP), AX // a\nMOVQ\tb+8(FP), BX\n\t// sum\n\tRET\n",
		"#include \"textflag.h\"\n\nTEXT ·add(SB), NOSPLIT, $0-24\n\tMOVQ a+0(FP), AX // a\n\tMOVQ\tb+8(FP), BX\n\t// sum\n\tRET\n")
	// NASM's comments start with a semicolon, and its strings may be quoted with apostrophes.
	same(t, FormatASM,
		"section .text\nglobal _start\n_start:\nmov rax, 60 ; exit\nmsg db 'a;b', 10\n",
		"section .text\nglobal _start\n_start:\n    mov     rax, 60                 ; exit\n    msg     db 'a;b', 10\n")
}

func TestGoImports(t *testing.T) {
	need(t, "go")
	root := t.TempDir()
	for name, src := range map[string]string{
		"go.mod":       "module example.com/m\n\ngo 1.21\n",
		"pkg/odd/x.go": "package even\n\nfunc F() {}\n",
		"pkg/own/x.go": "package own\n\nfunc F() {}\n",
		"other.go":     "package main\n\nvar sort struct{ Name string }\n",
	} {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	src := "// Package main.\npackage main\n\n// #include <stdio.h>\nimport \"C\"\n\nimport (\n\t\"os\"\n\n\t\"example.com/m/pkg/odd\" // kept\n\tstr \"strings\"\n\t_ \"embed\"\n)\n\nfunc main() {\n\teven.F()\n\town.F()\n\tstr.Fields(filepath.Base(sort.Name))\n\tvar json struct{ X int }\n\t_ = json.X\n\thttp.Get(\"\")\n}\n"
	file := filepath.Join(root, "main.go")
	if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T) {
		res := GoImports(file, src)
		if res.Err != nil {
			t.Fatal(res.Err)
		}
		for _, want := range []string{"// #include <stdio.h>\nimport \"C\"", "\"example.com/m/pkg/odd\" // kept", "str \"strings\"", "_ \"embed\"", "\"example.com/m/pkg/own\"", "\"path/filepath\"", "\"net/http\""} {
			if !strings.Contains(res.Code, want) {
				t.Errorf("no %q in\n%s", want, res.Code)
			}
		}
		for _, bad := range []string{`"os"`, `"sort"`, `encoding/json`} {
			if strings.Contains(res.Code, bad) {
				t.Errorf("%q in\n%s", bad, res.Code)
			}
		}
		if len(res.Added) != 3 || len(res.Removed) != 1 {
			t.Errorf("added %v, removed %v", res.Added, res.Removed)
		}
	}
	t.Run("goimports", func(t *testing.T) { need(t, "goimports"); check(t) })
	t.Run("without", func(t *testing.T) {
		noGoimports = true
		defer func() { noGoimports = false }()
		check(t)
	})
}

func TestGoImportsSameLineSpecsAndSingleLineBlock(t *testing.T) {
	need(t, "go")
	noGoimports = true
	defer func() { noGoimports = false }()

	dir := t.TempDir()
	file := filepath.Join(dir, "main.go")

	// Two unused imports on the same line near EOF previously produced overlapping deletions and panicked.
	nearEOF := "package main\n\nimport (\n\t_ \"embed\"\n\t\"fmt\"; \"os\"\n)\n"
	res := GoImports(file, nearEOF)
	if res.Err != nil || !strings.Contains(res.Code, `_ "embed"`) || strings.Contains(res.Code, `"fmt"`) || strings.Contains(res.Code, `"os"`) {
		t.Fatalf("same-line unused imports failed: err=%v\n%s", res.Err, res.Code)
	}

	// Single-line parenthesized block dropping one spec and adding a missing import must keep ')'.
	singleLine := "package main\n\nimport (\"fmt\"; \"os\")\n\nfunc main() { fmt.Println(strings.TrimSpace(\"x\")) }\n"
	res = GoImports(file, singleLine)
	if res.Err != nil || !strings.Contains(res.Code, `"fmt"`) || !strings.Contains(res.Code, `"strings"`) || strings.Contains(res.Code, `"os"`) {
		t.Fatalf("single-line import block failed: err=%v\n%s", res.Err, res.Code)
	}
}

func TestFormatAsmSlashStarSlashComment(t *testing.T) {
	src := "/*/\n  keep comment text intact\n*/\nmain:\nmov eax, 1\n"
	got := FormatASM(src).Code
	if !strings.Contains(got, "  keep comment text intact") {
		t.Fatalf("block comment after /*/ was corrupted:\n%s", got)
	}
}
