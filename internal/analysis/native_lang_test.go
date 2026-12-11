package analysis

import (
	"strings"
	"testing"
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

	// 4. Token-accurate Python rename skips strings & comments
	pyRenSrc := "val = 1 # val in comment\ns = \"val in string\"\nprint(val)\n"
	renamed, cnt := RenameSymbolInSource("/tmp/demo.py", pyRenSrc, "val", "score")
	if cnt != 2 || !strings.Contains(renamed, "# val in comment") || !strings.Contains(renamed, `"val in string"`) || !strings.Contains(renamed, "print(score)") {
		t.Fatalf("expected comment/string-safe Python rename (cnt=2), got cnt=%d:\n%s", cnt, renamed)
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

func TestNativeCAndASMDiagnosticsHeadersActionsAndRename(t *testing.T) {
	// 1. C rename skips // comments, /* block comments */, and strings
	cSrc := "int count = 1; /* count in block */\n// count in line\nprintf(\"count=%d\", count);\n"
	cRen, cCnt := RenameSymbolInSource("/tmp/test.c", cSrc, "count", "total")
	if cCnt != 2 || !strings.Contains(cRen, "/* count in block */") || !strings.Contains(cRen, "// count in line") || !strings.Contains(cRen, `"count=%d"`) {
		t.Fatalf("expected comment/string-safe C rename (cnt=2), got cnt=%d:\n%s", cCnt, cRen)
	}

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
