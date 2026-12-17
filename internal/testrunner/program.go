package testrunner

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shabunin/enamisi/internal/platform"
)

//go:embed scripts/profile.go.txt
var goProfileSource string

// Profiles are what was measured of one run, by kind.
type Profiles map[ProfileMode]*FlameProfile

// GoProgram is a Go program that is built so that it measures itself while it runs: its CPU time,
// what it allocates, and what it waits for, all at once.
type GoProgram struct {
	Name string
	Bin  string
	Dir  string   // of its package, to run it in
	Env  []string // with which it measures

	results string
	mu      sync.Mutex // one asks at a time
}

// BuildGoProgram builds the program in a folder. What the compiler said is returned if it fails.
func BuildGoProgram(ctx context.Context, dir string) (p *GoProgram, out []string, err error) {
	goBin := platform.ResolveTool("go")
	if goBin == "" {
		return nil, nil, errors.New("go is not installed — " + platform.InstallHint())
	}
	tmp := platform.TempFile("profile")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return nil, nil, err
	}
	results := filepath.Join(tmp, "results")
	p = &GoProgram{
		Name: filepath.Base(dir), Dir: dir, results: results, Env: []string{"ENAMISI_PROFILE=" + results},
		Bin: filepath.Join(tmp, filepath.Base(dir)+platform.ExeSuffix()),
	}
	if err := os.MkdirAll(results, 0o700); err != nil {
		return nil, nil, err
	}
	// The runtime calls what is hooked to the end of a program, but does not let everybody do it.
	// With a version of Go that has no such hook, before 1.23, the program writes each second, and
	// what it does after the last time is not in the profile.
	for _, how := range []struct {
		source string
		flags  []string
	}{{goProfileSource, []string{"-ldflags=-checklinkname=0"}}, {withoutHook(goProfileSource), nil}} {
		src, overlay := filepath.Join(tmp, "profile.go"), filepath.Join(tmp, "overlay.json")
		// The name puts it before the other files, so that it starts first.
		said, _ := json.Marshal(map[string]any{"Replace": map[string]string{filepath.Join(dir, "0enamisi_profile.go"): src}})
		if err := errors.Join(os.WriteFile(src, []byte(how.source), 0o600), os.WriteFile(overlay, said, 0o600)); err != nil {
			return nil, nil, err
		}
		args := append([]string{goBin, "build", "-buildvcs=false", "-overlay=" + overlay, "-o", p.Bin}, how.flags...)
		out, err = run(ctx, dir, nil, append(args, ".")...)
		if err == nil {
			return p, out, nil
		}
		if text := strings.Join(out, "\n"); !strings.Contains(text, "exithook") && !strings.Contains(text, "checklinkname") && !strings.Contains(text, "enamisi") {
			break
		}
	}
	os.RemoveAll(tmp)
	return nil, out, err
}

func withoutHook(source string) string {
	a, b := strings.Index(source, "//hook:begin"), strings.Index(source, "//hook:end")
	return source[:a] + "const enamisiEvery = time.Second\n\nfunc enamisiWriteAtExit() {}\n" + source[b:]
}

// Ask has the program write what it has measured so far, and waits for that. It reports whether
// the program did.
func (p *GoProgram) Ask(ctx context.Context) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	ask := filepath.Join(p.results, "ask")
	if os.WriteFile(ask, nil, 0o600) != nil {
		return false
	}
	for {
		if _, err := os.Stat(ask); err != nil {
			return true
		}
		select {
		case <-ctx.Done():
			os.Remove(ask)
			return false
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// Profiles reads what the program has written so far.
func (p *GoProgram) Profiles(ctx context.Context) Profiles {
	cpu, _ := filepath.Glob(filepath.Join(p.results, "cpu-*"))
	files := map[ProfileMode][]string{
		ProfCPU: cpu, ProfHeap: {filepath.Join(p.results, "allocs")},
		ProfMutex: {filepath.Join(p.results, "mutex")}, ProfGoroutine: {filepath.Join(p.results, "block")},
	}
	return readGoProfiles(files, func(mode ProfileMode, files []string) *FlameProfile {
		if len(files) == 0 || !exists(files[0]) {
			return noProfile("The program ended before it could write what it has measured", nil)
		}
		return readGoProfile(ctx, p.Dir, mode, "go run "+p.Name, map[ProfileMode]string{
			ProfCPU:       "The program took too little CPU time to be measured",
			ProfHeap:      "The program allocated too little memory to be measured",
			ProfMutex:     "Nothing had to wait for a lock",
			ProfGoroutine: "No goroutine waited long enough to be measured, or they wait still",
		}[mode], files...)
	})
}

// Close removes the program and what it has written.
func (p *GoProgram) Close() { os.RemoveAll(filepath.Dir(p.Bin)) }

func exists(file string) bool {
	_, err := os.Stat(file)
	return err == nil
}

// readGoProfiles reads the profiles of all kinds at the same time.
func readGoProfiles[T any](from map[ProfileMode]T, read func(ProfileMode, T) *FlameProfile) Profiles {
	out := make(Profiles)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for mode, f := range from {
		wg.Go(func() {
			prof := read(mode, f)
			prof.Mode = mode
			mu.Lock()
			defer mu.Unlock()
			out[mode] = prof
		})
	}
	wg.Wait()
	return out
}

// readGoProfile has pprof read a profile, which may be in several files. What the profiler does
// itself is left out. With none to show, the title says why.
func readGoProfile(ctx context.Context, dir string, mode ProfileMode, what, none string, files ...string) *FlameProfile {
	kind := goKind(mode)
	args := []string{platform.ResolveTool("go"), "tool", "pprof", "-traces", "-lines", "-unit=" + kind.pprofUnit, `-ignore=^main\.enamisi|^runtime/pprof\.`}
	traces, err := run(ctx, dir, nil, append(append(args, kind.extra...), files...)...)
	if err != nil {
		return noProfile("pprof failed", traces)
	}
	p := ProfileFromTraces(kind.title, kind.unit, what, traces)
	if p.Root == nil {
		p.Title = none
	}
	return p
}

// HasGoBenchmarks reports whether the package in a folder has any, which are what is profiled then.
func HasGoBenchmarks(dir string) bool {
	files, _ := filepath.Glob(filepath.Join(dir, "*_test.go"))
	for _, f := range files {
		if src, err := os.ReadFile(f); err == nil && reGoBenchmark.Match(src) {
			return true
		}
	}
	return false
}

var reGoBenchmark = regexp.MustCompile(`(?m)^func Benchmark[^a-z]`)

// ServiceURL is the address of the profiles of a program that runs and serves them with
// net/http/pprof. It can be given in short: :6060, localhost:6060, https://host/debug/pprof.
func ServiceURL(addr string) (string, error) {
	if strings.HasPrefix(addr, ":") {
		addr = "localhost" + addr
	}
	if !strings.Contains(addr, "://") {
		addr = "http://" + addr
	}
	u, err := url.Parse(addr)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("not an address: %s", addr)
	}
	path, _, _ := strings.Cut(u.Path, "/debug/pprof")
	u.Path, u.RawPath, u.RawQuery, u.Fragment = strings.TrimSuffix(path, "/")+"/debug/pprof", "", "", ""
	return u.String(), nil
}

// ProfileService measures a program that runs already, for some time.
func ProfileService(ctx context.Context, dir, service string, length time.Duration) Profiles {
	seconds := max(1, int(length.Seconds()+0.5))
	tmp, err := os.MkdirTemp("", "charm-prof-")
	if err != nil {
		return Profiles{ProfCPU: noProfile(err.Error(), nil)}
	}
	defer os.RemoveAll(tmp)
	what := service
	if u, err := url.Parse(service); err == nil {
		what = u.Host
	}
	return readGoProfiles(map[ProfileMode]string{
		ProfCPU: "profile?seconds=" + strconv.Itoa(seconds), ProfHeap: "allocs", ProfMutex: "mutex", ProfGoroutine: "block",
	}, func(mode ProfileMode, name string) *FlameProfile {
		file := filepath.Join(tmp, string(mode))
		if err := fetch(ctx, service+"/"+name, file, length+20*time.Second); err != nil {
			return noProfile("Cannot get the profile: "+err.Error(), nil)
		}
		return readGoProfile(ctx, dir, mode, what, map[ProfileMode]string{
			ProfCPU:       fmt.Sprintf("The program took too little CPU time in %d s to be measured", seconds),
			ProfHeap:      "The program allocated too little memory to be measured",
			ProfMutex:     "No waits for locks: the program has to call runtime.SetMutexProfileFraction to have them measured",
			ProfGoroutine: "No waits: the program has to call runtime.SetBlockProfileRate to have them measured",
		}[mode], file)
	})
}

func fetch(ctx context.Context, from, to string, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, from, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		said, _ := io.ReadAll(io.LimitReader(resp.Body, 200))
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(said)))
	}
	f, err := os.Create(to)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, resp.Body)
	return errors.Join(err, f.Close())
}
