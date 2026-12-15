package analysis

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/shabunin/enamisi/internal/platform"
)

// completeAsm completes in assembly as its dialect and processor read it: instructions and
// directives where a statement starts, and registers, labels and the file's macros in its
// operands.
func completeAsm(filePath, src string, line, col int, idx *ProjectIndex) []CompletionItem {
	lines := strings.Split(src, "\n")
	if line < 0 || line >= len(lines) {
		return nil
	}
	syn := AsmSyntaxOf(filePath, src)
	before := lines[line][:min(col, len(lines[line]))]
	if code := asmCode(before, syn); len(code) < len(before) {
		return nil // in a comment
	}
	prefix := reAsmTypedWord.FindString(before)
	lead := before[:len(before)-len(prefix)]
	operand := reAsmOperandStart.MatchString(lead)

	var items []CompletionItem
	seen := map[string]bool{}
	match := strings.ToLower(strings.TrimPrefix(prefix, "·"))
	add := func(label string, kind SymbolKind, detail, doc, insert string, bonus int) {
		if seen[label] || !strings.HasPrefix(strings.ToLower(label), match) {
			return
		}
		seen[label] = true
		items = append(items, CompletionItem{Label: label, Kind: kind, Detail: detail, Doc: doc, InsertText: insert,
			ReplaceLen: len(prefix), Score: scoreMatch(label, prefix) + bonus})
	}

	// What the file and the project define: labels, functions, macros and constants.
	syms := extractAsmSymbols(filePath, src)
	if idx != nil {
		for _, s := range idx.Symbols {
			if DetectLang(s.FilePath) == LangASM && s.FilePath != filePath && KnownAsmSyntax(s.FilePath).Dialect == syn.Dialect {
				syms = append(syms, s)
			}
		}
	}
	for _, s := range syms {
		if !operand && s.Kind != SymMacro {
			continue
		}
		insert := s.Name
		if syn.Dialect == AsmGo && (s.Kind == SymFunc || s.Kind == SymVar) && !strings.HasSuffix(lead, "·") {
			insert = "·" + s.Name + "(SB)"
		}
		where := filepath.Base(s.FilePath)
		if s.FilePath == filePath {
			where = fmt.Sprintf("line %d", s.Line)
		}
		add(strings.TrimPrefix(insert, "·"), s.Kind, s.Signature+"  "+where, s.Doc, insert, 50)
	}

	switch {
	case syn.Dialect == AsmGo:
		names := goAsmNames(syn.Arch)
		if !operand {
			for _, op := range names.instrs {
				add(op, SymFunc, "instruction ("+syn.Arch+")", "", op+" ", 25)
			}
			for _, d := range []string{"TEXT", "DATA", "GLOBL", "PCDATA", "FUNCDATA", "#include", "#define"} {
				add(d, SymMacro, "directive", "", d+" ", 26)
			}
			break
		}
		for _, r := range names.regs {
			add(r, SymRegister, "register ("+syn.Arch+")", "", r, 20)
		}
		for _, r := range []string{"FP", "SB", "SP", "PC"} {
			add(r, SymRegister, "pseudo-register", goPseudoRegDocs[r], r, 21)
		}
		for _, f := range []string{"NOSPLIT", "NOFRAME", "RODATA", "NOPTR", "DUPOK", "WRAPPER", "TOPFRAME"} {
			add(f, SymConst, "textflag.h", "", f, 18)
		}

	case syn.IsX86():
		att := syn.Dialect == AsmGNU
		if !operand {
			for op, doc := range x8664OpcodeDocs {
				add(op, SymFunc, "x86 instruction", doc, op+" ", 25)
			}
		} else {
			for reg, doc := range x8664RegisterDocs {
				if att {
					reg = "%" + reg
				}
				add(reg, SymRegister, "x86 register", doc, reg, 20)
			}
		}

	case syn.Arch == "arm64":
		if !operand {
			for op, doc := range aarch64OpcodeDocs {
				add(op, SymFunc, "AArch64 instruction", doc, op+" ", 25)
			}
		} else {
			for reg, doc := range aarch64RegisterDocs {
				add(reg, SymRegister, "AArch64 register", doc, reg, 20)
			}
		}
	}

	if !operand {
		switch syn.Dialect {
		case AsmGNU:
			for dir, doc := range asmDirectiveDocs {
				add(dir, SymMacro, "directive", doc, dir+" ", 22)
			}
		case AsmNASM:
			for _, d := range nasmDirectives {
				add(d, SymMacro, "NASM directive", "", d+" ", 22)
			}
		}
	}
	sortCompletions(items)
	return items[:min(len(items), 14)]
}

var (
	// The word being typed, with what may lead it: %rax, .text, ·add.
	reAsmTypedWord = regexp.MustCompile(`[%.·]?[\w$.·]*$`)
	// An instruction or directive has been written before: what follows is its operands.
	reAsmOperandStart = regexp.MustCompile(`^\s*(?:[\w.$·<>]+:\s*)?[#%.\w]+\s+`)
)

var nasmDirectives = []string{"section", "segment", "global", "extern", "bits", "default", "align", "db", "dw", "dd", "dq",
	"dt", "resb", "resw", "resd", "resq", "times", "equ", "incbin", "%define", "%macro", "%endmacro", "%include", "%if",
	"%ifdef", "%else", "%endif", "%assign", "struc", "endstruc", "istruc", "iend"}

var goPseudoRegDocs = map[string]string{
	"FP": "Frame pointer: arguments and results, as name+offset(FP).",
	"SB": "Static base: global symbols, as ·name(SB).",
	"SP": "Stack pointer: locals, as name-offset(SP); without a name it is the hardware register.",
	"PC": "Program counter: jumps, as $n(PC).",
}

// goAsmNameSet is what the Go assembler of one architecture knows.
type goAsmNameSet struct{ instrs, regs []string }

var goAsmNamesCache sync.Map // arch -> *goAsmNameSet

// The directories of cmd/internal/obj, by GOARCH.
var goAsmObjDir = map[string]string{"amd64": "x86", "386": "x86", "arm64": "arm64", "arm": "arm", "riscv64": "riscv",
	"loong64": "loong64", "mips": "mips", "mipsle": "mips", "mips64": "mips", "mips64le": "mips", "ppc64": "ppc64",
	"ppc64le": "ppc64", "s390x": "s390x", "wasm": "wasm"}

var reQuotedName = regexp.MustCompile(`"([A-Z][A-Z0-9_.]*)"`)

// goAsmNames reads the instructions and registers of an architecture from the sources of the Go
// toolchain that is installed, so that they are those the assembler accepts.
func goAsmNames(arch string) *goAsmNameSet {
	if v, ok := goAsmNamesCache.Load(arch); ok {
		return v.(*goAsmNameSet)
	}
	set := &goAsmNameSet{}
	obj := filepath.Join(platform.GoRootSrcDir(), "cmd", "internal", "obj")
	list := func(file, start string) []string {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil
		}
		text := string(data)
		i := strings.Index(text, start)
		if i < 0 {
			return nil
		}
		text = text[i:]
		if j := strings.Index(text, "\n}"); j >= 0 {
			text = text[:j]
		}
		var out []string
		for _, m := range reQuotedName.FindAllStringSubmatch(text, -1) {
			out = append(out, m[1])
		}
		return out
	}
	if dir := goAsmObjDir[arch]; dir != "" {
		for _, op := range list(filepath.Join(obj, "util.go"), "var Anames") {
			if op != "XXX" && op != "END" {
				set.instrs = append(set.instrs, op)
			}
		}
		set.instrs = append(set.instrs, list(filepath.Join(obj, dir, "anames.go"), "var Anames")...)
		set.regs = list(filepath.Join(obj, dir, "list6.go"), "var Register")
	}
	if len(set.regs) == 0 {
		set.regs = goAsmRegisters(arch)
	}
	goAsmNamesCache.Store(arch, set)
	return set
}

// goAsmRegisters names the registers of the architectures whose lists the toolchain makes up as
// it goes.
func goAsmRegisters(arch string) []string {
	var regs []string
	seq := func(p string, n int) {
		for i := range n {
			regs = append(regs, fmt.Sprintf("%s%d", p, i))
		}
	}
	switch arch {
	case "arm64":
		seq("R", 31)
		seq("F", 32)
		seq("V", 32)
		regs = append(regs, "RSP", "ZR", "g")
	case "arm":
		seq("R", 16)
		seq("F", 16)
		regs = append(regs, "g")
	case "riscv64":
		seq("X", 32)
		seq("F", 32)
	case "loong64", "mips", "mipsle", "mips64", "mips64le", "ppc64", "ppc64le", "s390x":
		seq("R", 32)
		seq("F", 32)
	}
	return regs
}
