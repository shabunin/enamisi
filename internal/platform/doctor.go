package platform

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/shabunin/enamisi/internal/config"
)

// CheckStatus represents the diagnostic result of one tool or environment check.
type CheckStatus string

const (
	StatusOK       CheckStatus = "ok"
	StatusWarn     CheckStatus = "warn"
	StatusMissing  CheckStatus = "missing"
	StatusOptional CheckStatus = "optional"
)

// DoctorCheck captures one real tool or environment probe result.
type DoctorCheck struct {
	Category string      `json:"category"`
	Name     string      `json:"name"`
	Status   CheckStatus `json:"status"`
	Required bool        `json:"required"`
	Path     string      `json:"path,omitempty"`
	Version  string      `json:"version,omitempty"`
	Detail   string      `json:"detail,omitempty"`
}

// DoctorReport is the full cross-OS diagnostic output returned by `enamisi doctor`.
type DoctorReport struct {
	Host            string        `json:"host"`
	OSPretty        string        `json:"os_pretty"`
	GoRuntime       string        `json:"go_runtime"`
	CPUs            int           `json:"cpus"`
	Shell           string        `json:"shell"`
	ConfigPath      string        `json:"config_path"`
	CacheDir        string        `json:"cache_dir"`
	GeneratedAt     time.Time     `json:"generated_at"`
	Checks          []DoctorCheck `json:"checks"`
	ReadyCount      int           `json:"ready_count"`
	TotalCount      int           `json:"total_count"`
	MissingRequired []string      `json:"missing_required,omitempty"`
	InstallCommands []string      `json:"install_commands,omitempty"`
}

// RunDoctor executes real live probes against all installed OS toolchains, headers, debuggers, and doc caches.
func RunDoctor() *DoctorReport {
	ResetCaches()

	cacheDir := config.CacheDir()
	cwd, _ := os.Getwd()
	cfgRes := config.Load(cwd)
	rep := &DoctorReport{
		Host:        HostSummary(),
		OSPretty:    detectOSPretty(),
		GoRuntime:   runtime.Version(),
		CPUs:        runtime.NumCPU(),
		Shell:       ShellName(),
		ConfigPath:  cfgRes.GlobalPath,
		CacheDir:    cacheDir,
		GeneratedAt: time.Now(),
	}

	add := func(c DoctorCheck) {
		rep.Checks = append(rep.Checks, c)
		rep.TotalCount++
		if c.Status == StatusOK {
			rep.ReadyCount++
		} else if c.Required && c.Status == StatusMissing {
			rep.MissingRequired = append(rep.MissingRequired, c.Name)
		}
	}

	// 1. Go Toolchain
	goBin := ResolveTool("go")
	if goBin != "" {
		add(DoctorCheck{
			Category: "Go Toolchain", Name: "go", Status: StatusOK, Required: true,
			Path: goBin, Version: ToolVersion(goBin, "version"),
		})
	} else {
		add(DoctorCheck{
			Category: "Go Toolchain", Name: "go", Status: StatusMissing, Required: true,
			Detail: "Go compiler, test runner, pprof & coverage",
		})
	}

	gofmtBin := ResolveTool("gofmt")
	if gofmtBin != "" {
		add(DoctorCheck{Category: "Go Toolchain", Name: "gofmt", Status: StatusOK, Required: true, Path: gofmtBin, Detail: "Go formatter"})
	} else {
		add(DoctorCheck{Category: "Go Toolchain", Name: "gofmt", Status: StatusMissing, Required: true, Detail: "Go formatter"})
	}

	goSrc := GoRootSrcDir()
	if goSrc != "" {
		if _, err := os.Stat(filepath.Join(goSrc, "fmt", "print.go")); err == nil {
			add(DoctorCheck{Category: "Go Toolchain", Name: "GOROOT/src", Status: StatusOK, Required: true, Path: goSrc, Detail: "Go stdlib source docs & gd"})
		} else {
			add(DoctorCheck{Category: "Go Toolchain", Name: "GOROOT/src", Status: StatusWarn, Required: false, Path: goSrc, Detail: "Directory exists but fmt/print.go missing"})
		}
	} else {
		add(DoctorCheck{Category: "Go Toolchain", Name: "GOROOT/src", Status: StatusMissing, Required: false, Detail: "Set GOROOT or install Go stdlib sources for live K hover & gd"})
	}

	if bin := ResolveTool("gopls"); bin != "" {
		add(DoctorCheck{Category: "Go Toolchain", Name: "gopls", Status: StatusOK, Required: false, Path: bin, Version: ToolVersion(bin, "version"), Detail: "More findings in Go, unless the gopls setting is off"})
	} else {
		add(DoctorCheck{Category: "Go Toolchain", Name: "gopls", Status: StatusOptional, Required: false, Detail: "More findings in Go: staticcheck, unused parameters, deprecated calls (go install golang.org/x/tools/gopls@latest)"})
	}
	if bin := ResolveTool("govulncheck"); bin != "" {
		add(DoctorCheck{Category: "Go Toolchain", Name: "govulncheck", Status: StatusOK, Required: false, Path: bin, Detail: "Known vulnerabilities that the code reaches, unless the vulnerabilities setting is off"})
	} else {
		add(DoctorCheck{Category: "Go Toolchain", Name: "govulncheck", Status: StatusOptional, Required: false, Detail: "Known vulnerabilities that the code reaches (go install golang.org/x/vuln/cmd/govulncheck@latest)"})
	}
	dlvBin := ResolveTool("dlv")
	if dlvBin != "" {
		add(DoctorCheck{Category: "Go Toolchain", Name: "dlv", Status: StatusOK, Required: false, Path: dlvBin, Version: ToolVersion(dlvBin, "version")})
	} else {
		add(DoctorCheck{Category: "Go Toolchain", Name: "dlv", Status: StatusOptional, Required: false, Detail: "Delve Go debugger (install: go install github.com/go-delve/delve/cmd/dlv@latest)"})
	}

	// 2. C Toolchain
	ccBin, ccLabel := ResolveCCompiler()
	if ccBin != "" {
		add(DoctorCheck{
			Category: "C Toolchain", Name: ccLabel, Status: StatusOK, Required: true,
			Path: ccBin, Version: ToolVersion(ccBin, "--version"),
		})
	} else {
		add(DoctorCheck{
			Category: "C Toolchain", Name: "gcc / clang", Status: StatusMissing, Required: true,
			Detail: "C compiler for diagnostics, build, test, run & debug",
		})
	}

	incDirs := SystemCIncludeDirs()
	stdioPath := ""
	for _, d := range incDirs {
		cand := filepath.Join(d, "stdio.h")
		if _, err := os.Stat(cand); err == nil {
			stdioPath = cand
			break
		}
	}
	if stdioPath != "" {
		add(DoctorCheck{
			Category: "C Toolchain", Name: "C headers", Status: StatusOK, Required: true,
			Path: filepath.Dir(stdioPath), Detail: fmt.Sprintf("Found stdio.h (%d include dirs)", len(incDirs)),
		})
	} else {
		add(DoctorCheck{
			Category: "C Toolchain", Name: "C headers", Status: StatusMissing, Required: true,
			Detail: "System C headers (stdio.h) not found — needed for C hover & #include gd",
		})
	}

	nmBin := ResolveTool("nm")
	if nmBin != "" {
		mode := probeNMMode(nmBin)
		add(DoctorCheck{
			Category: "C Toolchain", Name: "nm", Status: StatusOK, Required: false,
			Path: nmBin, Version: mode,
		})
	} else {
		add(DoctorCheck{Category: "C Toolchain", Name: "nm", Status: StatusOptional, Required: false, Detail: "Symbol size inspection for C profiler"})
	}

	if bin := ResolveTool("clangd"); bin != "" {
		add(DoctorCheck{Category: "C Toolchain", Name: "clangd", Status: StatusOK, Required: false, Path: bin, Version: ToolVersion(bin, "--version")})
	} else {
		install := "dnf install clang-tools-extra · apt install clangd"
		if runtime.GOOS == "windows" {
			install = "winget install LLVM.LLVM"
		} else if runtime.GOOS == "darwin" {
			install = "xcode-select --install"
		}
		add(DoctorCheck{Category: "C Toolchain", Name: "clangd", Status: StatusOptional, Required: false, Detail: "Needed for exact completion, navigation and refactoring in C (" + install + ")"})
	}

	cfBin := ResolveTool("clang-format")
	if cfBin != "" {
		add(DoctorCheck{Category: "C Toolchain", Name: "clang-format", Status: StatusOK, Required: false, Path: cfBin, Version: ToolVersion(cfBin, "--version")})
	} else {
		add(DoctorCheck{Category: "C Toolchain", Name: "clang-format", Status: StatusOptional, Required: false, Detail: "Optional C formatter (built-in K&R fallback active)"})
	}

	// 3. Assembly & Binary Tools
	clang := ResolveTool("clang")
	clangDoesIt := ForMicrosoft(clang) // the work of both, with Microsoft's linker
	asBin := ResolveTool("as")
	if asBin != "" {
		add(DoctorCheck{Category: "Assembly & Binutils", Name: "as", Status: StatusOK, Required: true, Path: asBin, Version: ToolVersion(asBin, "--version")})
	} else if clangDoesIt {
		add(DoctorCheck{Category: "Assembly & Binutils", Name: "as", Status: StatusOK, Path: clang, Detail: "clang assembles .s files"})
	} else {
		add(DoctorCheck{Category: "Assembly & Binutils", Name: "as", Status: StatusMissing, Required: true, Detail: "Native assembler for .s/.asm diagnostics & builds"})
	}

	ldBin := ResolveTool("ld")
	if ldBin != "" {
		version := "--version"
		if runtime.GOOS == "darwin" {
			version = "-v"
		}
		add(DoctorCheck{Category: "Assembly & Binutils", Name: "ld", Status: StatusOK, Required: true, Path: ldBin, Version: ToolVersion(ldBin, version)})
	} else if clangDoesIt {
		add(DoctorCheck{Category: "Assembly & Binutils", Name: "ld", Status: StatusOK, Path: clang, Detail: "clang links them"})
	} else {
		add(DoctorCheck{Category: "Assembly & Binutils", Name: "ld", Status: StatusMissing, Required: true, Detail: "Native linker for .s/.asm executables"})
	}

	odBin := ResolveTool("objdump")
	if odBin != "" {
		add(DoctorCheck{Category: "Assembly & Binutils", Name: programLabel(odBin), Status: StatusOK, Required: false, Path: odBin, Version: ToolVersion(odBin, "--version")})
	} else {
		add(DoctorCheck{Category: "Assembly & Binutils", Name: "objdump", Status: StatusOptional, Required: false, Detail: "Disassembler for :disasm & ASM instruction profiler"})
	}

	for _, tool := range []struct {
		names  []string
		detail string
	}{
		{[]string{"nasm", "yasm"}, "Checks NASM assembly"},
		{[]string{"llvm-objdump"}, "Disassembles code for other processors"},
	} {
		found := ""
		for _, name := range tool.names {
			if found = ResolveTool(name); found != "" {
				break
			}
		}
		if found != "" {
			add(DoctorCheck{Category: "Assembly & Binutils", Name: programLabel(found), Status: StatusOK, Path: found, Version: ToolVersion(found, "--version")})
		} else {
			add(DoctorCheck{Category: "Assembly & Binutils", Name: strings.Join(tool.names, "/"), Status: StatusOptional, Detail: tool.detail})
		}
	}

	makeBin := ResolveTool("make")
	if makeBin != "" {
		add(DoctorCheck{Category: "Assembly & Binutils", Name: "make", Status: StatusOK, Required: false, Path: makeBin, Version: ToolVersion(makeBin, "--version")})
	} else {
		add(DoctorCheck{Category: "Assembly & Binutils", Name: "make", Status: StatusOptional, Required: false, Detail: "Optional Makefile build runner"})
	}

	for _, name := range []string{"cmake", "ctest"} {
		if bin := ResolveTool(name); bin != "" {
			add(DoctorCheck{Category: "Assembly & Binutils", Name: name, Status: StatusOK, Path: bin, Version: ToolVersion(bin, "--version")})
		} else {
			add(DoctorCheck{Category: "Assembly & Binutils", Name: name, Status: StatusOptional, Detail: "For C projects with a CMakeLists.txt"})
		}
	}

	// 4. Python Toolchain
	pyBin := ResolveTool("python3")
	if pyBin != "" {
		pyVer := ToolVersion(pyBin, "--version")
		modsOK := probePythonStdlib(pyBin)
		st := StatusOK
		detail := "ast, inspect, bdb, cProfile, tracemalloc, unittest ready"
		if !modsOK {
			st = StatusWarn
			detail = "Some Python stdlib inspection modules failed to import"
		}
		add(DoctorCheck{Category: "Python Toolchain", Name: programLabel(pyBin), Status: st, Required: true, Path: pyBin, Version: pyVer, Detail: detail})
	} else {
		add(DoctorCheck{Category: "Python Toolchain", Name: "python3", Status: StatusMissing, Required: true, Detail: "Python 3 interpreter for AST, docs, debug, test & profiling"})
	}

	jedi := ""
	for _, bin := range []string{pyBin, "/usr/bin/python3"} {
		if jedi = probeJedi(bin); bin != "" && jedi != "" {
			add(DoctorCheck{Category: "Python Toolchain", Name: "jedi", Status: StatusOK, Required: false, Path: bin, Version: "jedi " + jedi})
			break
		}
	}
	if jedi == "" {
		install := "dnf install python3-jedi · apt install python3-jedi"
		if runtime.GOOS == "windows" {
			install = "py -m pip install jedi"
		} else if runtime.GOOS == "darwin" {
			install = "python3 -m pip install --user --break-system-packages jedi"
		}
		add(DoctorCheck{Category: "Python Toolchain", Name: "jedi", Status: StatusOptional, Required: false, Detail: "Needed for exact completion, navigation and references in Python (" + install + ")"})
	}

	if ruffBin := ResolveTool("ruff"); ruffBin != "" {
		add(DoctorCheck{Category: "Python Toolchain", Name: "ruff", Status: StatusOK, Required: false, Path: ruffBin, Version: ToolVersion(ruffBin, "--version")})
	} else if blackBin := ResolveTool("black"); blackBin != "" {
		add(DoctorCheck{Category: "Python Toolchain", Name: "black", Status: StatusOK, Required: false, Path: blackBin, Version: ToolVersion(blackBin, "--version")})
	} else {
		add(DoctorCheck{Category: "Python Toolchain", Name: "ruff / black", Status: StatusOptional, Required: false, Detail: "Optional Python formatter (built-in PEP 8 tokenizer active)"})
	}

	// 5. Native Debuggers
	gdbBin := ResolveTool("gdb")
	lldbBin := ResolveTool("lldb")
	if gdbBin != "" {
		add(DoctorCheck{Category: "Native Debuggers", Name: "gdb", Status: StatusOK, Required: false, Path: gdbBin, Version: ToolVersion(gdbBin, "--version")})
	} else {
		st := StatusOptional
		if runtime.GOOS != "darwin" && lldbBin == "" {
			st = StatusWarn
		}
		add(DoctorCheck{Category: "Native Debuggers", Name: "gdb", Status: st, Required: false, Detail: "GNU Debugger MI2 backend (C, ASM, Go fallback)"})
	}
	if lldbBin != "" {
		add(DoctorCheck{Category: "Native Debuggers", Name: "lldb", Status: StatusOK, Required: false, Path: lldbBin, Version: ToolVersion(lldbBin, "--version")})
	} else {
		st := StatusOptional
		if runtime.GOOS == "darwin" && gdbBin == "" {
			st = StatusWarn
		}
		add(DoctorCheck{Category: "Native Debuggers", Name: "lldb", Status: st, Required: false, Detail: "LLVM Debugger backend (preferred on macOS/FreeBSD)"})
	}

	// 5b. Version Control (Git)
	if gitBin := ResolveTool("git"); gitBin != "" {
		add(DoctorCheck{Category: "Version Control", Name: "git", Status: StatusOK, Required: false, Path: gitBin, Version: ToolVersion(gitBin, "--version"), Detail: "Full Git UI (Space G / :git), hunk staging, gutter signs & blame"})
	} else {
		add(DoctorCheck{Category: "Version Control", Name: "git", Status: StatusOptional, Required: false, Detail: "Install git for :git modal, hunk staging, branch badge & blame"})
	}

	// 6. Persistent Doc Caches
	for _, entry := range []struct {
		name string
		file string
	}{
		{"Go stdlib cache", "stdlib-docs.gob"},
		{"Python docs cache", "python-docs.gob"},
		{"C headers cache", "c-headers.gob"},
	} {
		p := filepath.Join(cacheDir, entry.file)
		if info, err := os.Stat(p); err == nil && info.Size() > 0 {
			add(DoctorCheck{
				Category: "Doc Caches", Name: entry.name, Status: StatusOK, Required: false,
				Path: p, Detail: fmt.Sprintf("%.1f KiB (updated %s)", float64(info.Size())/1024.0, info.ModTime().Format("2006-01-02 15:04")),
			})
		} else {
			add(DoctorCheck{
				Category: "Doc Caches", Name: entry.name, Status: StatusOptional, Required: false,
				Path: p, Detail: "Not scanned yet (auto-builds on first hover or via :rescan-docs)",
			})
		}
	}

	// 7. User & Project Configuration
	if cfgRes.Err != nil {
		add(DoctorCheck{
			Category: "Configuration", Name: "config.json", Status: StatusWarn, Required: false,
			Path: cfgRes.GlobalPath, Detail: cfgRes.Err.Error(),
		})
	} else if cfgRes.GlobalLoaded {
		detail := fmt.Sprintf("Loaded (theme=%s, line_numbers=%s, tab_width=%d)", cfgRes.Config.Theme, cfgRes.Config.LineNumbers, cfgRes.Config.TabWidth)
		if cfgRes.ProjectLoaded {
			detail += " + .enamisi.json override"
		}
		add(DoctorCheck{
			Category: "Configuration", Name: "config.json", Status: StatusOK, Required: false,
			Path: cfgRes.GlobalPath, Detail: detail,
		})
	} else {
		detail := fmt.Sprintf("Using defaults (theme=%s · run :settings or `enamisi config init` to save)", cfgRes.Config.Theme)
		if cfgRes.ProjectLoaded {
			detail = fmt.Sprintf("Defaults + .enamisi.json override (theme=%s)", cfgRes.Config.Theme)
		}
		add(DoctorCheck{
			Category: "Configuration", Name: "config.json", Status: StatusOptional, Required: false,
			Path: cfgRes.GlobalPath, Detail: detail,
		})
	}

	if len(rep.MissingRequired) > 0 || (gdbBin == "" && lldbBin == "") {
		rep.InstallCommands = osInstallCommands(rep.OSPretty)
	}
	return rep
}

func detectOSPretty() string {
	switch runtime.GOOS {
	case "linux":
		if data, err := os.ReadFile("/etc/os-release"); err == nil {
			for _, ln := range strings.Split(string(data), "\n") {
				if strings.HasPrefix(ln, "PRETTY_NAME=") {
					val := strings.Trim(strings.TrimPrefix(ln, "PRETTY_NAME="), "\"'")
					if val != "" {
						return val
					}
				}
			}
		}
		return "Linux"
	case "darwin":
		if sw := ResolveExactTool("sw_vers"); sw != "" {
			ver := ToolVersion(sw, "-productVersion")
			if ver != "" {
				return "macOS " + ver
			}
		}
		return "macOS"
	case "freebsd":
		return "FreeBSD"
	case "windows":
		return "Windows"
	default:
		return runtime.GOOS
	}
}

func probeNMMode(nmBin string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, _ := Background(ctx, nmBin, "--version").CombinedOutput()
	s := strings.TrimSpace(string(out))
	if strings.Contains(strings.ToLower(s), "gnu") {
		return "GNU nm (-S --size-sort supported)"
	}
	if strings.Contains(strings.ToLower(s), "llvm") {
		return "LLVM nm (-S / -n supported)"
	}
	return "BSD/POSIX nm (-n address-delta mode)"
}

func probePythonStdlib(pyBin string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	err := Background(ctx, pyBin, "-c", pyOwnModules+"import ast, inspect, bdb, cProfile, tracemalloc, unittest").Run()
	return err == nil
}

// pyOwnModules has Python import nothing from the current directory, which may be a project.
const pyOwnModules = "import sys; sys.path[:] = [p for p in sys.path if p.startswith('/') or p[1:2] == ':']; "

// probeJedi returns the version of Jedi that a Python has, or "".
func probeJedi(pyBin string) string {
	if pyBin == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := Background(ctx, pyBin, "-c", pyOwnModules+"import jedi; print(jedi.__version__)").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func osInstallCommands(osPretty string) []string {
	low := strings.ToLower(osPretty)
	switch runtime.GOOS {
	case "darwin":
		return []string{
			"xcode-select --install",
			"brew install go python delve lldb",
		}
	case "freebsd":
		return []string{
			"pkg install go gcc binutils python3 gdb lldb gmake",
		}
	case "windows":
		return []string{
			"winget install GoLang.Go Python.Python.3.12 MSYS2.MSYS2",
			`pacman -S --needed mingw-w64-ucrt-x86_64-gcc mingw-w64-ucrt-x86_64-gdb mingw-w64-ucrt-x86_64-make  # inside MSYS2; then put C:\msys64\ucrt64\bin on PATH`,
		}
	default:
		switch {
		case strings.Contains(low, "alpine"):
			return []string{"apk add go gcc musl-dev binutils python3 gdb make git"}
		case strings.Contains(low, "ubuntu") || strings.Contains(low, "debian"):
			return []string{"sudo apt update && sudo apt install -y golang-go build-essential binutils python3 gdb make"}
		case strings.Contains(low, "fedora") || strings.Contains(low, "red hat") || strings.Contains(low, "centos"):
			return []string{"sudo dnf install -y golang gcc binutils python3 gdb make"}
		case strings.Contains(low, "arch") || strings.Contains(low, "manjaro"):
			return []string{"sudo pacman -S --needed go base-devel binutils python gdb make"}
		default:
			return []string{"Install: go, gcc (or clang), binutils (as/ld/objdump/nm), python3, gdb (or lldb), make"}
		}
	}
}

// FormatDoctorJSON serializes the diagnostic report as indented JSON.
func FormatDoctorJSON(rep *DoctorReport) string {
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return "{}"
	}
	return string(b) + "\n"
}

// FormatDoctorText renders a crisp diagnostic report (ANSI colored when color==true, plain text otherwise).
func FormatDoctorText(rep *DoctorReport, color bool) string {
	c := func(code, s string) string {
		if !color {
			return s
		}
		return "\x1b[" + code + "m" + s + "\x1b[0m"
	}

	var b strings.Builder
	b.WriteString(c("1;36", "Enamisi Doctor") + " — Native OS Toolchain Diagnostics\n")
	b.WriteString(strings.Repeat("─", 64) + "\n")
	fmt.Fprintf(&b, "  Platform : %s (%s)\n", rep.OSPretty, rep.Host)
	fmt.Fprintf(&b, "  Runtime  : %s · %d CPU(s) · Shell: %s\n", rep.GoRuntime, rep.CPUs, rep.Shell)
	fmt.Fprintf(&b, "  Config   : %s\n", rep.ConfigPath)
	fmt.Fprintf(&b, "  Cache    : %s\n", rep.CacheDir)

	lastCat := ""
	for _, chk := range rep.Checks {
		if chk.Category != lastCat {
			lastCat = chk.Category
			b.WriteString("\n" + c("1;35", "▸ "+chk.Category) + "\n")
		}
		var badge string
		switch chk.Status {
		case StatusOK:
			badge = c("1;32", "✓ OK      ")
		case StatusWarn:
			badge = c("1;33", "! WARN    ")
		case StatusMissing:
			badge = c("1;31", "✗ MISSING ")
		default:
			badge = c("38;5;244", "○ OPTIONAL")
		}
		meta := chk.Version
		if meta == "" {
			meta = chk.Detail
		} else if chk.Detail != "" {
			meta += " · " + chk.Detail
		}
		pathPart := ""
		if chk.Path != "" {
			pathPart = " [" + chk.Path + "]"
		}
		fmt.Fprintf(&b, "  %s %-16s %s%s\n", badge, chk.Name, meta, c("38;5;244", pathPart))
	}

	b.WriteString("\n" + strings.Repeat("─", 64) + "\n")
	if len(rep.MissingRequired) == 0 {
		fmt.Fprintf(&b, "  %s All required toolchains ready (%d/%d checks green on %s)\n",
			c("1;32", "✓ HEALTHY"), rep.ReadyCount, rep.TotalCount, rep.Host)
	} else {
		fmt.Fprintf(&b, "  %s %d/%d checks ready · Missing required: %s\n",
			c("1;33", "! ACTION NEEDED"), rep.ReadyCount, rep.TotalCount, strings.Join(rep.MissingRequired, ", "))
	}
	if len(rep.InstallCommands) > 0 {
		b.WriteString("\n" + c("1;36", "Suggested install command(s) for "+rep.OSPretty+":") + "\n")
		for _, cmd := range rep.InstallCommands {
			b.WriteString("  $ " + cmd + "\n")
		}
	}
	return b.String()
}
