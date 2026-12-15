package analysis

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shabunin/enamisi/internal/gosem"
	"github.com/shabunin/enamisi/internal/platform"

	"golang.org/x/mod/modfile"
)

// AnalyzeAsmNative checks an assembly file with the assembler of its dialect: GNU as for this
// machine's processor, clang's assembler for others, the C compiler for a .S file, the Go
// assembler, NASM or yasm. A file that no assembler here can read gets no diagnostics rather than
// wrong ones.
func AnalyzeAsmNative(filePath, src string) []Diagnostic {
	syn := AsmSyntaxOf(filePath, src)
	header := ""
	if syn.Dialect == AsmGo && reGoAsmHeader.MatchString(src) {
		var ok bool
		if header, ok = goAsmHeader(filePath, syn.Arch); !ok {
			return nil // its constants and offsets come from Go code that cannot be read yet
		}
	}
	key := asmDiagKey(filePath, src, syn, header)
	nativeCacheMu.RLock()
	if cached, ok := asmDiagCache[key]; ok {
		nativeCacheMu.RUnlock()
		return cached
	}
	nativeCacheMu.RUnlock()

	tool := asmCheckerFor(filePath, syn)
	if tool == nil {
		return nil
	}
	out, ok := tool.run(filePath, src, header, os.DevNull)
	if !ok {
		return nil
	}
	diags := parseAsmMessages(filePath, src, out, tool.names)
	if header != "" && (syn.GOOS != runtime.GOOS || syn.Arch != runtime.GOARCH) {
		// The Go code was read as it is built here; what only another system has is missing.
		lines := strings.Split(src, "\n")
		diags = slices.DeleteFunc(diags, func(d Diagnostic) bool {
			return missingFromHeader(d.Message+" "+lines[d.Line-1], header)
		})
	}

	nativeCacheMu.Lock()
	if len(asmDiagCache) > 512 {
		asmDiagCache = make(map[string][]Diagnostic)
	}
	asmDiagCache[key] = diags
	nativeCacheMu.Unlock()
	return diags
}

// cachedAsmDiagnostics returns what AnalyzeAsmNative found for this content, if it can tell
// without running anything.
func cachedAsmDiagnostics(filePath, src string) ([]Diagnostic, bool) {
	syn := AsmSyntaxOf(filePath, src)
	if syn.Dialect == AsmGo && reGoAsmHeader.MatchString(src) {
		return nil, false // the Go code that go_asm.h comes from may have changed
	}
	key := asmDiagKey(filePath, src, syn, "")
	nativeCacheMu.RLock()
	defer nativeCacheMu.RUnlock()
	cached, ok := asmDiagCache[key]
	return cached, ok
}

var reGoAsmHeader = regexp.MustCompile(`(?m)^\s*#\s*include\s+"go_asm\.h"`)

func asmDiagKey(filePath, src string, syn AsmSyntax, header string) string {
	extra := header
	if syn.Cpp {
		extra = cHeaderKey(filePath, src)
	}
	return contentHashKey("asmdiag", filePath, string(syn.Dialect)+"|"+syn.Arch+"|"+syn.GOOS+"\x00"+extra+"\x00"+src)
}

// checkTimeout is how long a compiler or an assembler may look at a file that is being edited.
var checkTimeout = 4 * time.Second // the tests give more

// asmTool is an assembler that checks a file.
type asmTool struct {
	bin string
	// "%f" stands for a copy of the file and "%d" for its directory, "%o" for the object file;
	// without "%f" the file comes on stdin.
	args []string
	env  []string
	// names are what the tool calls the file in its messages.
	names []string
}

// asmCheckerFor chooses the assembler for a file, or nil if there is none here.
func asmCheckerFor(filePath string, syn AsmSyntax) *asmTool {
	dir := filepath.Dir(filePath)
	stdin := []string{"<stdin>", "{standard input}", "-"}
	switch syn.Dialect {
	case AsmGo:
		goroot := filepath.Dir(platform.GoRootSrcDir())
		if goroot == "." || syn.Arch == "" {
			return nil
		}
		bin := filepath.Join(goroot, "pkg", "tool", runtime.GOOS+"_"+runtime.GOARCH, "asm"+platform.ExeSuffix())
		var args []string
		if _, err := os.Stat(bin); err != nil {
			if bin = ResolveNativeTool("go"); bin == "" {
				return nil
			}
			args = []string{"tool", "asm"}
		}
		args = append(args, "-I", "%d", "-I", dir, "-I", filepath.Join(goroot, "pkg", "include"),
			"-D", "GOOS_"+syn.GOOS, "-D", "GOARCH_"+syn.Arch)
		if pkg := goImportPath(dir); pkg != "" {
			args = append(args, "-p", pkg) // which also tells whether it is the runtime
		}
		switch syn.Arch {
		case "amd64":
			args = append(args, "-D", "GOAMD64_v1")
		case "386":
			args = append(args, "-D", "GO386_sse2")
		case "riscv64":
			args = append(args, "-D", "GORISCV64_rva20u64")
		}
		args = append(args, "-e", "-o", "%o", "%f")
		return &asmTool{bin: bin, args: args, env: []string{"GOOS=" + syn.GOOS, "GOARCH=" + syn.Arch}}

	case AsmNASM:
		format := map[string]string{"linux": "elf", "darwin": "macho", "windows": "win"}[runtime.GOOS]
		if format == "" {
			format = "elf"
		}
		if syn.Arch == "386" {
			format += "32"
		} else {
			format += "64"
		}
		if bin := ResolveNativeTool("nasm"); bin != "" {
			return &asmTool{bin: bin, args: []string{"-X", "gnu", "-f", format, "-I", dir + string(filepath.Separator), "-o", "%o", "%f"}}
		}
		if bin := ResolveNativeTool("yasm"); bin != "" {
			return &asmTool{bin: bin, args: []string{"-f", format, "-I", dir, "-o", "%o", "%f"}}
		}
		return nil

	case AsmGNU:
		if syn.GOOS != runtime.GOOS {
			return nil // its name says it is for another system
		}
		host := runtime.GOARCH
		native := syn.Arch == host || syn.Arch == "386" && host == "amd64"
		m32 := syn.Arch == "386" && host == "amd64"
		clang := ResolveNativeTool("clang")
		cross := func(lang string, extra ...string) *asmTool {
			if clang == "" {
				return nil
			}
			args := append([]string{"--target=" + clangTriple(syn.Arch), "-c", "-x", lang}, extra...)
			return &asmTool{bin: clang, args: append(args, "-I", dir, "-o", "%o", "-"), names: stdin}
		}
		if syn.Cpp {
			flags := cppFlags(CIncludeFlags(filePath))
			if cc, _ := platform.ResolveCCompiler(); native && cc != "" {
				args := []string{"-c", "-x", "assembler-with-cpp"}
				if m32 {
					args = append(args, "-m32")
				}
				args = append(append(args, flags...), "-o", "%o", "-")
				return &asmTool{bin: cc, args: args, names: stdin}
			}
			return cross("assembler-with-cpp", flags...)
		}
		if as := ResolveNativeTool("as"); native && as != "" {
			args := []string{"-I", dir, "-o", "%o", "--"}
			m32Flags := []string{"--32"}
			if runtime.GOOS == "darwin" { // where it is clang
				args[len(args)-1] = "-"
				m32Flags = []string{"-arch", "i386"}
			}
			if m32 {
				args = append(m32Flags, args...)
			}
			return &asmTool{bin: as, args: args, names: stdin}
		}
		if t := cross("assembler"); t != nil {
			return t
		}
		if as := ResolveNativeTool(strings.TrimSuffix(clangTriple(syn.Arch), "hf") + "-as"); as != "" {
			return &asmTool{bin: as, args: []string{"-I", dir, "-o", "%o", "--"}, names: stdin}
		}
	}
	return nil
}

// goImportPath returns the import path of the Go package in dir, or "" if it is in no module.
func goImportPath(dir string) string {
	for d := dir; ; d = filepath.Dir(d) {
		if data, err := os.ReadFile(filepath.Join(d, "go.mod")); err == nil {
			mod := modfile.ModulePath(data)
			rel, _ := filepath.Rel(d, dir)
			switch mod {
			case "":
				return ""
			case "std": // the standard library, also a copy of it
				mod = ""
			}
			return path.Join(mod, filepath.ToSlash(rel))
		}
		if filepath.Dir(d) == d {
			return ""
		}
	}
}

// clangTriple names a processor and this system as clang's --target does.
func clangTriple(arch string) string {
	cpu := map[string]string{"amd64": "x86_64", "386": "i386", "arm64": "aarch64", "arm": "armv7a",
		"ppc64le": "powerpc64le", "ppc64": "powerpc64", "ppc": "powerpc", "mips64le": "mips64el", "mipsle": "mipsel",
		"mipsn32": "mips64el", "loong64": "loongarch64", "sparc64": "sparcv9"}[arch]
	if cpu == "" {
		cpu = arch
	}
	switch runtime.GOOS {
	case "darwin":
		return cpu + "-apple-macos"
	case "windows":
		return cpu + "-w64-windows-gnu"
	}
	switch arch {
	case "arm":
		return cpu + "-linux-gnueabihf"
	case "mips64", "mips64le":
		return cpu + "-linux-gnuabi64"
	case "mipsn32":
		return cpu + "-linux-gnuabin32"
	}
	return cpu + "-linux-gnu"
}

// cppFlags keeps the options of a C build that the preprocessor uses.
func cppFlags(flags []string) []string {
	var out []string
	for i := 0; i < len(flags); i++ {
		f := flags[i]
		for _, opt := range []string{"-I", "-D", "-U", "-iquote", "-isystem", "-include"} {
			if f == opt && i+1 < len(flags) {
				out = append(out, f, flags[i+1])
				i++
				break
			}
			if strings.HasPrefix(f, opt) && len(f) > len(opt) && (len(opt) == 2 || opt != "-include") {
				out = append(out, f)
				break
			}
		}
	}
	return out
}

// run gives the file to the tool, which writes the object file obj, and returns what it said.
func (t *asmTool) run(filePath, src, header, obj string) (string, bool) {
	args := append([]string(nil), t.args...)
	for i, a := range args {
		if a == "%o" {
			args[i] = obj
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), checkTimeout)
	defer cancel()
	var stdin *strings.Reader
	names := t.names
	if !containsArg(args, "%f") {
		stdin = strings.NewReader(src)
	} else {
		tmp, err := os.MkdirTemp("", "enamisi-asm-*")
		if err != nil {
			return "", false
		}
		defer os.RemoveAll(tmp)
		copyPath := filepath.Join(tmp, filepath.Base(filePath))
		if os.WriteFile(copyPath, []byte(src), 0o600) != nil {
			return "", false
		}
		if header != "" && os.WriteFile(filepath.Join(tmp, "go_asm.h"), []byte(header), 0o600) != nil {
			return "", false
		}
		for i, a := range args {
			args[i] = strings.NewReplacer("%f", copyPath, "%d", tmp).Replace(a)
		}
		names = append(names, copyPath)
	}
	cmd := platform.Background(ctx, t.bin, args...)
	cmd.Dir = filepath.Dir(filePath)
	if stdin != nil {
		cmd.Stdin = stdin
	}
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	cmd.Env = append(cmd.Env, t.env...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", false
	}
	if _, exited := err.(*exec.ExitError); err != nil && !exited {
		return "", false
	}
	t.names = names
	return out.String(), true
}

func containsArg(args []string, s string) bool {
	for _, a := range args {
		if a == s {
			return true
		}
	}
	return false
}

// AssembleAsm assembles a file into the object file obj with the assembler that checks it, and
// returns the syntax it was read with. If it cannot, it returns what the assembler said, or why
// there is none.
func AssembleAsm(filePath, src, obj string) (AsmSyntax, string, bool) {
	syn := AsmSyntaxOf(filePath, src)
	header := ""
	if syn.Dialect == AsmGo && reGoAsmHeader.MatchString(src) {
		var ok bool
		if header, ok = goAsmHeader(filePath, syn.Arch); !ok {
			return syn, "go_asm.h cannot be made: the Go package does not load", false
		}
	}
	tool := asmCheckerFor(filePath, syn)
	if tool == nil {
		return syn, fmt.Sprintf("no assembler here reads %s assembly for %s", syn.Dialect, syn.Arch), false
	}
	if syn.Dialect == AsmGNU && tool.names != nil && (slices.Contains(tool.args, "--") || tool.bin == ResolveNativeTool("as")) {
		tool.args = append([]string{"-g"}, tool.args...) // GNU as: lines for the disassembly
	}
	out, ok := tool.run(filePath, src, header, obj)
	if st, err := os.Stat(obj); !ok || err != nil || st.Size() == 0 {
		return syn, strings.TrimSpace(out), false
	}
	return syn, "", true
}

// AsmDisassembler returns the program, and its arguments before the object file, that shows the
// machine code of an object file made by AssembleAsm.
func AsmDisassembler(syn AsmSyntax) (string, []string) {
	if syn.Dialect == AsmGo {
		if bin := ResolveNativeTool("go"); bin != "" {
			return bin, []string{"tool", "objdump"}
		}
		return "", nil
	}
	var args []string
	if syn.Dialect == AsmNASM || syn.Dialect == AsmMASM {
		args = []string{"-M", "intel"}
	}
	if syn.Arch != runtime.GOARCH {
		if bin := ResolveNativeTool("llvm-objdump"); bin != "" {
			return bin, append([]string{"-d"}, args...)
		}
	}
	return ResolveNativeTool("objdump"), append([]string{"-d"}, args...)
}

// file:line: or file:line:col:, then an optional severity.
var reAsmMessage = regexp.MustCompile(`^(.*?):(\d+):(?:(\d+):)?\s*(?:(fatal error|error|warning|note|remark|Error|Warning|Fatal error|Info|info):\s*)?(.+)$`)

// parseAsmMessages turns what an assembler said into diagnostics of filePath. A problem in a file
// it includes is shown on the first line.
func parseAsmMessages(filePath, src, out string, names []string) []Diagnostic {
	lines := strings.Split(src, "\n")
	base := filepath.Base(filePath)
	var diags []Diagnostic
	seen := map[string]bool{}
	for _, raw := range strings.Split(out, "\n") {
		m := reAsmMessage.FindStringSubmatch(strings.TrimRight(raw, "\r"))
		if m == nil {
			continue
		}
		sev := strings.ToLower(m[4])
		if sev == "note" || sev == "remark" || sev == "info" {
			continue
		}
		ln, _ := strconv.Atoi(m[2])
		col, _ := strconv.Atoi(m[3])
		msg := strings.TrimSpace(m[5])
		if !containsArg(names, m[1]) && filepath.Base(m[1]) != base {
			msg = "in " + m[1] + ":" + m[2] + ": " + msg
			ln, col = 1, 0
		}
		ln = max(1, min(ln, len(lines)))
		if col == 0 {
			text := lines[ln-1]
			col = len(text) - len(strings.TrimLeft(text, " \t")) + 1
		}
		d := Diagnostic{Code: "AS-ERR", Severity: SevError, Message: msg, FilePath: filePath, Line: ln, Col: col}
		if sev == "warning" {
			d.Code, d.Severity = "AS-WARN", SevWarning
		}
		if k := strconv.Itoa(ln) + ":" + msg; !seen[k] {
			seen[k] = true
			diags = append(diags, d)
		}
	}
	return diags
}

var reHeaderName = regexp.MustCompile(`\b[A-Za-z]\w*_\w+\b`)

// missingFromHeader reports whether text uses a name such as go_asm.h defines, which it does
// not define.
func missingFromHeader(msg, header string) bool {
	for _, name := range reHeaderName.FindAllString(msg, -1) {
		if !strings.Contains(header, "#define "+name+" ") {
			return true
		}
	}
	return false
}

// goAsmHeader returns the go_asm.h that the compiler would write for the Go package of file.
func goAsmHeader(file, goarch string) (string, bool) {
	e := goEngineOf(file)
	if e == nil {
		return "", false
	}
	h, err := e.Snapshot(nil).AsmHeader(filepath.Dir(file), goarch)
	return h, err == nil
}

// goEngineOf returns the Go engine of the open project that file is in, or else of its module.
func goEngineOf(file string) *gosem.Engine {
	goEngineMu.Lock()
	best := ""
	for root := range goEngines {
		if strings.HasPrefix(file, root+string(filepath.Separator)) && len(root) > len(best) {
			best = root
		}
	}
	e := goEngines[best]
	goEngineMu.Unlock()
	if e != nil {
		return e
	}
	for dir := filepath.Dir(file); ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return GoEngine(dir)
		}
		if filepath.Dir(dir) == dir {
			return nil
		}
	}
}
