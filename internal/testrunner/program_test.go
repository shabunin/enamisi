package testrunner

import (
	"context"
	"net/http"
	"net/http/httptest"
	httppprof "net/http/pprof"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shabunin/enamisi/internal/platform"
)

const profiledProgram = `package main

import (
	"fmt"
	"os"
	"sync"
	"time"
)

var kept [][]byte

func spin(d time.Duration) (n int) {
	for t := time.Now(); time.Since(t) < d; {
		for i := 0; i < 10000; i++ {
			n += i * i
		}
	}
	return n
}

func allocate() {
	for i := 0; i < 50; i++ {
		kept = append(kept, make([]byte, 1<<20))
	}
}

func contend() {
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := 0; k < 30; k++ {
				mu.Lock()
				time.Sleep(time.Millisecond)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
}

func main() {
	fmt.Println(os.Getenv("ENAMISI_PROFILE") == "", len(os.Args) > 1 && os.Args[1] == "exit")
	allocate()
	contend()
	spin(300 * time.Millisecond)
	for len(os.Args) > 1 && os.Args[1] == "forever" {
		spin(10 * time.Millisecond)
	}
	if len(os.Args) > 1 {
		os.Exit(3)
	}
}
`

func builtProgram(t *testing.T) *GoProgram {
	t.Helper()
	needs(t, "go")
	req := request(t, "app/main.go", map[string]string{"go.mod": "module demo\ngo 1.21\n", "app/main.go": profiledProgram})
	dir := filepath.Dir(req.File)
	p, out, err := BuildGoProgram(context.Background(), dir)
	if err != nil {
		t.Fatalf("%v\n%s", err, strings.Join(out, "\n"))
	}
	t.Cleanup(p.Close)
	if files, _ := os.ReadDir(dir); len(files) != 1 {
		t.Errorf("the build has left something in the project: %v", files)
	}
	return p
}

func (p *GoProgram) command(args ...string) *exec.Cmd {
	cmd := exec.Command(p.Bin, args...)
	cmd.Dir, cmd.Env = p.Dir, platform.EnvIn(p.Dir, p.Env...)
	return cmd
}

// A program is measured to its end, however it ends, and all kinds in one run.
func TestProfileOfAProgram(t *testing.T) {
	p := builtProgram(t)
	for _, args := range [][]string{nil, {"exit"}} {
		out, err := p.command(args...).CombinedOutput()
		if want := map[bool]string{true: "true false\n", false: "true true\n"}[args == nil]; string(out) != want || (err == nil) != (args == nil) {
			t.Errorf("%v: it printed %q and ended with %v", args, out, err)
		}
		all := p.Profiles(context.Background())
		for mode, want := range map[ProfileMode]struct {
			fn    string
			least float64
		}{
			ProfCPU: {"main.spin", 100}, ProfHeap: {"main.allocate", 45 << 10},
			ProfMutex: {"main.contend.func1", 50}, ProfGoroutine: {"main.contend.func1", 50},
		} {
			prof := all[mode]
			if prof.Root == nil {
				t.Fatalf("%v, %s: %s\n%s", args, mode, prof.Title, strings.Join(prof.Output, "\n"))
			}
			r := top(t, prof, want.fn)
			if r.CumVal < want.least || r.Node.File != filepath.Join(p.Dir, "main.go") {
				t.Errorf("%v, %s: %s of %s at %s", args, mode, FormatValue(r.CumVal, prof.Unit), want.fn, r.Node.File)
			}
			for _, r := range prof.TopRows {
				if strings.Contains(r.FuncName, "enamisi") {
					t.Errorf("%s: the profiler is in the profile: %s", mode, r.FuncName)
				}
			}
		}
		for _, f := range []string{"cpu-1", "cpu-2"} {
			os.Remove(filepath.Join(p.results, f))
		}
	}
}

// A program that does not end is asked for what it has measured, and goes on.
func TestProfileOfAProgramThatRuns(t *testing.T) {
	p := builtProgram(t)
	cmd := p.command("forever")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	before := 0.0
	for range 2 {
		time.Sleep(700 * time.Millisecond)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if !p.Ask(ctx) {
			t.Fatal("the program does not answer")
		}
		cancel()
		prof := p.Profiles(context.Background())[ProfCPU]
		if prof.Root == nil || prof.TotalVal <= before {
			t.Fatalf("%s: %v after %v", prof.Title, prof.TotalVal, before)
		}
		before = prof.TotalVal
	}
	cmd.Process.Kill()
	cmd.Wait()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if p.Ask(ctx) {
		t.Error("a program that was killed has answered")
	}
	if prof := p.Profiles(context.Background())[ProfCPU]; prof.TotalVal < before {
		t.Errorf("what was measured before it was killed is lost: %v of %v", prof.TotalVal, before)
	}
}

// Without the hook of the runtime, as with another version of Go, the rest works.
func TestProfileOfAProgramWithoutTheHook(t *testing.T) {
	was := goProfileSource
	defer func() { goProfileSource = was }()
	goProfileSource = strings.Replace(was, "exithook.Add", "exithook.Renamed", 1)
	p := builtProgram(t)
	cmd := p.command("forever")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// It writes by itself, for a program that ends.
	for deadline := time.Now().Add(8 * time.Second); !exists(filepath.Join(p.results, "cpu-1")); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("it writes nothing by itself")
		}
	}
	if !p.Ask(ctx) || p.Profiles(ctx)[ProfCPU].Root == nil {
		t.Error("it measures nothing")
	}
}

func TestProgramThatDoesNotCompile(t *testing.T) {
	needs(t, "go")
	req := request(t, "main.go", map[string]string{"go.mod": "module demo\ngo 1.21\n", "main.go": "package main\n\nfunc main() { x() }\n"})
	_, out, err := BuildGoProgram(context.Background(), req.Root)
	if err == nil || !strings.Contains(strings.Join(out, "\n"), "main.go:3:15: undefined: x") {
		t.Errorf("%v: %q", err, out)
	}
}

func TestProfileOfAService(t *testing.T) {
	needs(t, "go")
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/profile", httppprof.Profile)
	mux.HandleFunc("/debug/pprof/", httppprof.Index)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	service, err := ServiceURL(strings.TrimPrefix(srv.URL, "http://"))
	if err != nil || service != srv.URL+"/debug/pprof" {
		t.Fatalf("%q, %v", service, err)
	}
	go burn(1, time.Now().Add(1500*time.Millisecond))
	all := ProfileService(context.Background(), t.TempDir(), service, time.Second)
	if p := all[ProfCPU]; p.Root == nil || top(t, p, "github.com/shabunin/enamisi/internal/testrunner.burn").CumVal < 100 {
		t.Errorf("CPU: %s %v", p.Title, p.Output)
	}
	if p := all[ProfHeap]; p.Root == nil {
		t.Errorf("heap: %s %v", p.Title, p.Output)
	}
	if p := all[ProfMutex]; p.Root != nil || !strings.Contains(p.Title, "SetMutexProfileFraction") {
		t.Errorf("mutex: %s", p.Title)
	}
	srv.Close()
	if p := ProfileService(context.Background(), t.TempDir(), service, time.Second)[ProfCPU]; p.Root != nil || !strings.HasPrefix(p.Title, "Cannot get") {
		t.Errorf("a service that is gone: %s", p.Title)
	}
	for in, want := range map[string]string{
		":6060": "http://localhost:6060/debug/pprof", "https://x.org/a/debug/pprof/heap?x=1": "https://x.org/a/debug/pprof",
		"http://h:1/": "http://h:1/debug/pprof", "ftp://h": "", "http://": "",
	} {
		if got, err := ServiceURL(in); got != want || (err != nil) != (want == "") {
			t.Errorf("ServiceURL(%q) = %q, %v", in, got, err)
		}
	}
}
