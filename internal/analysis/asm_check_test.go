package analysis

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/shabunin/enamisi/internal/platform"
)

func init() { checkTimeout = time.Minute } // all packages are tested at once, and start many programs

func TestAsmSyntaxOf(t *testing.T) {
	cases := []struct {
		name, file, src string
		dialect         AsmDialect
		arch, comment   string
	}{
		{"GNU x86-64", "a.s", ".text\n.globl f\nf:\n  movq %rdi, %rax\n  ret\n", AsmGNU, "amd64", "#"},
		{"GNU ARM64", "a.s", ".text\n.globl _start\n_start:\n  mov x0, #42\n  mov x8, #93\n  svc #0\n", AsmGNU, "arm64", "//"},
		{"GNU ARM64 by name", "start-aarch64.S", "nop\n", AsmGNU, "arm64", "//"},
		{"GNU RISC-V", "a.s", ".text\n  li a0, 1\n  li a7, 93\n  ecall\n", AsmGNU, "riscv64", "#"},
		{"GNU Intel syntax", "a.s", ".intel_syntax noprefix\n.text\nf:\n  mov rax, 1\n  ret\n", AsmGNU, "amd64", "#"},
		{"32-bit x86", "a.s", ".text\n  movl $1, %eax\n  int $0x80\n", AsmGNU, "386", "#"},
		{"NASM", "a.asm", "section .text\nglobal _start\n_start:\n  mov rax, 60\n  syscall\n", AsmNASM, "amd64", ";"},
		{"NASM in .s", "a.s", "bits 64\nsection .text\n  ret\n", AsmNASM, "amd64", ";"},
		{"GNU in .asm", "a.asm", ".text\n.globl f\nf:\n  ret\n", AsmGNU, "", "#"},
		{"MASM", "a.asm", ".code\nmain PROC\n  ret\nmain ENDP\nEND\n", AsmMASM, "amd64", ";"},
		{"Go by name", "add_arm64.s", "#include \"textflag.h\"\nTEXT ·Add(SB),NOSPLIT,$0-24\n\tRET\n", AsmGo, "arm64", "//"},
		{"Go by build line", "add.s", "//go:build arm64\n\n#include \"textflag.h\"\nTEXT ·Add(SB),NOSPLIT,$0-24\n\tRET\n", AsmGo, "arm64", "//"},
		{"Go by content", "add.s", "TEXT ·Add(SB),NOSPLIT,$0-24\n\tMOVQ a+0(FP), AX\n\tRET\n", AsmGo, "amd64", "//"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := AsmSyntaxOf(c.file, c.src)
			if s.Dialect != c.dialect || c.arch != "" && s.Arch != c.arch || s.Comment() != c.comment {
				t.Fatalf("got %+v, comment %q; want %s %s %q", s, s.Comment(), c.dialect, c.arch, c.comment)
			}
		})
	}
	if s := AsmSyntaxOf("x.S", ".text\n#if defined(__aarch64__)\n  mov x0, #1\n#else\n  movq $1, %rax\n#endif\n"); s.Arch != runtime.GOARCH || !s.Cpp {
		t.Fatalf("a .S file for several processors is preprocessed for this one: %+v", s)
	}
}

// asmProblems checks src as the file name in a new directory, and returns its messages by line.
func asmProblems(t *testing.T, dir, name, src string) map[int]string {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	got := map[int]string{}
	for _, d := range AnalyzeAsmNative(path, src) {
		got[d.Line] += d.Message
	}
	return got
}

func needTools(t *testing.T, names ...string) {
	t.Helper()
	for _, n := range names {
		if ResolveNativeTool(n) == "" {
			t.Skip(n + " is not installed")
		}
	}
}

func TestAsmCheckedByItsOwnAssembler(t *testing.T) {
	if runtime.GOARCH != "amd64" || runtime.GOOS != "linux" {
		t.Skip("the cases are written for linux/amd64")
	}
	t.Run("GNU on this machine", func(t *testing.T) {
		needTools(t, "as")
		got := asmProblems(t, "", "a.s", ".text\nf:\n  movq %rdi, %rax\n  movqq %rax, %rbx\n  ret\n")
		if len(got) != 1 || got[4] == "" {
			t.Fatalf("want one problem on line 4, got %v", got)
		}
	})
	t.Run("ARM64 by clang", func(t *testing.T) {
		needTools(t, "clang")
		ok := ".text\n.globl _start\n_start:\n  mov x0, #42\n  mov x8, #93\n  svc #0\n"
		if got := asmProblems(t, "", "a.s", ok); len(got) != 0 {
			t.Fatalf("correct ARM64 code has no problems, got %v", got)
		}
		got := asmProblems(t, "", "a.s", ok+"  bogus x1\n")
		if len(got) != 1 || !strings.Contains(got[7], "mnemonic") {
			t.Fatalf("want an unknown instruction on line 7, got %v", got)
		}
	})
	t.Run("preprocessed", func(t *testing.T) {
		cc, _ := platform.ResolveCCompiler()
		if cc == "" {
			t.Skip("no C compiler")
		}
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "nr.h"), []byte("#define NR_EXIT 60\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		got := asmProblems(t, dir, "a.S", "#include \"nr.h\"\n#define RET_OK 0\n.text\n.globl _start\n_start:\n  movq $NR_EXIT, %rax\n  movq $RET_OK, %rdi\n  syscall\n")
		if len(got) != 0 {
			t.Fatalf("macros and headers are expanded first, got %v", got)
		}
	})
	t.Run("NASM without nasm", func(t *testing.T) {
		if ResolveNativeTool("nasm") != "" || ResolveNativeTool("yasm") != "" {
			t.Skip("nasm is installed")
		}
		if got := asmProblems(t, "", "a.asm", "section .text\nglobal _start\n_start:\n  mov rax, 60\n  syscall\n"); len(got) != 0 {
			t.Fatalf("GNU as does not read NASM, so nothing is said: %v", got)
		}
	})
	t.Run("Go", func(t *testing.T) {
		needTools(t, "go")
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module sq\n\ngo 1.22\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "sq.go"), []byte("package sq\n\nconst Scale = 3\n\ntype Pair struct {\n\tA, B int64\n\tflag bool\n}\n\nfunc Add(a, b int64) int64\nfunc Sum(p *Pair) int64\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		add := "#include \"textflag.h\"\n\nTEXT ·Add(SB), NOSPLIT, $0-24\n\tMOVQ a+0(FP), AX\n\tMOVQ b+8(FP), BX\n\tADDQ BX, AX\n\tMOVQ AX, ret+16(FP)\n\tRET\n"
		if got := asmProblems(t, dir, "add_amd64.s", add); len(got) != 0 {
			t.Fatalf("correct Go assembly has no problems, got %v", got)
		}
		if got := asmProblems(t, dir, "add_amd64.s", strings.Replace(add, "ADDQ", "ADDQQ", 1)); len(got) != 1 || got[6] == "" {
			t.Fatalf("want a problem on line 6, got %v", got)
		}
		arm := "#include \"textflag.h\"\n\nTEXT ·Add(SB), NOSPLIT, $0-24\n\tMOVD a+0(FP), R0\n\tMOVD b+8(FP), R1\n\tADD R1, R0\n\tMOVD R0, ret+16(FP)\n\tRET\n"
		if got := asmProblems(t, dir, "add_arm64.s", arm); len(got) != 0 {
			t.Fatalf("ARM64 Go assembly is checked for ARM64, got %v", got)
		}
		sum := "#include \"go_asm.h\"\n#include \"textflag.h\"\n\nTEXT ·Sum(SB), NOSPLIT, $0-16\n\tMOVQ p+0(FP), SI\n\tMOVQ Pair_A(SI), AX\n\tADDQ Pair_B(SI), AX\n\tIMULQ $const_Scale, AX\n\tMOVQ AX, ret+8(FP)\n\tRET\n"
		if got := asmProblems(t, dir, "sum_amd64.s", sum); len(got) != 0 {
			t.Fatalf("go_asm.h is made from the Go code, got %v", got)
		}
		if got := asmProblems(t, dir, "sum_amd64.s", strings.Replace(sum, "Pair_B", "Pair_C", 1)); len(got) != 1 || got[7] == "" {
			t.Fatalf("want a problem on line 7, got %v", got)
		}
	})
}

func TestGoAssemblyCheckedAgainstGo(t *testing.T) {
	needTools(t, "go")
	if runtime.GOARCH != "amd64" {
		t.Skip("the case is written for amd64")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module sq\n\ngo 1.22\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sq.go"), []byte("package sq\n\nfunc Add(a, b int64) int64\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	asm := filepath.Join(dir, "add_amd64.s")
	src := "#include \"textflag.h\"\n\nTEXT ·Add(SB), NOSPLIT, $0-24\n\tMOVQ a+0(FP), AX\n\tMOVQ b+16(FP), BX\n\tADDQ BX, AX\n\tMOVQ AX, ret+16(FP)\n\tRET\n"
	if err := os.WriteFile(asm, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	found := AnalyzeGoVet(osFS, dir, asm, src, nil, GoChecks{})
	got := found[asm]
	if len(got) != 1 || got[0].Line != 5 || !strings.Contains(got[0].Message, "b+8(FP)") {
		t.Fatalf("want the wrong offset of b on line 5, got %+v", found)
	}
}

// Apple's assembler is clang, which is told otherwise to read what it is given.
func TestAsmCheckedOnMacOS(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the assembler of macOS")
	}
	needTools(t, "as")
	src := ".text\n.globl _f\n_f:\n  ret\n"
	if got := asmProblems(t, "", "a.s", src); len(got) != 0 {
		t.Errorf("correct code has no problems, got %v", got)
	}
	got := asmProblems(t, "", "a.s", src+"  bogus\n")
	if len(got) != 1 || !strings.Contains(got[5], "mnemonic") {
		t.Errorf("want an unknown instruction on line 5, got %v", got)
	}
	obj := filepath.Join(t.TempDir(), "a.o")
	if _, said, ok := AssembleAsm(filepath.Join(t.TempDir(), "a.s"), src, obj); !ok {
		t.Errorf("not assembled: %s", said)
	}
	targets := FindRunTargets("a.s", ".globl _main\n.text\n_main:\n  ret\n")
	if len(targets) != 1 || targets[0].Name != "main" || targets[0].Line != 3 {
		t.Errorf("what can be run: %+v", targets)
	}
}
