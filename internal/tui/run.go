package tui

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/cbuild"
	"github.com/shabunin/enamisi/internal/debugger"
	"github.com/shabunin/enamisi/internal/platform"
	"github.com/shabunin/enamisi/internal/term"
)

// runInOutput runs a command in the Output tab. It gets a terminal of its own there, so it can draw,
// ask for input, and run as long as it likes. Compiler errors in its output become problems.
func (a *App) runInOutput(kind, label string, cmd debugger.Command) {
	a.runWatched(kind, label, cmd, nil)
}

// runWatch is what else is done about a program that runs in Output.
type runWatch struct {
	header   string                // what to show as its command
	tab      string                // where its result is
	stopping func(context.Context) // before it is stopped; in the background
	ended    func()                // when it has ended, however it did; in the background
	failed   func()                // when it could not be started
}

func (a *App) runWatched(kind, label string, cmd debugger.Command, watch *runWatch) {
	a.closePane(a.runPane)
	a.runPane = nil
	a.BottomVisible = true
	a.BottomTab = "output"
	header := "$ " + cmd.String()
	if len(cmd.Env) > 0 {
		header = "$ " + quoteWords(cmd.Env) + " " + cmd.String()
	}
	if len(cmd.Steps) == 1 && kind == "shell" {
		header = "$ " + label
	}
	tab := "output"
	if watch != nil {
		header, tab = watch.header, watch.tab
	}
	a.OutputLines = []string{header}
	if watch != nil && !term.Supported() {
		a.StatusMsg = "Cannot profile a program here: there are no pseudo-terminals"
		watch.failed()
		return
	}
	if !term.Supported() {
		a.runPiped(kind, label, header, cmd)
		return
	}

	activeFile, started := a.ActiveFile, time.Now()
	p := a.startPane(cmd.Argvs(), cmd.Dir, cmd.Env, true)
	if p.sess == nil {
		a.OutputLines = append(a.OutputLines, p.err.Error())
		a.StatusMsg = "Cannot start: " + p.err.Error()
		if watch != nil {
			watch.failed()
		}
		return
	}
	a.runPane, a.runKind = p, kind
	cancelled := false
	a.startBgJob(kind, label, tab, func(ctx context.Context) func() {
		select {
		case <-p.sess.Done():
		case <-ctx.Done():
			if watch != nil {
				living, end := context.WithCancel(context.Background())
				go func() { <-p.sess.Done(); end() }()
				watch.stopping(living)
			}
			p.sess.Close()
		}
		<-p.sess.Done()
		stopped := ctx.Err() != nil
		a.PostAsync(func() {
			cancelled = stopped
			a.finishRun(p, header, label, cmd, activeFile, cancelled, time.Since(started))
		})
		if watch != nil {
			watch.ended()
		}
		return nil
	})
	a.StatusMsg = fmt.Sprintf("%s — click Output to type into it", label)
}

// finishRun turns the screen of a program that has ended into ordinary output lines.
func (a *App) finishRun(p *termPane, header, label string, cmd debugger.Command, activeFile string, cancelled bool, took time.Duration) {
	if a.runPane != p {
		return // another program runs now
	}
	a.runPane = nil
	plain := append([]string{header}, p.sess.Text(false)...)
	var exit string
	switch {
	case cancelled:
		exit = "cancelled"
	default:
		exit = p.sess.ExitText()
	}
	a.OutputLines = append([]string{header}, p.sess.Text(true)...)
	a.finishOutput(plain, label, exit, cmd, activeFile, p.sess.Err() == nil && !cancelled, took)
}

func (a *App) finishOutput(plain []string, label, exit string, cmd debugger.Command, activeFile string, ok bool, took time.Duration) {
	summary := fmt.Sprintf("%s: %s, %s", label, exit, formatElapsedCompact(took))
	color := "\x1b[38;5;114m"
	if !ok {
		color = "\x1b[38;5;203m"
	}
	a.OutputLines = append(a.OutputLines, color+"["+summary+"]\x1b[0m")
	a.setBottomScrollOffset("output", len(a.OutputLines)) // the end; drawing clamps it
	a.StatusMsg = summary
	a.syncCompilerDiagnosticsFromRun(cmd.Dir, activeFile, plain, ok)
	a.jobOutcome = jobOutcome{label: label, failed: !ok, problems: !ok && len(a.CompilerDiagnostics) > 0}
	a.pollDiskChanges()
	if ok && cmd.Project != nil {
		a.projectBuilt(cmd, strings.TrimPrefix(label, "Run "))
	}
	a.Render()
}

// projectBuilt runs the program that a C project has built, if that was what it was built for.
func (a *App) projectBuilt(cmd debugger.Command, label string) {
	var files []string
	for _, f := range a.Files {
		if analysis.DetectLang(f) == analysis.LangC {
			files = append(files, f)
		}
	}
	root := a.ProjectRoot
	a.background("build", func() {
		if cmd.Program != nil {
			program, err := cmd.Program(context.Background())
			a.PostAsync(func() {
				if err != nil {
					a.StatusMsg = "Cannot run: " + err.Error()
				} else {
					a.runInOutput("run", "Run "+label, debugger.Command{Dir: root, Steps: [][]string{append([]string{program}, cmd.Args...)}, Env: cmd.Env})
				}
				a.Render()
			})
		}
		// Now that it is known how the files are compiled, check them in the same way.
		cmd.Project.LearnFlags(context.Background(), files)
		a.PostAsync(func() { a.reanalyzeActive(); a.Render() })
	})
}

// cProject returns the CMake or make project of the active file.
func (a *App) cProject() (cbuild.Project, bool) {
	file := a.ActiveFile
	if file == "" {
		file = filepath.Join(a.ProjectRoot, "Makefile")
	}
	return cbuild.Find(a.ProjectRoot, file)
}

// makeProject builds targets of the project, or whatever it builds by default.
func (a *App) makeProject(args string) {
	if !a.autoSave() {
		return
	}
	p, ok := a.cProject()
	if !ok {
		a.StatusMsg = "There is no CMakeLists.txt or Makefile here"
		return
	}
	steps, err := p.BuildSteps(cbuild.SplitWords(args)...)
	if err != nil {
		a.StatusMsg = "Cannot build: " + err.Error()
		return
	}
	a.runInOutput("build", strings.TrimSpace("make "+args), debugger.Command{Dir: p.Dir, Steps: steps, Project: &p})
}

// runCMake configures the project, or runs cmake with the given arguments.
func (a *App) runCMake(args string) {
	if !a.autoSave() {
		return
	}
	p, ok := a.cProject()
	if !ok || p.System != cbuild.CMake {
		a.StatusMsg = "There is no CMakeLists.txt here"
		return
	}
	steps, err := p.ConfigureSteps()
	if err != nil {
		a.StatusMsg = "Cannot configure: " + err.Error()
		return
	}
	if args != "" {
		steps = [][]string{append([]string{steps[0][0]}, cbuild.SplitWords(args)...)}
	}
	a.runInOutput("build", strings.TrimSpace("cmake "+args), debugger.Command{Dir: p.Dir, Steps: steps, Project: &p})
}

// chooseTarget lists what the project can build. With a name it builds that right away.
func (a *App) chooseTarget(name string) {
	p, ok := a.cProject()
	if !ok {
		a.StatusMsg = "There is no CMakeLists.txt or Makefile here"
		return
	}
	a.startBgJob("targets", "Targets", "", func(ctx context.Context) func() {
		targets, err := p.Targets(ctx)
		return func() {
			if err != nil {
				a.StatusMsg = "Cannot list the targets: " + err.Error()
				return
			}
			var items []PaletteItem
			for _, t := range targets {
				it := PaletteItem{ID: "target:" + t.Kind + ":" + t.Name, Label: t.Name, Detail: t.Kind, Category: string(p.System)}
				if t.Name == a.runProgram {
					it.Detail += " · the one that runs"
				}
				if t.Name == name {
					a.executePaletteItem(it)
					return
				}
				items = append(items, it)
			}
			switch {
			case name != "":
				a.StatusMsg = fmt.Sprintf("The project has no target %q", name)
			case len(items) == 0:
				a.StatusMsg = "The project has no targets"
			default:
				a.PaletteItems, a.OverlayQuery, a.OverlayIdx = items, "", 0
				a.Overlay = OverlayTargets
				a.StatusMsg = "A program built here is then also what runs and is debugged"
				a.tip("TARGETS", "Enter", "Build It")
			}
		}
	})
}

// buildTarget builds a target that the user chose.
func (a *App) buildTarget(kind, name string) {
	if kind == "executable" || kind == "file" {
		a.runProgram = name
	}
	a.makeProject(debugger.ShellQuote(name))
}

// runPiped runs a command where there are no pseudo-terminals.
func (a *App) runPiped(kind, label, header string, cmd debugger.Command) {
	activeFile, started := a.ActiveFile, time.Now()
	a.startBgJob(kind, label, "output", func(ctx context.Context) func() {
		var out []byte
		var err error
		for _, argv := range cmd.Argvs() {
			c := platform.Command(ctx, argv)
			c.Dir = cmd.Dir
			if len(cmd.Env) > 0 {
				c.Env = platform.EnvIn(cmd.Dir, cmd.Env...)
			}
			platform.ConfigureProcessGroup(c)
			var said []byte
			said, err = c.CombinedOutput()
			if out = append(out, said...); err != nil {
				break
			}
		}
		return func() {
			lines := append([]string{header}, strings.Split(strings.TrimRight(string(out), "\r\n"), "\n")...)
			exit := "exit status 0"
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				exit = ee.String()
			} else if err != nil {
				exit = err.Error()
			}
			a.OutputLines = lines
			a.finishOutput(lines, label, exit, cmd, activeFile, err == nil, time.Since(started))
		}
	})
}
