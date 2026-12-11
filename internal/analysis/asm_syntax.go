package analysis

import (
	"go/build/constraint"
	"path"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
)

// AsmDialect is the assembler an assembly file is written for.
type AsmDialect string

const (
	AsmGNU  AsmDialect = "gnu"  // GNU as, and clang's assembler, which reads the same
	AsmGo   AsmDialect = "go"   // the Go assembler, for a Go package
	AsmNASM AsmDialect = "nasm" // NASM, and yasm
	AsmMASM AsmDialect = "masm" // Microsoft's, which has no assembler here
)

// AsmSyntax says how an assembly file is read.
type AsmSyntax struct {
	Dialect AsmDialect
	Arch    string // as GOARCH names it: amd64, 386, arm64, arm, riscv64…
	GOOS    string // for the Go assembler: the system its file name or //go:build line asks for
	Cpp     bool   // the C preprocessor runs first: a .S or .sx file
}

// Comment returns what starts a comment that runs to the end of the line.
func (s AsmSyntax) Comment() string {
	switch {
	case s.Dialect == AsmGo:
		return "//"
	case s.Dialect == AsmNASM || s.Dialect == AsmMASM:
		return ";"
	case s.Arch == "arm64":
		return "//"
	case s.Arch == "arm":
		return "@"
	}
	return "#" // x86 and RISC-V
}

// IsX86 reports whether the file is for an x86 processor.
func (s AsmSyntax) IsX86() bool { return s.Arch == "amd64" || s.Arch == "386" }

var asmSyntaxSeen sync.Map // path -> the AsmSyntax last found for it

// AsmSyntaxOf finds out the dialect and the processor of an assembly file from its name and its
// text, and remembers them for KnownAsmSyntax.
func AsmSyntaxOf(filePath, src string) AsmSyntax {
	s := asmSyntaxOf(filePath, src)
	asmSyntaxSeen.Store(filePath, s)
	return s
}

// GuessAsmSyntax is AsmSyntaxOf without remembering what it found.
func GuessAsmSyntax(filePath, src string) AsmSyntax { return asmSyntaxOf(filePath, src) }

// KnownAsmSyntax returns what AsmSyntaxOf last found for filePath, or what its name suggests.
func KnownAsmSyntax(filePath string) AsmSyntax {
	if v, ok := asmSyntaxSeen.Load(filePath); ok {
		return v.(AsmSyntax)
	}
	return asmSyntaxOf(filePath, "")
}

var (
	// Only the Go assembler names symbols relative to the static base.
	reGoAsmHint = regexp.MustCompile(`(?m)^\s*(?:TEXT|GLOBL|DATA)\s+[^\s,]*\(SB\)`)
	reMASMHint  = regexp.MustCompile(`(?mi)^\s*[\w@$?]+\s+(?:proc|endp)\b|^\s*\.(?:model|code|stack)\b|^\s*(?:extrn|includelib|assume)\s`)
	reNASMHint  = regexp.MustCompile(`(?mi)^\s*(?:(?:section|segment)\s+\.?\w|global\s+\w|extern\s+\w|bits\s+(?:16|32|64)\b|default\s+rel\b|%(?:define|xdefine|macro|include|ifn?def|if|assign|rep)\b|[\w.]+:?\s+(?:db|dw|dd|dq|dt|resb|resw|resd|resq|equ)\s)`)
	reGNUHint   = regexp.MustCompile(`(?m)^\s*(?:[\w.$]+:\s*)?\.(?:globl|global|section|text|data|bss|type|size|byte|word|long|quad|ascii|asciz|string|intel_syntax|att_syntax|cfi_\w+|p2align|balign|align|file|ident|macro|include|equ|set|weak|hidden|arch|cpu)\b`)
)

// What each processor's assembly is recognized by: its registers, and instructions only it has.
var asmArchHints = []struct {
	arch string
	re   *regexp.Regexp
}{
	{"amd64", regexp.MustCompile(`(?i)%r(?:[a-d]x|[sd]i|[sb]p|ip|[89]|1[0-5])\b|\b(?:rax|rbx|rcx|rdx|rsi|rdi|rsp|rbp|rip|r(?:[89]|1[0-5])[dwb]?)\b|\bsyscall\b|\.code64\b|%[xyz]mm\d|\b[qd]?word\s+ptr\b`)},
	{"386", regexp.MustCompile(`(?i)%e(?:[a-d]x|[sd]i|[sb]p)\b|\b(?:eax|ebx|ecx|edx|esi|edi|esp|ebp)\b|\.code32\b|\bint\s+\$?0x80\b`)},
	{"arm64", regexp.MustCompile(`\b[xw](?:[12]?\d|30)\b|\b[xw]zr\b|\badrp?\b|\bsvc\s+#?0\b|\b[ls]dp\b|\bcbn?z\b|\bv\d+\.\d*[bhsd]\b`)},
	{"arm", regexp.MustCompile(`\br(?:1[0-5]|\d)\b|\bswi\b|\b(?:push|pop|stmfd|ldmfd)\s*\{|\.thumb\b|\.arm\b|\bbx\s+lr\b`)},
	{"riscv64", regexp.MustCompile(`\becall\b|\b(?:a[0-7]|t[0-6]|s(?:1[01]|\d)|zero|ra)\b\s*,|\b(?:jalr?|lui|auipc|addiw?|beqz|bnez)\b`)},
}

// In the Go assembler.
var asmGoArchHints = []struct {
	arch string
	re   *regexp.Regexp
}{
	{"amd64", regexp.MustCompile(`\b(?:MOVQ|LEAQ|ADDQ|SUBQ|CMPQ|XORQ|ANDQ|ORQ|SHLQ|SHRQ|PUSHQ|POPQ|VMOVDQU|PXOR|MOVOU)\b|\b(?:AX|BX|CX|DX|SI|DI|BP)\b|\b[XYZ](?:[12]?\d|3[01])\b`)},
	{"386", regexp.MustCompile(`\b(?:MOVL|LEAL|ADDL|SUBL|CMPL|XORL|PUSHL|POPL)\b`)},
	{"arm64", regexp.MustCompile(`\b(?:MOVD|LDP|STP|VLD1|VST1|CBZ|CBNZ|ADR|ADRP|MOVWU|CSEL)\b|\b(?:ZR|RSP)\b|\bV\d+\.[BHSD]\d*\b`)},
	{"riscv64", regexp.MustCompile(`\b(?:MOVV|ADDV|BEQZ|BNEZ|JALR)\b|\bX(?:[12]?\d|3[01])\b`)},
}

// The architectures and systems Go knows, as file names spell them.
var (
	knownGoArch = []string{"386", "amd64", "arm", "arm64", "loong64", "mips", "mipsle", "mips64", "mips64le", "ppc64", "ppc64le", "riscv64", "s390x", "wasm"}
	knownGoOS   = []string{"aix", "android", "darwin", "dragonfly", "freebsd", "illumos", "ios", "js", "linux", "netbsd", "openbsd", "plan9", "solaris", "wasip1", "windows", "zos"}
)

func asmSyntaxOf(filePath, src string) AsmSyntax {
	base := path.Base(strings.ReplaceAll(filePath, "\\", "/"))
	ext := path.Ext(base)
	head := src
	if len(head) > 64<<10 {
		head = head[:64<<10]
	}
	s := AsmSyntax{Dialect: AsmGNU, Cpp: ext == ".S" || ext == ".sx"}
	lowExt := strings.ToLower(ext)
	switch {
	case reGoAsmHint.MatchString(head):
		s.Dialect = AsmGo
	case reMASMHint.MatchString(head):
		s.Dialect = AsmMASM
	case reNASMHint.MatchString(head) && !strings.Contains(head, ".intel_syntax"):
		s.Dialect = AsmNASM
	case (lowExt == ".asm" || lowExt == ".nasm" || lowExt == ".inc") && !reGNUHint.MatchString(head):
		s.Dialect = AsmNASM
	}

	goos, goarch := goNameTags(base)
	s.GOOS = runtime.GOOS
	if goos != "" {
		s.GOOS = goos
	}
	if s.Dialect == AsmGo {
		s.Arch = goarch
		if s.Arch == "" {
			var none bool
			if s.GOOS, s.Arch, none = goBuildTarget(head, s.GOOS); none {
				return s // for a processor Go has no compiler for: nothing to check it with
			}
		}
		if s.Arch == "" && (s.GOOS == "js" || s.GOOS == "wasip1") {
			s.Arch = "wasm"
		}
		if s.Arch == "" {
			s.Arch = guessAsmArch(head, asmGoArchHints)
		}
		return s
	}
	s.Arch = goarch
	if s.Arch == "" {
		s.Arch = archInName(base)
	}
	if s.Arch == "" {
		s.Arch = archOfDirs(filePath)
	}
	if s.Arch == "" && s.Cpp && reCppArchTest.MatchString(head) {
		s.Arch = runtime.GOARCH // the preprocessor chooses the code of the processor it is run for
	}
	if s.Arch == "" && (s.Dialect == AsmNASM || s.Dialect == AsmMASM) {
		s.Arch = "amd64"
		if reNASMBits32.MatchString(head) {
			s.Arch = "386"
		}
	}
	if s.Arch == "" {
		s.Arch = guessAsmArch(head, asmArchHints)
	}
	return s
}

var (
	reCppArchTest = regexp.MustCompile(`\b__(?:x86_64|amd64|i386|aarch64|arm|riscv)__?\b`)
	reNASMBits32  = regexp.MustCompile(`(?mi)^\s*bits\s+32\b|\.386\b`)
)

// goNameTags returns the system and the architecture that a file name ends in, as Go reads them:
// name_GOOS_GOARCH.s, name_GOARCH.s or name_GOOS.s.
func goNameTags(base string) (goos, goarch string) {
	name := strings.TrimSuffix(base, path.Ext(base))
	parts := strings.Split(name, "_")
	if len(parts) < 2 {
		return "", ""
	}
	last := parts[len(parts)-1]
	if slices.Contains(knownGoArch, last) {
		goarch = last
		if len(parts) >= 3 && slices.Contains(knownGoOS, parts[len(parts)-2]) {
			goos = parts[len(parts)-2]
		}
		return goos, goarch
	}
	if slices.Contains(knownGoOS, last) {
		goos = last
	}
	return goos, ""
}

// archInName recognizes the names that C projects, and Go's cgo, give processors in file names.
func archInName(base string) string {
	low := strings.ToLower(base)
	switch {
	case strings.Contains(low, "x86_64") || strings.Contains(low, "x86-64") || strings.Contains(low, "x64"):
		return "amd64"
	case strings.Contains(low, "aarch64") || strings.Contains(low, "arm64"):
		return "arm64"
	case strings.Contains(low, "riscv64") || strings.Contains(low, "rv64"):
		return "riscv64"
	case strings.Contains(low, "i386") || strings.Contains(low, "i686"):
		return "386"
	case strings.Contains(low, "ppc64"):
		return "ppc64le"
	case strings.Contains(low, "mips64"):
		return "mips64le"
	case strings.Contains(low, "mips"):
		return "mipsle"
	case strings.Contains(low, "s390x"):
		return "s390x"
	case strings.Contains(low, "loong64") || strings.Contains(low, "loongarch64"):
		return "loong64"
	}
	return ""
}

// What C projects name the directories of each processor's code, such as arch/aarch64/.
var archDirs = map[string]string{
	"x86_64": "amd64", "amd64": "amd64", "x64": "amd64", "x32": "amd64",
	"i386": "386", "i486": "386", "i686": "386", "x86_32": "386",
	"aarch64": "arm64", "arm64": "arm64", "arm": "arm", "armv7": "arm",
	"riscv64": "riscv64", "riscv32": "riscv32",
	"powerpc64": "ppc64", "ppc64": "ppc64", "ppc64le": "ppc64le", "powerpc": "ppc", "ppc": "ppc",
	"mips": "mips", "mipsel": "mipsle", "mips64": "mips64", "mips64el": "mips64le", "mipsn32": "mipsn32",
	"s390x": "s390x", "loongarch64": "loong64", "loong64": "loong64",
	"sparc": "sparc", "sparc64": "sparc64", "m68k": "m68k", "sh": "sh", "microblaze": "microblaze",
	"or1k": "or1k", "hexagon": "hexagon", "alpha": "alpha", "ia64": "ia64",
}

// archOfDirs returns the processor that one of the three directories around a file is named for.
func archOfDirs(filePath string) string {
	dir := path.Dir(strings.ReplaceAll(filePath, "\\", "/"))
	for range 3 {
		if arch, ok := archDirs[strings.ToLower(path.Base(dir))]; ok {
			return arch
		}
		if dir = path.Dir(dir); dir == "/" || dir == "." {
			break
		}
	}
	return ""
}

// goBuildTarget returns the system and the architecture that the build constraints of a file
// allow, preferring goos and this machine's architecture. The architecture is "" if they do not
// tell, and none is true if they allow no architecture that Go knows.
func goBuildTarget(head, goos string) (_, _ string, none bool) {
	for line := range strings.SplitSeq(head, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "//") {
			break // build constraints come before any code
		}
		if !constraint.IsGoBuild(line) && !constraint.IsPlusBuild(line) {
			continue
		}
		expr, err := constraint.Parse(line)
		if err != nil {
			return goos, "", false
		}
		for _, sys := range append([]string{goos}, knownGoOS...) {
			var allowed []string
			for _, arch := range knownGoArch {
				if expr.Eval(func(tag string) bool {
					return tag == arch || tag == sys || tag == "gc" || tag == "unix" && sys != "windows" && sys != "plan9"
				}) {
					allowed = append(allowed, arch)
				}
			}
			switch {
			case len(allowed) == len(knownGoArch):
				return goos, "", false
			case len(allowed) == 0:
				continue // not for this system
			case slices.Contains(allowed, runtime.GOARCH):
				return sys, runtime.GOARCH, false
			}
			return sys, allowed[0], false
		}
		return goos, "", true
	}
	return goos, "", false
}

// guessAsmArch picks the processor whose registers and instructions the text uses most, and this
// machine's when nothing tells.
func guessAsmArch(head string, hints []struct {
	arch string
	re   *regexp.Regexp
}) string {
	count := map[string]int{}
	for _, h := range hints {
		count[h.arch] = len(h.re.FindAllStringIndex(head, 200))
	}
	family := map[string]int{"x86": count["amd64"] + count["386"], "arm64": count["arm64"], "arm": count["arm"], "riscv64": count["riscv64"]}
	best, n := "", 0
	for _, f := range []string{"x86", "arm64", "arm", "riscv64"} {
		if family[f] > n {
			best, n = f, family[f]
		}
	}
	host := runtime.GOARCH
	hostX86 := host == "amd64" || host == "386"
	if best == "" || best != "x86" && hostX86 && family[best] == family["x86"] {
		return host
	}
	if best != "x86" {
		return best
	}
	switch {
	case count["amd64"] > 0:
		return "amd64"
	case reX86Only32.MatchString(head):
		return "386" // 32-bit registers are used by 64-bit code too; these are not
	case hostX86:
		return host
	}
	return "amd64"
}

var reX86Only32 = regexp.MustCompile(`\.code32\b|\bint\s+\$?0x80\b|\bMOVL\b`)
