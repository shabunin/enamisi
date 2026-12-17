package testrunner

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/pprof"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

func edgesOf(g *CallGraph) (out []string) {
	for _, e := range g.Edges {
		arrow := "->"
		if e.Residual {
			arrow = "..."
		}
		out = append(out, fmt.Sprintf("%s %s %s %v %v", e.From.Node.Name, arrow, e.To.Node.Name, e.Weight, e.Inline))
	}
	slices.Sort(out)
	return out
}

func TestCallGraph(t *testing.T) {
	stack := func(ms int, names ...string) string {
		return fmt.Sprintf("-----------+---\n      %dms   %s", ms, strings.Join(names, "\n             "))
	}
	p := ProfileFromTraces("CPU time", "ms", "go test", strings.Split(strings.Join([]string{
		stack(50, "leaf /a.go:1 (inline)", "pass /a.go:2", "main /a.go:3"),
		stack(30, "leaf /a.go:1", "main /a.go:4"),
		stack(15, "walk /a.go:5", "visit /a.go:6", "walk /a.go:5", "visit /a.go:6", "main /a.go:7"), // recursion counts once
		stack(5, "rare /a.go:9", "main /a.go:8"),
	}, "\n"), "\n"))
	want := []string{
		"main -> leaf 30 false", "main -> pass 50 false", "main -> rare 5 false", "main -> visit 15 false",
		"pass -> leaf 50 true", "visit -> walk 15 false", "walk -> visit 15 false",
	}
	if got := edgesOf(p.Graph(GraphOptions{})); !slices.Equal(got, want) {
		t.Errorf("the calls:\n%s", strings.Join(got, "\n"))
	}
	// What takes too little is left out, and a function that only passes on goes before the others.
	g := p.Graph(GraphOptions{Nodes: 4, NodeFraction: 0.1, EdgeFraction: 0.01})
	want = []string{"main -> visit 15 false", "main ... leaf 80 false", "visit -> walk 15 false", "walk -> visit 15 false"}
	if got := edgesOf(g); !slices.Equal(got, want) || g.Left != 2 {
		t.Errorf("%d left out:\n%s", g.Left, strings.Join(got, "\n"))
	}
	if n := len((&FlameProfile{}).Graph(GraphOptions{}).Nodes); n != 0 {
		t.Errorf("%d functions in a profile without any", n)
	}
}

var burnt int

func burn(n int, until time.Time) {
	for time.Now().Before(until) {
		s := strings.Fields(strings.Repeat("a bc def ", 50+n))
		sort.Strings(s)
		burnt += len(regexp.MustCompile("b+c*").FindAllString(strings.Join(s, ","), -1))
	}
}

// The graph has the very functions and calls that pprof itself would draw.
func TestCallGraphIsThatOfPprof(t *testing.T) {
	needs(t, "go")
	file := filepath.Join(t.TempDir(), "cpu.prof")
	f, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := pprof.StartCPUProfile(f); err != nil {
		t.Skip(err) // the tests are being profiled themselves
	}
	burn(1, time.Now().Add(700*time.Millisecond))
	pprof.StopCPUProfile()
	f.Close()
	tool := func(args ...string) []string {
		out, err := exec.Command("go", append(append([]string{"tool", "pprof", "-unit=ms"}, args...), os.Args[0], file)...).Output()
		if err != nil {
			t.Fatal(err)
		}
		return outputLines(out)
	}
	p := ProfileFromTraces("CPU time", "ms", "test", tool("-traces", "-lines"))
	if p.Root == nil {
		t.Skip("no samples were taken")
	}
	edge := regexp.MustCompile(`^N\d+ -> N\d+ \[label=" ([\d.]+)ms([^"]*)".*? tooltip="([^"]+?) (->|\.\.\.) ([^"]+) \(`)
	for _, nodes := range []int{8, 25, 80} {
		g := p.Graph(GraphOptions{Nodes: nodes, NodeFraction: 0.005, EdgeFraction: 0.001})
		var want []string
		boxes := 0
		for _, ln := range tool("-dot", fmt.Sprint("-nodecount=", nodes), "-nodefraction=0.005", "-edgefraction=0.001") {
			if m := edge.FindStringSubmatch(ln); m != nil {
				want = append(want, fmt.Sprintf("%s %s %s %s %v", m[3], m[4], m[5], m[1], strings.Contains(m[2], "inline")))
			} else if strings.HasPrefix(ln, "N") && !strings.Contains(ln, " -> ") && strings.Contains(ln, "id=\"node") {
				boxes++
			}
		}
		slices.Sort(want)
		if got := edgesOf(g); !slices.Equal(got, want) || len(g.Nodes) != boxes || len(want) == 0 {
			t.Errorf("%d functions, pprof has %d. The calls:\n%s\nThose of pprof:\n%s", len(g.Nodes), boxes, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
}
