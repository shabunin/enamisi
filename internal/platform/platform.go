package platform

import (
	"bytes"
	"context"
	"fmt"
	"go/build"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

var (
	toolMu      sync.RWMutex
	toolCache   = make(map[string]string)
	incMu       sync.RWMutex
	incCached   []string
	incLoaded   bool
	gorootMu    sync.RWMutex
	gorootCache string
	gorootDone  bool
)

// HostSummary returns a concise OS/arch label such as "linux/arm64" or "darwin/arm64".
func HostSummary() string {
	return runtime.GOOS + "/" + runtime.GOARCH
}

// ExeSuffix returns ".exe" on Windows and "" on Unix-like systems.
func ExeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

// ResetCaches clears cached tool, header, and GOROOT probes (e.g. after installing packages).
func ResetCaches() {
	toolMu.Lock()
	toolCache = make(map[string]string)
	toolMu.Unlock()

	incMu.Lock()
	incCached = nil
	incLoaded = false
	incMu.Unlock()

	gorootMu.Lock()
	gorootCache = ""
	gorootDone = false
	gorootMu.Unlock()
}

// ResolveTool locates an installed program on PATH, or where Go installs its own, by its name or the
// one it has on this system.
func ResolveTool(name string) string {
	toolMu.RLock()
	if p, ok := toolCache[name]; ok {
		toolMu.RUnlock()
		return p
	}
	toolMu.RUnlock()

	found := ""
	if name == "python3" && runtime.GOOS == "windows" {
		found = resolveWindowsPython()
	} else {
		found = resolveSingleTool(name)
	}
	// Cross-OS fallbacks when primary name isn't present
	if found == "" {
		switch name {
		case "cc":
			found, _ = ResolveCCompiler()
		case "make":
			if runtime.GOOS == "windows" { // as MinGW calls GNU make
				found = resolveSingleTool("mingw32-make")
			}
		case "gcc":
			if runtime.GOOS == "darwin" || runtime.GOOS == "freebsd" {
				for _, alt := range []string{"clang", "cc"} {
					if p := resolveSingleTool(alt); p != "" {
						found = p
						break
					}
				}
			}
		case "objdump":
			for _, alt := range []string{"gobjdump", "llvm-objdump"} {
				if p := resolveSingleTool(alt); p != "" {
					found = p
					break
				}
			}
		case "nm":
			if runtime.GOOS == "darwin" || runtime.GOOS == "freebsd" {
				if p := resolveSingleTool("gnm"); p != "" {
					found = p
				}
			}
		}
	}

	toolMu.Lock()
	toolCache[name] = found
	toolMu.Unlock()
	return found
}

// ResolveExactTool resolves a specific tool binary name without falling back to aliases.
func ResolveExactTool(name string) string {
	return resolveSingleTool(name)
}

func resolveSingleTool(name string) string {
	if name == "" {
		return ""
	}
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	for _, dir := range goBinDirs() {
		if p, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
			return p
		}
	}
	return ""
}

// goBinDirs returns where Go puts programs, as `go help install` says.
func goBinDirs() []string {
	var dirs []string
	if root := os.Getenv("GOROOT"); root != "" {
		dirs = append(dirs, filepath.Join(root, "bin"))
	}
	if bin := os.Getenv("GOBIN"); bin != "" {
		dirs = append(dirs, bin)
	}
	for _, p := range filepath.SplitList(build.Default.GOPATH) {
		dirs = append(dirs, filepath.Join(p, "bin"))
	}
	return dirs
}

// resolveWindowsPython finds Python 3 on Windows, where it is mostly called python, or is known to
// its launcher py only. Windows itself has a python and a python3 that open the Microsoft Store.
func resolveWindowsPython() string {
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		for _, name := range []string{"python3", "python"} {
			if bin, err := exec.LookPath(filepath.Join(dir, name)); err == nil {
				if p := pythonOf(bin); p != "" {
					return p
				}
			}
		}
	}
	if py := resolveSingleTool("py"); py != "" {
		return pythonOf(py, "-3")
	}
	return ""
}

// pythonOf returns the interpreter that a program called python or py starts, which may not be that
// program itself, or "" if it is not Python 3.
func pythonOf(bin string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := Background(ctx, bin, append(args, "-I", "-X", "utf8", "-c", "import sys; print(sys.executable if sys.version_info[0] == 3 else '')")...)
	cmd.Env = append(os.Environ(), "PYTHON_MANAGER_AUTOMATIC_INSTALL=false") // py is asked, and is to install nothing
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	p := strings.TrimSpace(string(out))
	if st, err := os.Stat(p); err != nil || st.IsDir() {
		return ""
	}
	return filepath.Clean(p)
}

// Background is exec.CommandContext for a program that does something for the editor, and has no
// business with the terminal that the editor is in.
func Background(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	HideConsole(cmd)
	return cmd
}

// ResolveCCompiler returns the real C compiler binary (gcc, clang, or cc) and its short label.
func ResolveCCompiler() (string, string) {
	order := []string{"gcc", "clang", "cc"}
	if runtime.GOOS == "darwin" || runtime.GOOS == "freebsd" {
		order = []string{"clang", "gcc", "cc"}
	}
	for _, name := range order {
		if bin := resolveSingleTool(name); bin != "" {
			return bin, name
		}
	}
	return "", ""
}

var (
	isGCC        sync.Map // by path of the compiler
	forMicrosoft sync.Map // likewise
)

// IsGCC reports whether a compiler is GCC, which counts columns as they are displayed, with tabs of
// 8, unless it is told not to.
func IsGCC(compiler string) bool {
	if v, ok := isGCC.Load(compiler); ok {
		return v.(bool)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, _ := Background(ctx, compiler, "--version").Output()
	yes := strings.Contains(string(out), "Free Software Foundation")
	isGCC.Store(compiler, yes)
	return yes
}

// ForMicrosoft reports whether the programs of a compiler use Microsoft's C library and linker, as
// those of clang do on Windows if it is not a part of MinGW.
func ForMicrosoft(compiler string) bool {
	if runtime.GOOS != "windows" || compiler == "" {
		return false
	}
	if v, ok := forMicrosoft.Load(compiler); ok {
		return v.(bool)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := Background(ctx, compiler, "-dumpmachine").Output()
	yes := strings.Contains(string(out), "msvc")
	if err == nil {
		forMicrosoft.Store(compiler, yes)
	}
	return yes
}

// GoRootSrcDir locates the real Go stdlib source tree on Linux, macOS, FreeBSD, or Windows.
func GoRootSrcDir() string {
	gorootMu.RLock()
	if gorootDone {
		res := gorootCache
		gorootMu.RUnlock()
		return res
	}
	gorootMu.RUnlock()

	found := ""
	if goBin := ResolveExactTool("go"); goBin != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		out, err := Background(ctx, goBin, "env", "GOROOT").Output()
		cancel()
		if err == nil {
			src := filepath.Join(strings.TrimSpace(string(out)), "src")
			if info, err := os.Stat(src); err == nil && info.IsDir() {
				found = src
			}
		}
	}
	gorootMu.Lock()
	gorootCache = found
	gorootDone = true
	gorootMu.Unlock()
	return found
}

// SystemCIncludeDirs asks the C compiler where it looks for system headers.
func SystemCIncludeDirs() []string {
	incMu.RLock()
	if incLoaded {
		out := append([]string(nil), incCached...)
		incMu.RUnlock()
		return out
	}
	incMu.RUnlock()

	seen := make(map[string]bool)
	var dirs []string
	addDir := func(d string) {
		d = filepath.Clean(strings.TrimSpace(d))
		if d == "" || d == "." || seen[d] {
			return
		}
		if info, err := os.Stat(d); err == nil && info.IsDir() {
			seen[d] = true
			dirs = append(dirs, d)
		}
	}

	if ccBin, _ := ResolveCCompiler(); ccBin != "" {
		for _, d := range probeCompilerIncludes(ccBin) {
			addDir(d)
		}
	}

	incMu.Lock()
	incCached = dirs
	incLoaded = true
	incMu.Unlock()
	return append([]string(nil), dirs...)
}

func probeCompilerIncludes(ccBin string) []string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := Background(ctx, ccBin, "-E", "-Wp,-v", "-xc", os.DevNull)
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	_ = cmd.Run()

	var dirs []string
	inList := false
	for _, raw := range strings.Split(stderr.String(), "\n") {
		ln := strings.TrimSpace(raw)
		if strings.HasPrefix(ln, "#include <...> search starts here:") {
			inList = true
			continue
		}
		if strings.HasPrefix(ln, "End of search list.") {
			break
		}
		if inList && ln != "" && !strings.HasSuffix(ln, "(framework directory)") {
			dirs = append(dirs, ln)
		}
	}
	return dirs
}

// InstallHint returns a helpful OS-appropriate install command hint for missing toolchains.
func InstallHint() string {
	switch runtime.GOOS {
	case "darwin":
		return "Run `xcode-select --install && brew install go python delve` (run `enamisi doctor` for details)"
	case "freebsd":
		return "Run `pkg install go gcc binutils python3 gdb` (run `enamisi doctor` for details)"
	case "windows":
		return "Install Go, Python 3, and MSYS2/MinGW-w64 (run `enamisi doctor` for details)"
	default:
		return "Install missing tools with your distro package manager (run `enamisi doctor` for exact commands)"
	}
}

// programLabel is what a program is called, wherever it is and whatever the system adds to its name.
func programLabel(bin string) string { return strings.TrimSuffix(filepath.Base(bin), ExeSuffix()) }

// ToolVersion runs `<bin> <args...>` and returns the first clean line of version output.
func ToolVersion(bin string, args ...string) string {
	if bin == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := Background(ctx, bin, args...)
	if programLabel(bin) == "lldb" {
		AddPython(cmd)
	}
	out, err := cmd.CombinedOutput()
	if err != nil && len(out) == 0 {
		return ""
	}
	for _, ln := range strings.Split(string(out), "\n") {
		ln = strings.TrimSpace(ln)
		if ln != "" && !strings.HasSuffix(ln, ":") { // LLVM's tools begin with a heading
			if len(ln) > 72 {
				ln = ln[:72] + "..."
			}
			return ln
		}
	}
	return fmt.Sprintf("installed (%s)", programLabel(bin))
}

// EnvIn is the editor's environment for a program that is started in a folder. Where a link is on the
// way to it, such as /tmp on macOS, PWD has the name that the folder is called by here, which go and
// shells keep to, as long as it is the right one: os/exec sets it only where Env is nil.
func EnvIn(dir string, extra ...string) []string {
	env := os.Environ()
	if runtime.GOOS != "windows" && filepath.IsAbs(dir) {
		env = append(env, "PWD="+dir)
	}
	return append(env, extra...)
}
