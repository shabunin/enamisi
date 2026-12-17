package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/debugger"
	"github.com/shabunin/enamisi/internal/testrunner"
)

// What is measured: the tests of a package, a program that is run for it, or a service that runs
// already. A Go program runs in Output as ever, and is measured in every way at once.

type profileSource string

const (
	sourceTests   profileSource = "tests"
	sourceProgram profileSource = "program"
	sourceService profileSource = "service"
)

// profiledRun is a program that runs to be profiled.
type profiledRun struct {
	program *testrunner.GoProgram
	asking  bool // it is asked for what it has measured so far
}

// defaultServiceTime is how long a service is measured.
const defaultServiceTime = 10 * time.Second

// profileAgain measures what was measured last, or else what there is to measure.
func (a *App) profileAgain(mode testrunner.ProfileMode) {
	switch {
	case a.profiled != nil:
		a.profileSoFar()
	case a.profileFrom == sourceService:
		a.profileService(a.profileAddr, a.profileTime)
	case a.profileFrom == sourceProgram:
		a.ProfileProgram()
	case a.profileFrom == sourceTests:
		a.ShowFlameProfile(mode)
	default:
		a.profileWhatThereIs(mode)
	}
}

// profileWhatThereIs measures the benchmarks of a package, or the program if it is one without any.
func (a *App) profileWhatThereIs(mode testrunner.ProfileMode) {
	if dir := filepath.Dir(a.ActiveFile); analysis.DetectLang(a.ActiveFile) == analysis.LangGo && !testrunner.HasGoBenchmarks(dir) {
		if file, err := debugger.GoMainFile(a.ProjectRoot, a.ActiveFile); err == nil && filepath.Dir(file) == dir {
			a.ProfileProgram()
			return
		}
	}
	a.ShowFlameProfile(mode)
}

// ProfileProgram builds the program that the active file belongs to, and runs it in Output while it
// is measured. Programs in other languages are measured as they are anyway.
func (a *App) ProfileProgram() {
	if analysis.DetectLang(a.ActiveFile) != analysis.LangGo {
		a.ShowFlameProfile(a.ProfileMode)
		return
	}
	if !a.autoSave() {
		return
	}
	file, err := debugger.GoMainFile(a.ProjectRoot, a.ActiveFile)
	if err != nil {
		a.StatusMsg = "Cannot run: " + err.Error()
		return
	}
	dir, active, started := filepath.Dir(file), a.ActiveFile, time.Now()
	name := filepath.Base(dir)
	label := "Build " + name + " to profile it"
	a.cancelBgJobKind("flame")
	a.profileFrom, a.profiled = sourceProgram, nil
	a.startBgJob("flame-build", label, "output", func(ctx context.Context) func() {
		program, out, err := testrunner.BuildGoProgram(ctx, dir)
		if ctx.Err() != nil && program != nil {
			program.Close()
		}
		return func() {
			if err != nil {
				if len(out) == 0 {
					out = []string{err.Error()}
				}
				header := "$ go build " + name
				a.OutputLines = append([]string{header}, out...)
				a.BottomVisible, a.BottomTab = true, "output"
				a.finishOutput(a.OutputLines, label, "does not compile", debugger.Command{Dir: dir}, active, false, time.Since(started))
				return
			}
			a.runProfiled(program)
			a.jobOutcome = jobOutcome{label: label, quiet: true}
		}
	})
}

// runProfiled runs a program in Output, and shows what it has measured when it ends.
func (a *App) runProfiled(program *testrunner.GoProgram) {
	run := &profiledRun{program: program}
	a.profiled = run
	cmd := debugger.Command{Dir: program.Dir, Steps: [][]string{{program.Bin}}, Env: program.Env}.With(a.RunArgs, a.RunEnv)
	a.runWatched("flame", "Profile "+program.Name, cmd, &runWatch{
		header: strings.TrimSpace("$ " + quoteWords(a.RunEnv) + " " + program.Name + " " + quoteWords(a.RunArgs)),
		tab:    "profiler",
		stopping: func(living context.Context) { // it would end without writing anything
			ctx, cancel := context.WithTimeout(living, 3*time.Second)
			defer cancel()
			program.Ask(ctx)
		},
		ended: func() {
			defer program.Close()
			profiles := program.Profiles(context.Background())
			a.PostAsync(func() {
				if a.profiled != run {
					return // something else is measured now
				}
				a.profiled = nil
				a.takeProfiles(profiles, program.Name)
				if a.BottomTab == "output" && a.runPane == nil {
					a.BottomTab = "profiler"
				}
				a.Render()
			})
		},
		failed: func() {
			program.Close()
			a.profiled = nil
		},
	})
	if a.profiled == run {
		a.StatusMsg = fmt.Sprintf("%s is being profiled — click Output to type into it", program.Name)
		a.tip("PROFILING", "Space l f, r", "What Is Measured So Far", ":stop", "Stop the Program, Show the Profile")
	}
}

// profileSoFar shows what the program that runs has measured by now. It goes on.
func (a *App) profileSoFar() {
	run := a.profiled
	if run == nil {
		a.StatusMsg = "No program is being profiled"
		return
	}
	if run.asking {
		return
	}
	run.asking = true
	a.StatusMsg = "Asking " + run.program.Name + " for its profile…"
	a.background("profile", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		answered := run.program.Ask(ctx)
		var profiles testrunner.Profiles
		if answered {
			profiles = run.program.Profiles(ctx)
		}
		a.PostAsync(func() {
			run.asking = false
			if a.profiled != run {
				return
			}
			if answered {
				a.takeProfiles(profiles, run.program.Name+" so far")
			} else {
				a.StatusMsg = run.program.Name + " does not answer"
			}
			a.Render()
		})
	})
}

// interruptProfiled sends Ctrl+C to the program once it has written its profile: most end at once.
func (a *App) interruptProfiled(p *termPane) {
	run := a.profiled
	a.background("profile", func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		run.program.Ask(ctx)
		a.PostAsync(func() {
			if p.live() {
				p.sess.Key("\x03")
			}
		})
	})
}

// profileService measures a program that runs already and serves its profiles.
func (a *App) profileService(addr string, length time.Duration) {
	service, err := testrunner.ServiceURL(addr)
	if err != nil {
		a.StatusMsg = err.Error()
		return
	}
	a.profileFrom, a.profileAddr, a.profileTime = sourceService, addr, length
	a.profiled = nil
	a.focusProfiler()
	root := a.ProjectRoot
	a.startBgJob("flame", fmt.Sprintf("Profile %s for %s", addr, length), "profiler", func(ctx context.Context) func() {
		profiles := testrunner.ProfileService(ctx, root, service, length)
		return func() { a.takeProfiles(profiles, addr) }
	})
}

// takeProfiles shows what was measured of a run. What was selected stays, where it is still there.
func (a *App) takeProfiles(profiles testrunner.Profiles, of string) {
	for mode, p := range profiles {
		a.setProfile(mode, p)
	}
	if p := a.profile(); p != nil && p.Root != nil {
		a.StatusMsg = fmt.Sprintf("Profile of %s: %s %s", of, p.Title, profileValue(p.TotalVal, p.Unit))
	} else if p != nil {
		a.StatusMsg = p.Title
	}
}

func (a *App) setProfile(mode testrunner.ProfileMode, p *testrunner.FlameProfile) {
	if a.FlameProfiles == nil {
		a.FlameProfiles = make(map[testrunner.ProfileMode]*testrunner.FlameProfile)
	}
	a.FlameProfiles[mode] = p
	a.setBottomScrollOffset("profiler", 0)
	if was := a.profileStates[mode]; was != nil && was.prof != p && p.Root != nil {
		a.profileStates[mode] = was.carriedTo(p)
	}
}

// carriedTo is the state of a newer measurement of the same: with the same functions selected,
// unfolded and zoomed, as far as they are in it.
func (s *profileState) carriedTo(p *testrunner.FlameProfile) *profileState {
	to := newProfileState(p)
	var walk func(old, now *testrunner.FlameNode)
	walk = func(old, now *testrunner.FlameNode) {
		if s.open[old] {
			to.open[now] = true
		} else {
			delete(to.open, now)
		}
		if old == s.sel {
			to.sel = now
		}
		if old == s.zoom {
			to.zoom = now
		}
		same := make(map[string]*testrunner.FlameNode, len(now.Children))
		for _, c := range now.Children {
			same[c.Func()] = c
		}
		for _, c := range old.Children {
			if n := same[c.Func()]; n != nil {
				walk(c, n)
			}
		}
	}
	walk(s.prof.Root, p.Root)
	to.open[p.Root] = true
	to.scroll = s.scroll
	to.follow = to.sel != nil
	if s.byTotal {
		to.sortTop()
	}
	return to
}
