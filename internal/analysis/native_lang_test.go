package analysis

import (
	"maps"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/platform"
)

func TestNativePythonASTDiagnosticsQuickActionsAndRename(t *testing.T) {
	if ResolveNativeTool("python3") == "" {
		t.Skip("python3 not installed on host")
	}

	src := `import os
import json

def greet(name: str, items=[]) -> str:
    """Say hello."""
    try:
        if len(name) > 0:
            return json.dumps({"hi": name})
        else:
            return "empty"
    except:
        return "err"
`
	// 1. Real Python AST diagnostics: unused `os`, mutable default `items=[]`, bare `except:` with QuickFixes
	diags := AnalyzeFile("/tmp/demo.py", src)
	hasUnused, hasMut, hasBare := false, false, false
	for _, d := range diags {
		switch d.Code {
		case "PY-IMPORT":
			hasUnused = true
			if d.Fix == nil {
				t.Fatalf("expected QuickFix for PY-IMPORT")
			}
		case "PY-WARN01":
			hasMut = true
		case "PY-WARN02":
			hasBare = true
			if d.Fix == nil || !strings.Contains(d.Fix.Replacement, "except Exception:") {
				t.Fatalf("expected except Exception QuickFix, got %+v", d.Fix)
			}
		}
	}
	if !hasUnused || !hasMut || !hasBare {
		t.Fatalf("expected unused=%v mut=%v bare=%v in Python AST diags: %+v", hasUnused, hasMut, hasBare, diags)
	}

	// 2. Real Python AST symbols
	syms := ExtractFileSymbols("/tmp/demo.py", src)
	if len(syms) == 0 || syms[0].Name != "greet" || !strings.Contains(syms[0].Signature, "-> str") {
		t.Fatalf("expected typed AST symbol for greet, got %+v", syms)
	}

	// 3. Python AST spans + Quick Action: invert if
	spans := PythonASTSpansAt("/tmp/demo.py", src, 7)
	if len(spans) == 0 || spans[0].Kind != "if" {
		t.Fatalf("expected innermost AST span to be `if` at line 7, got %+v", spans)
	}
	ctx := AnalyzeCodeActions(nil, "/tmp/demo.py", src, 6, 8, 6, 0, 9, 25, true, nil, diags, nil)
	var inv *CodeAction
	for i := range ctx.Actions {
		if ctx.Actions[i].ID == "invert-py-if" {
			inv = &ctx.Actions[i]
			break
		}
	}
	if inv == nil || inv.Edit == nil || !strings.Contains(inv.Edit.NewText, "if len(name) <= 0:") {
		t.Fatalf("expected invert-py-if to produce `if len(name) <= 0:`, got %+v", inv)
	}

	// 5. Real Python stdlib docs & dot-member completions
	pyIdx := GetPythonDocIndex(false)
	if pyIdx == nil || pyIdx.TotalCount < 100 {
		t.Fatalf("expected real Python stdlib doc index with 100+ symbols, got %+v", pyIdx)
	}
	comps := CompleteNative("/tmp/demo.py", "import json\njson.dum", 1, 8, nil)
	foundDumps := false
	for _, c := range comps {
		if c.Label == "dumps" {
			foundDumps = true
			break
		}
	}
	if !foundDumps {
		t.Fatalf("expected real `json.dumps` dot-completion, got %+v", comps)
	}
}

func TestNativeCAndASMDiagnosticsHeadersAndActions(t *testing.T) {
	// 2. Real GCC -fsyntax-only diagnostics (when gcc is installed)
	if ResolveNativeTool("gcc") != "" {
		badC := "int main(void) {\n    printf(\"hi\\n\");\n    return 0;\n}\n"
		diags := AnalyzeFile("/tmp/bad.c", badC)
		if len(diags) == 0 {
			t.Fatalf("expected real gcc -fsyntax-only diagnostic for missing stdio.h")
		}
	}

	// 3. Real /usr/include header index & gd resolution (when /usr/include/stdio.h exists)
	if ch := GetCHeaderIndex(false); ch != nil {
		sym := ResolveNativeDefinition("/tmp/demo.c", "#include <stdio.h>\nint main(){ printf(\"a\"); }\n", 0, 12)
		if sym == nil || !strings.HasSuffix(sym.FilePath, "stdio.h") {
			t.Fatalf("expected gd on #include <stdio.h> to resolve to /usr/include/stdio.h, got %+v", sym)
		}
	}

	// 4. ASM AArch64 ISA hover & label actions
	sig, doc, ok := LookupAsmDoc("stp")
	if !ok || !strings.Contains(sig, "stp") || doc == "" {
		t.Fatalf("expected AArch64 stp opcode hover doc, got ok=%v sig=%q doc=%q", ok, sig, doc)
	}
	asmSrc := ".text\nmy_fn:\n    mov x0, #42\n    ret\n"
	asmCtx := AnalyzeCodeActions(nil, "/tmp/demo.s", asmSrc, 2, 4, 0, 0, 0, 0, false, nil, nil, nil)
	hasSelectLabel, hasDisasm := false, false
	for _, a := range asmCtx.Actions {
		if a.ID == "select-asm-label" {
			hasSelectLabel = true
		}
		if a.Kind == ActionKindDisassemble {
			hasDisasm = true
		}
	}
	if !hasSelectLabel || !hasDisasm {
		t.Fatalf("expected select-asm-label=%v and disassemble=%v in ASM quick actions", hasSelectLabel, hasDisasm)
	}
}

func TestPythonPEP484TypeChecker(t *testing.T) {
	if ResolveNativeTool("python3") == "" {
		t.Skip("python3 not installed on host")
	}
	src := `def compute_score(base: int, bonus: int = "wrong_default") -> int:
    total: int = "not_an_int"
    if base > 0:
        return "bad_return"
    return total + bonus

res = compute_score("bad_arg")
print(res)
`
	diags := AnalyzeFile("/tmp/pep484_demo.py", src)
	var typeMsgs []string
	for _, d := range diags {
		if d.Code == "PY-TYPE" {
			typeMsgs = append(typeMsgs, d.Message)
		}
	}
	if len(typeMsgs) < 4 {
		t.Fatalf("expected 4 PY-TYPE diagnostics (default param, AnnAssign, return type, call arg), got %d: %+v", len(typeMsgs), diags)
	}
}

func TestCStructMemberCompletionAcrossHeaders(t *testing.T) {
	tmpDir := t.TempDir()
	hdrPath := tmpDir + "/packet.h"
	hdrSrc := `typedef struct Packet {
    unsigned int seq_id;
    const char *payload_ptr;
    int checksum_crc;
} Packet_t;
`
	syms := extractCSymbols(hdrPath, hdrSrc)
	foundField := false
	for _, s := range syms {
		if s.Kind == SymField && s.Name == "payload_ptr" && (s.Receiver == "Packet" || s.Receiver == "Packet_t") {
			foundField = true
			break
		}
	}
	if !foundField {
		t.Fatalf("expected extractCSymbols to extract SymField payload_ptr for Packet/Packet_t, got %+v", syms)
	}

	idx := &ProjectIndex{
		ProjectRoot: tmpDir,
		Symbols:     syms,
		ByName:      make(map[string][]Symbol),
		ByFile:      map[string][]Symbol{hdrPath: syms},
		ByReceiver:  make(map[string][]Symbol),
	}
	for _, s := range syms {
		idx.ByName[s.Name] = append(idx.ByName[s.Name], s)
		if s.Receiver != "" {
			idx.ByReceiver[s.Receiver] = append(idx.ByReceiver[s.Receiver], s)
		}
	}

	cSrc := `#include "packet.h"
int process(struct Packet *pkt, Packet_t local_pkt) {
    pkt->pay
    local_pkt.check
    return 0;
}
`
	arrowComps := CompleteNative(tmpDir+"/main.c", cSrc, 2, 12, idx)
	if len(arrowComps) == 0 || arrowComps[0].Label != "payload_ptr" || arrowComps[0].Kind != SymField {
		t.Fatalf("expected C arrow member completion 'pkt->pay' -> 'payload_ptr', got %+v", arrowComps)
	}

	dotComps := CompleteNative(tmpDir+"/main.c", cSrc, 3, 19, idx)
	if len(dotComps) == 0 || dotComps[0].Label != "checksum_crc" || dotComps[0].Kind != SymField {
		t.Fatalf("expected C dot member completion 'local_pkt.check' -> 'checksum_crc', got %+v", dotComps)
	}
}

// Without Jedi a Python name is completed from the names of the project. What the file itself
// declares comes first, a method is offered only after a dot, and after a dot nothing else is:
// "to" used to give the method token of another file before the function total of this one,
// and what it put in was an undefined name.
func TestPythonGuessesKnowAMethodFromAName(t *testing.T) {
	here, there := "/p/shapes.py", "/p/lexer.py"
	idx := &ProjectIndex{Symbols: []Symbol{
		{Name: "token", Kind: SymMethod, Receiver: "Lexer", FilePath: there},
		{Name: "to_bytes", Kind: SymFunc, FilePath: there},
		{Name: "total", Kind: SymFunc, FilePath: there, Signature: "def total()"},
		{Name: "total", Kind: SymFunc, FilePath: here, Signature: "def total(shapes)"},
		{Name: "area", Kind: SymMethod, Receiver: "Circle", FilePath: here},
		{Name: "arc", Kind: SymFunc, FilePath: here},
		{Name: "argument", Kind: SymMethod, Receiver: "Lexer", FilePath: there},
	}}
	labels := func(src string) (got []string, first CompletionItem) {
		items := CompleteNative(here, src, 0, len(src), idx)
		for _, it := range items {
			got = append(got, it.Label)
		}
		if len(items) > 0 {
			first = items[0]
		}
		return got, first
	}

	got, first := labels("    return x + to")
	if first.Label != "total" || first.Detail != "def total(shapes)" {
		t.Errorf("a name is completed first to %q (%s), of %v", first.Label, first.Detail, got)
	}
	for _, l := range got {
		if l == "token" {
			t.Errorf("a method is offered for a name: %v", got)
		}
	}
	if strings.Join(got[:2], " ") != "total to_bytes" {
		t.Errorf("the names of the project do not follow those of the file: %v", got)
	}

	got, _ = labels("        result += shape.ar")
	if strings.Join(got, " ") != "area argument" {
		t.Errorf("after a dot %v is offered, want the methods, that of this file first", got)
	}
	// A function of C needs no object: there the names of the project are all offered.
	cIdx := &ProjectIndex{Symbols: []Symbol{{Name: "total", Kind: SymFunc, FilePath: "/p/a.c"}}}
	if items := CompleteNative("/p/b.c", "    x = p.to", 0, 12, cIdx); len(items) == 0 || items[0].Label != "total" {
		t.Errorf("C after a dot: %+v", items)
	}
}

// The outline of a C file has every function of it. It had none of those whose body is on the
// line of the header, and it lost the functions that came after a struct was named in a header
// before a brace, or after a struct ended with something else than "} name;": on 8,060 C files
// of the kernel, of Go and of systemtap it found 15,038 functions of 22,256.
func TestCOutlineHasEveryFunction(t *testing.T) {
	src := `#include <stdio.h>

struct point { int x, y; };

struct packed {
	int a;
	union {
		int b;
		char c;
	} u;
	int d;
} __attribute__((packed));

typedef struct {
	int n;
} *Stat;

struct point origin = {
	0, 0
};

#define DEFINE_GETTER(name) \
	static inline int name(void) { \
		return 0; \
	}

/*
   What follows is to
   be done by inflate(). (So next_in and avail_in may be modified, but next_out
   and avail_out are unused and unchanged.) See http://example.com/x for more.
int in_a_comment(void) { return 0; }
*/
static const char *headers = "/usr/include/*.h"; // not the start of /* a comment

int two(void) { return 2; }
void none(void) {} /* the one that does nothing */
static int noted(int a) { // why
	return a;
}

struct point *make(void)
{
	return 0;
}

static void spread(struct point *a,
		   struct point *b __attribute__((unused)))
{
	if (a) { two(); }
	else if (b) { none(); }
	for (;;) { two(); }
	*a = (struct point) { 1, 2 };
	return noted(1);
}

int last(void)
{
	return 0;
}
`
	var funcs, structs, fields []string
	for _, s := range extractCSymbols("/p/main.c", src) {
		switch s.Kind {
		case SymFunc:
			funcs = append(funcs, s.Name)
		case SymStruct:
			structs = append(structs, s.Name)
		case SymField:
			fields = append(fields, s.Receiver+"."+s.Name)
		}
	}
	if got := strings.Join(funcs, " "); got != "two none noted make spread last" {
		t.Errorf("the functions are %q", got)
	}
	if got := strings.Join(structs, " "); got != "point packed Stat" {
		t.Errorf("the structs are %q", got)
	}
	if got := strings.Join(fields, " "); got != "packed.a packed.b packed.c packed.d Stat.n" {
		t.Errorf("the fields are %q", got)
	}
}

// A jump to a Python declaration lands on its name, as one to a Go or a C declaration does,
// and not on "def". Of two functions of a name it goes to the one the file imports, then to
// the one of the file itself: it went to the first of the project.
func TestPythonJumpLandsOnTheNameMeant(t *testing.T) {
	here := "class Circle:\n    def area(self):\n        return 1\n\n\nasync def total(shapes):\n    return 0\n\n\nprint(total([]))\n"
	if ResolveNativeTool("python3") != "" {
		at := map[string]int{}
		for _, s := range ExtractPythonSymbolsNative("/p/shapes.py", here) {
			at[s.Name] = s.Col
		}
		if at["Circle"] != 7 || at["area"] != 9 || at["total"] != 11 {
			t.Errorf("the names are at columns %v", at)
		}
	}
	for _, c := range []struct {
		line, name string
		from, want int
	}{
		{"def total(shapes):", "total", 1, 5},
		{"    async def area(self):", "area", 5, 15},
		{"def de(de):", "de", 1, 5}, // not the de of def
		{"LIMIT = 3", "LIMIT", 1, 1},
		{"def other():", "total", 1, 1},
	} {
		if got := nameColumn(c.line, c.name, c.from); got != c.want {
			t.Errorf("%q in %q is at column %d, want %d", c.name, c.line, got, c.want)
		}
	}

	idx := &ProjectIndex{ByName: map[string][]Symbol{"total": {
		{Name: "total", Kind: SymFunc, FilePath: "/p/pkg/lexer.py", Line: 3, Col: 5},
		{Name: "total", Kind: SymFunc, FilePath: "/p/other.py", Line: 1, Col: 5},
		{Name: "total", Kind: SymFunc, FilePath: "/p/shapes.py", Line: 6, Col: 11},
		{Name: "total", Kind: SymFunc, FilePath: "/q/main.c", Line: 9, Col: 5},
	}}}
	where := func(file, src string, line, col int) string {
		sym := ResolveDefinition(nil, file, src, line, col, idx)
		if sym == nil {
			return "<none>"
		}
		return sym.FilePath
	}
	if got := where("/p/shapes.py", here, 9, 7); got != "/p/shapes.py" {
		t.Errorf("total used in the file that declares it is the one of %s", got)
	}
	if got := where("/p/third.py", "print(total([]))\n", 0, 7); got != "/p/other.py" {
		t.Errorf("total used beside the file that declares it is the one of %s", got)
	}
	if got := where("/q/sub/x.c", "int y = total();\n", 0, 9); got != "/q/main.c" {
		t.Errorf("total used in C is the one of %s", got)
	}
	imports := "from pkg.lexer import (\n    token,\n    total as count,  # the lexer's\n)\n\ndef total():\n    return count()\n"
	if got := where("/p/shapes.py", imports, 6, 12); got != "/p/pkg/lexer.py" {
		t.Errorf("a name imported from pkg.lexer is the one of %s", got)
	}
	if got := where("/p/shapes.py", "from .other import total\nprint(total())\n", 1, 7); got != "/p/other.py" {
		t.Errorf("a name imported from .other is the one of %s", got)
	}
}

// A missing header is named for types, macros and functions, whichever compiler there is.
func TestMissingCHeaders(t *testing.T) {
	if platform.ResolveTool("cc") == "" {
		t.Skip("there is no C compiler")
	}
	src := "int main(void) {\n\tuint8_t x = 1;\n\tputs(\"x\");\n\treturn x + INT_MAX + (int)strlen(\"x\");\n}\n"
	got := make(map[int]string)
	for _, d := range AnalyzeFile(filepath.Join(t.TempDir(), "a.c"), src) {
		if d.Fix != nil && got[d.Line] == "" {
			got[d.Line], _, _ = strings.Cut(d.Fix.Replacement, "\n")
		}
	}
	want := map[int]string{2: "#include <stdint.h>", 3: "#include <stdio.h>", 4: "#include <limits.h>"}
	if !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
