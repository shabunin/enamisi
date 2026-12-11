package platform

import (
	"bytes"
	"context"
	"fmt"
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

// ResolveTool locates a real installed binary on PATH or standard OS locations,
// skipping Unkernel auto-install shims (`suite-shim`) and handling cross-OS aliases.
func ResolveTool(name string) string {
	toolMu.RLock()
	if p, ok := toolCache[name]; ok {
		toolMu.RUnlock()
		return p
	}
	toolMu.RUnlock()

	found := resolveSingleTool(name)
	// Cross-OS fallbacks when primary name isn't present
	if found == "" {
		switch name {
		case "python3":
			if runtime.GOOS == "windows" {
				if p := resolveSingleTool("python"); p != "" && isPython3Binary(p) {
					found = p
				}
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

func isShimLink(p string) bool {
	if runtime.GOOS == "windows" {
		return false
	}
	if target, err := os.Readlink(p); err == nil && strings.Contains(target, "suite-shim") {
		return true
	}
	return false
}

func resolveSingleTool(name string) string {
	if name == "" {
		return ""
	}
	var candidates []string
	if runtime.GOOS != "windows" {
		candidates = append(candidates,
			"/usr/bin/"+name,
			"/usr/local/bin/"+name,
			"/opt/homebrew/bin/"+name,
		)
		if name == "go" || name == "gofmt" {
			if gr := os.Getenv("GOROOT"); gr != "" {
				candidates = append(candidates, filepath.Join(gr, "bin", name))
			}
			candidates = append(candidates,
				"/usr/local/go/bin/"+name,
				"/usr/lib/go/bin/"+name,
				"/opt/homebrew/opt/go/libexec/bin/"+name,
			)
		}
		if name == "dlv" {
			if gp := os.Getenv("GOPATH"); gp != "" {
				candidates = append(candidates, filepath.Join(gp, "bin", name))
			}
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				candidates = append(candidates, filepath.Join(home, "go", "bin", name))
			}
		}
	} else {
		exe := name
		if !strings.HasSuffix(strings.ToLower(exe), ".exe") {
			exe += ".exe"
		}
		if name == "go" || name == "gofmt" {
			if gr := os.Getenv("GOROOT"); gr != "" {
				candidates = append(candidates, filepath.Join(gr, "bin", exe))
			}
			candidates = append(candidates, filepath.Join(`C:\Program Files\Go\bin`, exe))
		}
		if name == "dlv" {
			if gp := os.Getenv("GOPATH"); gp != "" {
				candidates = append(candidates, filepath.Join(gp, "bin", exe))
			}
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				candidates = append(candidates, filepath.Join(home, "go", "bin", exe))
			}
		}
		// Common MSYS2 / MinGW64 locations on Windows
		candidates = append(candidates,
			filepath.Join(`C:\msys64\ucrt64\bin`, exe),
			filepath.Join(`C:\msys64\mingw64\bin`, exe),
			filepath.Join(`C:\mingw64\bin`, exe),
		)
	}

	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			if strings.HasPrefix(c, "/usr/local/bin/") && isShimLink(c) {
				continue
			}
			return c
		}
	}

	if p, err := exec.LookPath(name); err == nil {
		if !isShimLink(p) {
			return p
		}
	}
	return ""
}

func isPython3Binary(bin string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--version").CombinedOutput()
	if err != nil {
		return false
	}
	return strings.Contains(string(out), "Python 3.")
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

// GoRootSrcDir locates the real Go stdlib source tree on Linux, macOS, FreeBSD, or Windows.
func GoRootSrcDir() string {
	gorootMu.RLock()
	if gorootDone {
		res := gorootCache
		gorootMu.RUnlock()
		return res
	}
	gorootMu.RUnlock()

	var candidates []string
	if gr := os.Getenv("GOROOT"); gr != "" {
		candidates = append(candidates, filepath.Join(gr, "src"))
	}
	if goBin := ResolveExactTool("go"); goBin != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		out, err := exec.CommandContext(ctx, goBin, "env", "GOROOT").Output()
		cancel()
		if err == nil {
			if gr := strings.TrimSpace(string(out)); gr != "" {
				candidates = append(candidates, filepath.Join(gr, "src"))
			}
		}
	}
	if runtime.GOOS == "windows" {
		candidates = append(candidates, `C:\Program Files\Go\src`)
	} else {
		candidates = append(candidates,
			"/usr/lib/go/src",
			"/usr/local/go/src",
			"/opt/homebrew/opt/go/libexec/src",
			"/usr/local/lib/go/src",
		)
	}

	found := ""
	for _, c := range candidates {
		if info, err := os.Stat(c); err == nil && info.IsDir() {
			found = c
			break
		}
	}
	gorootMu.Lock()
	gorootCache = found
	gorootDone = true
	gorootMu.Unlock()
	return found
}

// SystemCIncludeDirs discovers real C system header directories on Linux, macOS (Xcode SDK),
// FreeBSD, and Windows (MinGW/MSYS2/Clang).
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

	switch runtime.GOOS {
	case "darwin":
		if xcrun := resolveSingleTool("xcrun"); xcrun != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			out, err := exec.CommandContext(ctx, xcrun, "--show-sdk-path").Output()
			cancel()
			if err == nil {
				sdk := strings.TrimSpace(string(out))
				if sdk != "" {
					addDir(filepath.Join(sdk, "usr", "include"))
				}
			}
		}
		addDir("/Library/Developer/CommandLineTools/SDKs/MacOSX.sdk/usr/include")
		addDir("/usr/include")
		addDir("/opt/homebrew/include")
		addDir("/usr/local/include")

	case "windows":
		// Ask gcc/clang for its real default include search list
		if ccBin, _ := ResolveCCompiler(); ccBin != "" {
			for _, d := range probeCompilerIncludes(ccBin) {
				addDir(d)
			}
		}
		addDir(`C:\msys64\ucrt64\include`)
		addDir(`C:\msys64\mingw64\include`)
		addDir(`C:\mingw64\include`)

	default: // Linux, FreeBSD, OpenBSD, NetBSD
		addDir("/usr/include")
		addDir("/usr/local/include")
		if ccBin, _ := ResolveCCompiler(); ccBin != "" {
			for _, d := range probeCompilerIncludes(ccBin) {
				addDir(d)
			}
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
	cmd := exec.CommandContext(ctx, ccBin, "-E", "-Wp,-v", "-xc", os.DevNull)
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
		return "Run `xcode-select --install && brew install go python delve` (run `charm-ide doctor` for details)"
	case "freebsd":
		return "Run `pkg install go gcc binutils python3 gdb` (run `charm-ide doctor` for details)"
	case "windows":
		return "Install Go, Python 3, and MSYS2/MinGW-w64 (run `charm-ide doctor` for details)"
	default:
		if _, err := os.Stat("/etc/alpine-release"); err == nil {
			return "Run `install-suite` or `apk add go gcc musl-dev binutils python3 gdb` (or `charm-ide doctor`)"
		}
		return "Install missing tools with your distro package manager (run `charm-ide doctor` for exact commands)"
	}
}

// ToolVersion runs `<bin> <args...>` and returns the first clean line of version output.
func ToolVersion(bin string, args ...string) string {
	if bin == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
	if err != nil && len(out) == 0 {
		return ""
	}
	for _, ln := range strings.Split(string(out), "\n") {
		ln = strings.TrimSpace(ln)
		if ln != "" {
			if len(ln) > 72 {
				ln = ln[:72] + "..."
			}
			return ln
		}
	}
	return fmt.Sprintf("installed (%s)", filepath.Base(bin))
}
