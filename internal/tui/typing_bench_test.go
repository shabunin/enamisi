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

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/fs"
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

// typingBusy is the longest that the interface was busy with one answer of the background
// between the keys of openForTyping. A key typed at that moment waits that long.
var typingBusy time.Duration

// useEngines has clangd or Jedi answer for a C or a Python file, if it is installed, as in a
// session, and waits until it is up: pump handles what the background sends back, for a time.
// Without them the keys of these files are measured with nothing to wait for. It returns what
// stops the program, and whether it answers.
func useEngines(app *App, kind string, pump func(time.Duration)) (stop func(), on bool) {
	switch kind {
	case "c":
		app.UseClangd()
		_, missing := exec.LookPath("clangd")
		for end := time.Now().Add(10 * time.Second); missing == nil && !analysis.ClangdReady(app.ProjectRoot) && time.Now().Before(end); {
			pump(50 * time.Millisecond) // it is started a moment after the file is looked at
		}
		return analysis.StopClangd, analysis.ClangdReady(app.ProjectRoot)
	case "py":
		app.UseJedi()
		for end := time.Now().Add(10 * time.Second); app.jediStarting && time.Now().Before(end); {
			pump(50 * time.Millisecond)
		}
		return analysis.StopJedi, analysis.JediReady()
	}
	return func() {}, false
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
				start := time.Now()
				fn()
				typingBusy = max(typingBusy, time.Since(start))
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
				native := kind == "c" || kind == "py"
				pump := func(d time.Duration) { // what the background and the timers send back
					for end := time.Now().Add(d); time.Now().Before(end); {
						select {
						case fn := <-app.Events:
							start := time.Now()
							fn()
							typingBusy = max(typingBusy, time.Since(start))
						case <-time.After(time.Millisecond):
						}
					}
				}
				stop, engine := useEngines(app, kind, pump)
				defer stop()
				// The first keys find out how heavy the file is, as in a session.
				var first time.Duration
				for i := 0; i < 16; i++ {
					first = max(first, key(i))
				}
				took := make([]time.Duration, 0, b.N)
				typingBusy = 0
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					took = append(took, key(i))
					// A C or a Python file is looked at a moment after a key, and clangd and Jedi
					// are asked then. Keys that come one right after the other call all of that
					// off: every tenth waits, so that these keys are typed while it is done.
					if native && i%10 == 9 {
						pump(70 * time.Millisecond)
					}
				}
				b.StopTimer()
				event := typingBusy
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
				if native {
					// event is the longest that an answer of the background kept the interface
					// between the keys, and engine whether clangd or Jedi gave such answers.
					b.ReportMetric(us(event), "event-µs")
					b.ReportMetric(map[bool]float64{true: 1}[engine], "engine")
				}
				b.ReportMetric(0, "ns/op")
				app.StopStatusTicker()
				app.CloseTerminals()
			})
		}
	}
}

// BenchmarkTypingInACall types between the brackets of a call, where the signature of what is
// called is shown, and draws the screen after each key as a session does. plain is a key of the
// same line before the bracket, call one after it, and after the longest that the interface
// was busy with what the keys left to be done once they paused: afterplain is that for the
// keys before the bracket. shown is how often the signature was there after a pause.
//
//	go test ./internal/tui/ -run '^$' -bench TypingInACall -benchtime 300x
func BenchmarkTypingInACall(b *testing.B) {
	wasA, wasG, wasP, wasR := slowAnalysis, slowGoCheck, analysisPause, slowRefresh
	slowAnalysis, slowGoCheck, analysisPause, slowRefresh = 8*time.Millisecond, 5*time.Millisecond, 150*time.Millisecond, 40*time.Millisecond
	defer func() { slowAnalysis, slowGoCheck, analysisPause, slowRefresh = wasA, wasG, wasP, wasR }()
	for _, c := range []struct {
		kind  string
		lines int
	}{{"go", 300}, {"go", 1000}, {"go", 3000}, {"go", 10000}, {"go", 100000}, {"c", 10000}, {"py", 10000}} {
		b.Run(fmt.Sprintf("%s/%d", c.kind, c.lines), func(b *testing.B) {
			app, _ := openForTyping(b, c.kind, c.lines)
			defer app.CloseTerminals()
			defer app.StopStatusTicker()
			var busy time.Duration
			settle := func(d time.Duration) { // what the background and the timers send back
				for end := time.Now().Add(d); time.Now().Before(end); {
					select {
					case fn := <-app.Events:
						start := time.Now()
						fn()
						busy = max(busy, time.Since(start))
					case <-time.After(time.Millisecond):
					}
				}
			}
			key := func(k string) time.Duration {
				start := time.Now()
				app.HandleKey(k)
				app.Render()
				return time.Since(start)
			}
			median := func(d []time.Duration) float64 {
				slices.Sort(d)
				return float64(d[len(d)/2].Microseconds())
			}
			// A new line in a function in the middle of the file, above its last statement.
			buf := app.ActiveBuffer()
			app.HandleKey("\x1b")
			app.HandleKey("u")
			at := len(buf.Lines) / 2
			for !strings.Contains(buf.Lines[at], "return a + b") {
				at++
			}
			buf.Cursor = editor.Pos{Line: at}
			app.HandleKey("O")
			settle(400 * time.Millisecond)                  // the file is found heavy or not, as in a session
			stop, engine := useEngines(app, c.kind, settle) // clangd or Jedi, as in a session
			defer stop()
			var plain, call []time.Duration
			busy = 0
			for i := 0; i < 60; i++ {
				plain = append(plain, key("v"))
				if i%10 == 9 {
					settle(60 * time.Millisecond)
				}
			}
			settle(300 * time.Millisecond)
			idle := busy
			assign := " := f1("
			if c.kind != "go" {
				assign = " = f1("
			}
			for _, k := range assign {
				key(string(k))
			}
			settle(400 * time.Millisecond)
			busy = 0
			line, opened := buf.Lines[buf.Cursor.Line], buf.Cursor
			pauses, shown := 0, 0
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				k := "1"
				if i%6 == 5 {
					k = ","
				}
				if i%24 == 23 { // the call again: a line that grows on is a measure of its own
					buf.Lines[opened.Line], buf.Cursor = line, opened
				}
				call = append(call, key(k))
				if i%20 == 19 {
					settle(250 * time.Millisecond) // a pause, in which the signature is asked for
					pauses++
					if app.sigInfo != nil {
						shown++
					}
				}
			}
			b.StopTimer()
			for end := time.Now().Add(3 * time.Second); app.sigInfo == nil && c.kind == "go" && time.Now().Before(end); {
				settle(30 * time.Millisecond) // in a file whose analysis waits for a pause, it does too
			}
			if app.sigInfo == nil && c.kind == "go" {
				b.Fatalf("no signature is shown for %q", app.ActiveBuffer().Lines[app.ActiveBuffer().Cursor.Line])
			}
			if engine && shown == 0 && pauses > 0 {
				// Seen when Jedi read the whole file anew for each question, a quarter to half
				// a second in this file: on a busy machine each answer came after the editor
				// had given up waiting for it. If it is seen again, what is known is told.
				start := time.Now()
				sem, src := app.semLater(buf.FilePath)()
				sig := sem.SignatureHelp(buf.FilePath, src, buf.Cursor.Line, buf.Cursor.Col)
				b.Logf("no signature at any of %d pauses: one is being asked for %v, the text is joined %v, asked now it is there %v after %v, for %q",
					pauses, app.sigBusy, buf.ContentJoined(), sig != nil, time.Since(start), buf.Lines[buf.Cursor.Line])
			}
			b.ReportMetric(median(plain), "plain-µs")
			b.ReportMetric(median(call), "call-µs")
			b.ReportMetric(float64(call[len(call)*99/100].Microseconds()), "call99-µs")
			b.ReportMetric(float64(busy.Microseconds()), "after-µs")
			b.ReportMetric(float64(idle.Microseconds()), "afterplain-µs")
			b.ReportMetric(float64(shown*100/max(pauses, 1)), "shown-%")
			b.ReportMetric(0, "ns/op")
		})
	}
}
