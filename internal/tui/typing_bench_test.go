package tui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"charm-ide/internal/editor"
	"charm-ide/internal/fs"
)

// typingSource makes a file of about so many lines, of code as it is written.
func typingSource(kind string, lines int) string {
	var b strings.Builder
	switch kind {
	case "go":
		b.WriteString("package main\n\n")
		for i := 0; i*7 < lines; i++ {
			fmt.Fprintf(&b, "func f%d(a, b int) int {\n\tif a > b {\n\t\treturn a - b\n\t}\n\treturn a + b + %d\n}\n\n", i, i)
		}
	case "c":
		for i := 0; i*7 < lines; i++ {
			fmt.Fprintf(&b, "int f%d(int a, int b) {\n\tif (a > b) {\n\t\treturn a - b;\n\t}\n\treturn a + b + %d;\n}\n\n", i, i)
		}
	case "py":
		for i := 0; i*6 < lines; i++ {
			fmt.Fprintf(&b, "def f%d(a, b):\n    if a > b:\n        return a - b\n    return a + b + %d\n\n\n", i, i)
		}
	default:
		for i := 0; i < lines; i++ {
			fmt.Fprintf(&b, "line %d of a text that nothing analyzes, as long as a line of code is\n", i)
		}
	}
	return b.String()
}

// openForTyping opens a file of a kind and a size with the cursor on a new line in its middle,
// and gives what types the next key there and tells how long the key took.
func openForTyping(b *testing.B, kind string, lines int) (*App, func(i int) time.Duration) {
	return openForTypingIn(b, kind, lines, false)
}

// openForTypingIn is openForTyping, in a Git repository that has the file committed if tracked.
func openForTypingIn(b *testing.B, kind string, lines int, tracked bool) (*App, func(i int) time.Duration) {
	root := b.TempDir()
	fp := filepath.Join(root, "main."+kind)
	if err := os.WriteFile(fp, []byte(typingSource(kind, lines)), 0o644); err != nil {
		b.Fatal(err)
	}
	if kind == "go" {
		if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module demo\ngo 1.21\n"), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	if tracked {
		for _, args := range [][]string{{"init", "-q"}, {"add", "-A"},
			{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first"}} {
			cmd := exec.Command("git", args...)
			cmd.Dir = root
			if out, err := cmd.CombinedOutput(); err != nil {
				b.Skipf("git %v: %v %s", args, err, out)
			}
		}
	}
	app := NewApp(fs.NewOSFS(), 160, 48, OutputCallbacks{Write: func(string) {}}, root)
	app.OpenFile(fp)
	buf := app.ActiveBuffer()
	if buf == nil || len(buf.Lines) < lines/2 {
		b.Fatal("the file is not open")
	}
	buf.Cursor = editor.Pos{Line: len(buf.Lines) / 2}
	app.HandleKey("o")
	drain := func() {
		for {
			select {
			case fn := <-app.Events:
				fn()
			default:
				return
			}
		}
	}
	return app, func(i int) time.Duration {
		k := "x"
		if i%8 == 7 {
			k = " "
		}
		start := time.Now()
		app.HandleKey(k)
		d := time.Since(start)
		drain() // what the background sends back is not part of the key
		return d
	}
}

// BenchmarkKeyCheckedAtOnce types in Go files that are analyzed whole at each key, whatever
// that takes: what the analysis of a file costs a key before the file is found heavy and its
// analysis waits for a pause. BenchmarkTypingBySize measures the one or the other, as it falls.
// The line being typed is one that does not parse yet, or a comment.
//
//	go test ./internal/tui/ -run '^$' -bench KeyCheckedAtOnce -benchtime 400x
func BenchmarkKeyCheckedAtOnce(b *testing.B) {
	wasA, wasG := slowAnalysis, slowGoCheck
	slowAnalysis, slowGoCheck = time.Hour, time.Hour
	defer func() { slowAnalysis, slowGoCheck = wasA, wasG }()
	for _, lines := range []int{250, 1000, 4000} {
		for _, text := range []string{"broken", "valid"} {
			b.Run(fmt.Sprintf("go/%d/%s", lines, text), func(b *testing.B) {
				app, key := openForTyping(b, "go", lines)
				if text == "valid" { // a comment: the file parses at each key
					app.HandleKey("/")
					app.HandleKey("/")
				}
				for i := 0; i < 16; i++ {
					key(i)
				}
				took := make([]time.Duration, 0, b.N)
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					took = append(took, key(i))
				}
				b.StopTimer()
				slices.Sort(took)
				us := func(d time.Duration) float64 { return float64(d.Microseconds()) }
				b.ReportMetric(us(took[len(took)/2]), "p50-µs")
				b.ReportMetric(us(took[len(took)*99/100]), "p99-µs")
				b.ReportMetric(0, "ns/op")
				app.StopStatusTicker()
				app.CloseTerminals()
			})
		}
	}
}

// BenchmarkTypingBySize types in the middle of files of growing size with the thresholds of a
// real session, and reports what a key costs: the median, the 99th percentile and the worst;
// the worst of the first keys, which find out how heavy the file is; how long the editor is
// busy at once when typing pauses, which a key typed just then waits for, at the first pause in
// the file and at the ones after it; and what the first key in NORMAL mode costs right after
// typing, one that moves the cursor and a command, which waits for the analysis that was put
// off. What a key costs must not grow with the file.
//
//	go test ./internal/tui/ -run '^$' -bench TypingBySize -benchtime 400x
//
// BenchmarkTypingInARepository types in files that Git has a version of, so that their changed
// lines are marked at each key, and are analyzed at once: what the marks cost a key.
//
//	go test ./internal/tui/ -run '^$' -bench TypingInARepository -benchtime 400x
func BenchmarkTypingInARepository(b *testing.B) {
	for _, kind := range []string{"txt", "go"} {
		for _, lines := range []int{1000, 10000, 50000} {
			b.Run(fmt.Sprintf("%s/%d", kind, lines), func(b *testing.B) {
				app, key := openForTypingIn(b, kind, lines, true)
				for i := 0; i < 16; i++ {
					key(i)
				}
				if len(app.GitSigns[app.ActiveFile]) == 0 {
					b.Fatal("no line is marked as changed")
				}
				took := make([]time.Duration, 0, b.N)
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					took = append(took, key(i))
				}
				b.StopTimer()
				slices.Sort(took)
				us := func(d time.Duration) float64 { return float64(d.Microseconds()) }
				b.ReportMetric(us(took[len(took)/2]), "p50-µs")
				b.ReportMetric(us(took[len(took)*99/100]), "p99-µs")
			})
		}
	}
}

func BenchmarkTypingBySize(b *testing.B) {
	wasA, wasG, wasP := slowAnalysis, slowGoCheck, analysisPause
	slowAnalysis, slowGoCheck, analysisPause = 8*time.Millisecond, 5*time.Millisecond, 150*time.Millisecond
	defer func() { slowAnalysis, slowGoCheck, analysisPause = wasA, wasG, wasP }()
	for _, kind := range []string{"txt", "go", "c", "py"} {
		sizes := []int{1000, 10000, 100000}
		if kind == "go" {
			sizes = []int{1000, 3000, 6000, 10000, 100000} // around where a file becomes heavy
		}
		for _, lines := range sizes {
			b.Run(fmt.Sprintf("%s/%d", kind, lines), func(b *testing.B) {
				app, key := openForTyping(b, kind, lines)
				// The first keys find out how heavy the file is, as in a session.
				var first time.Duration
				for i := 0; i < 16; i++ {
					first = max(first, key(i))
				}
				took := make([]time.Duration, 0, b.N)
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					took = append(took, key(i))
				}
				b.StopTimer()
				// A key that adds a line moves what is known of the lines below it.
				var newline []time.Duration
				for i := 0; i < 15; i++ {
					start := time.Now()
					app.HandleKey("\r")
					newline = append(newline, time.Since(start))
					key(i)
				}
				slices.Sort(newline)
				// When typing pauses, what was put off is done: how long a key typed just then
				// would wait, and how long a command that needs the answers at once.
				// A C or Python file has nothing put off that way: its text is joined and
				// handed to the background a moment after the last key, which is timed as well.
				var firstPause, pause, command time.Duration
				native := kind == "c" || kind == "py"
				for round := 0; round < 2 && (app.analysisPending != "" || native); round++ {
					firstPause, pause = max(firstPause, pause), 0
					start := time.Now()
					if fp := app.analysisPending; fp != "" {
						app.settleWhenPaused(fp, app.analysisSeq)
						pause = time.Since(start)
					}
					// The answers of the background come one by one, the check of the package
					// last: the longest of them is what a key waits for.
					quiet := time.Now()
					for end := time.Now().Add(10 * time.Second); time.Now().Before(end) &&
						(app.analysisPending != "" || time.Since(quiet) < 3*goCheckDebounce); {
						select {
						case fn := <-app.Events:
							start = time.Now()
							fn()
							pause = max(pause, time.Since(start))
							quiet = time.Now()
						case <-time.After(time.Millisecond):
						}
					}
					key(0)
				}
				// Back in NORMAL mode right after the last key: a key that moves the cursor does
				// not wait for the analysis, a command does.
				var move time.Duration
				if app.analysisPending != "" {
					app.HandleKey("\x1b")
					start := time.Now()
					app.HandleKey("k")
					move = time.Since(start)
				}
				if app.analysisPending != "" {
					start := time.Now()
					app.settleAnalysis()
					command = time.Since(start)
				}
				slices.Sort(took)
				us := func(d time.Duration) float64 { return float64(d.Microseconds()) }
				b.ReportMetric(us(took[len(took)/2]), "p50-µs")
				b.ReportMetric(us(took[len(took)*99/100]), "p99-µs")
				b.ReportMetric(us(took[len(took)-1]), "max-µs")
				b.ReportMetric(us(newline[len(newline)/2]), "newline-µs")
				b.ReportMetric(us(first), "first-µs")
				b.ReportMetric(us(firstPause), "pause1-µs")
				b.ReportMetric(us(pause), "pause-µs")
				b.ReportMetric(us(move), "move-µs")
				b.ReportMetric(us(command), "command-µs")
				b.ReportMetric(0, "ns/op")
				app.StopStatusTicker()
				app.CloseTerminals()
			})
		}
	}
}
