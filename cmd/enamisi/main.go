package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/config"
	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/platform"
	"github.com/shabunin/enamisi/internal/tui"
	"github.com/shabunin/enamisi/internal/vcs"
)

func main() {
	config.MoveOldFolders() // from when the editor was named charm-ide
	// Handle standalone CLI subcommands before switching terminal to raw alternate screen
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "doctor", "check", "diag":
			runDoctorCLI(os.Args[2:])
			return
		case "config", "settings", "cfg":
			runConfigCLI(os.Args[2:])
			return
		case "unused", "unused-functions":
			runUnusedCLI(os.Args[2:])
			return
		case "version", "--version", "-v":
			fmt.Printf("enamisi %s\n", platform.BuildInfo())
			return
		case "help", "--help", "-h":
			printCLIHelp()
			return
		case "sessions":
			os.Exit(listSessionsCLI())
		case "attach":
			needTerminal()
			os.Exit(attachCLI(os.Args[2:]))
		case sessionServerArg:
			os.Exit(runSessionServer(os.Args[2:]))
		}
	}

	needTerminal()
	// -s starts the editor as a session, which :detach leaves running, and the setting
	// "sessions" does so at every start. --direct starts it as a program of this terminal.
	args, asSession, direct := os.Args[1:], false, false
	for len(args) > 0 {
		switch args[0] {
		case "-s", "--session":
			asSession = true
		case "--direct":
			direct = true
		default:
			goto parsed
		}
		args = args[1:]
	}
parsed:
	target := "."
	if len(args) > 0 {
		target = args[0]
	}
	root, file := resolveTarget(target)
	if !asSession && !direct && os.Getenv(sessionEnv) == "" {
		// The settings of the project that is opened, wherever it is opened from.
		asSession = config.Load(root).Config.Sessions
	}
	if asSession && !direct {
		if os.Getenv(sessionEnv) != "" {
			fmt.Fprintln(os.Stderr, "enamisi: this is a terminal of a session already: started here, another would be shown inside it. Add --direct to start one that is not a session.")
			os.Exit(1)
		}
		if code, started := openSession(root, file); started {
			os.Exit(code)
		}
		// No session could be started: the editor is of use without one.
	}

	cols, rows := terminalSize()
	restore := enableRawMode()
	var cleanupOnce sync.Once
	cleanup := func() {
		cleanupOnce.Do(func() {
			_, _ = os.Stdout.WriteString(leaveScreen)
			restore()
			platform.CleanupTemp()
		})
	}
	defer cleanup()

	_, _ = os.Stdout.WriteString(enterScreen)

	callbacks := tui.OutputCallbacks{
		Write: func(ansi string) {
			_, _ = os.Stdout.WriteString(ansi)
		},
		CopyClip: func(text string) {
			if text != "" {
				_, _ = os.Stdout.WriteString(clipboardSequence(text))
			}
		},
	}
	app, stop := startApp(cols, rows, callbacks, root, file)
	defer func() {
		stop()
		if app.FatalMsg != "" {
			cleanup()
			fmt.Fprintln(os.Stderr, app.FatalMsg)
		}
	}()

	// Listen for terminal resize events and graceful shutdown signals across Unix & Windows
	stopSignals := watchResizeAndSignals(func(c, r int) {
		app.PostAsync(func() {
			app.Resize(c, r)
		})
	}, func() {
		// Buffers belong to the UI goroutine: let it store unsaved work, but do not wait for a hung one.
		stored := make(chan struct{})
		app.PostAsync(func() {
			app.WriteRecovery()
			close(stored)
		})
		select {
		case <-stored:
		case <-time.After(2 * time.Second):
		}
		cleanup()
	})
	defer stopSignals()

	stdinCh := make(chan []byte, 64)
	go func() {
		defer close(stdinCh)
		buf := make([]byte, 32*1024)
		for {
			n, err := terminalInput.Read(buf)
			if n > 0 {
				stdinCh <- append([]byte(nil), buf[:n]...)
			}
			if err != nil || n == 0 {
				return
			}
		}
	}()
	runLoop(app, stdinCh)
}

// needTerminal ends the program where no key would come to it.
func needTerminal() {
	if why := noTerminal(); why != "" {
		fmt.Fprintln(os.Stderr, "enamisi:", why)
		os.Exit(1)
	}
}

const (
	// enterScreen takes the other screen of the terminal, asks for the mouse with its buttons held
	// and for pastes in brackets, and hides the cursor. leaveScreen gives all of it back.
	enterScreen = "\x1b[?1049h\x1b[?1002h\x1b[?1006h\x1b[?2004h\x1b[?25l"
	leaveScreen = "\x1b[?2004l\x1b[?1002l\x1b[?1000l\x1b[?1006l\x1b[?25h\x1b[?1049l"
)

// clipboardSequence is what has the terminal take a text into the clipboard.
func clipboardSequence(text string) string {
	return "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(text)) + "\x07"
}

// resolveTarget finds the project of what the editor is started on, and the file to open in
// it, if one is named: one that is there, or one that is to be made.
func resolveTarget(target string) (root, file string) {
	osfs := fs.NewOSFS()
	cwd, _ := os.Getwd()
	if target == "stdlib" || target == "goroot" {
		target = filepath.Join(analysis.GoRootSrcDir(osfs), "fmt")
	}
	resolved := osfs.ResolvePath(cwd, target)
	home, _ := os.UserHomeDir()
	if osfs.Exists(resolved) && !osfs.IsDir(resolved) {
		return projectOf(filepath.Dir(resolved), home, os.TempDir()), resolved
	}
	if !osfs.Exists(resolved) {
		if !osfs.IsDir(filepath.Dir(resolved)) {
			fmt.Fprintf(os.Stderr, "enamisi: %s: no such file or directory\n", target)
			os.Exit(1)
		}
		return projectOf(filepath.Dir(resolved), home, os.TempDir()), resolved
	}
	return resolved, ""
}

// startApp makes the editor of a project and starts what works for it. stop ends all of that.
func startApp(cols, rows int, callbacks tui.OutputCallbacks, root, file string) (app *tui.App, stop func()) {
	// Started by make, the IDE is not a part of that build.
	for _, k := range []string{"MAKEFLAGS", "MFLAGS", "MAKELEVEL", "MAKEOVERRIDES"} {
		_ = os.Unsetenv(k)
	}
	if exe, err := os.Executable(); err == nil {
		analysis.WorkerProgram = exe // for the checks that this program is started anew for
	}
	osfs := fs.NewOSFS()
	if file != "" {
		app = tui.NewProjectApp(osfs, cols, rows, callbacks, root, file)
	} else {
		app = tui.NewApp(osfs, cols, rows, callbacks, root)
	}
	app.AutoStartShell = true
	app.UseClangd()
	app.UseJedi()
	app.StartStatusTicker()
	app.IndexDocsAtFirstStart()
	go vcs.PruneLocalHistory(time.Now()) // the history of files that are long gone
	app.Render()
	return app, func() {
		app.StopStatusTicker()
		app.CancelBgJobs()
		app.CloseTerminals()
		analysis.StopClangd()
		analysis.StopGopls()
		analysis.StopGoWorkers()
		analysis.StopJedi()
		if app.Debug != nil {
			app.Debug.Close()
		}
	}
}

const (
	escTimeout   = 30 * time.Millisecond // how long a lone Esc may still become an escape sequence
	pasteTimeout = 3 * time.Second       // how long a paste may stall before it is taken as complete
)

// runLoop feeds terminal input and background events to the app until it exits. Input that
// ends is a terminal that is gone.
func runLoop(app *tui.App, stdinCh <-chan []byte) {
	handle := func(tokens []string) {
		for _, raw := range tokens {
			if !app.InIDE {
				return
			}
			if strings.HasPrefix(raw, "\x1b[<") {
				if button, col, row, press, ok := parseSGRMouse(raw); ok {
					if !app.HandleTerminalMouse(button, col, row, press) {
						if kind, shift, ok := mouseKind(button, press); ok {
							app.Guard("mouse handling", func() { app.HandleMouse(kind, col, row, shift) })
						}
					}
					continue
				}
			}
			app.HandleKey(raw)
		}
	}

	var dec inputDecoder
	for app.InIDE {
		var timeout <-chan time.Time
		if dec.Pasting() {
			timeout = time.After(pasteTimeout)
		} else if dec.Waiting() {
			timeout = time.After(escTimeout)
		}
		select {
		case chunk, ok := <-stdinCh:
			if !ok {
				// The terminal is gone: keep unsaved work for the next start.
				app.WriteRecovery()
				return
			}
			handle(dec.Feed(chunk))
		case <-timeout:
			handle(dec.Flush())
		case ev := <-app.Events:
			if ev != nil {
				app.Guard("background task", ev)
			}
		}
	}
}

func runDoctorCLI(args []string) {
	asJSON := false
	plain := false
	strict := false
	for _, a := range args {
		switch a {
		case "--json", "-j":
			asJSON = true
		case "--plain", "--no-color":
			plain = true
		case "--strict":
			strict = true
		}
	}
	rep := platform.RunDoctor()
	if asJSON {
		fmt.Print(platform.FormatDoctorJSON(rep))
	} else {
		fmt.Print(platform.FormatDoctorText(rep, !plain))
	}
	if strict && len(rep.MissingRequired) > 0 {
		os.Exit(1)
	}
}

func runConfigCLI(args []string) {
	cwd, _ := os.Getwd()
	res := config.Load(cwd)
	sub := "show"
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
	}
	switch sub {
	case "show", "dump", "--json":
		b, _ := json.MarshalIndent(res.Config, "", "  ")
		fmt.Println(string(b))
	case "path":
		fmt.Println(res.GlobalPath)
	case "init":
		p, err := config.EnsureFile(res.Global) // the user's settings only, not this project's
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Config ready: %s\n", p)
	case "reset":
		def := config.Default()
		if err := config.Save(res.GlobalPath, def); err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Reset defaults in %s\n", res.GlobalPath)
	case "get":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "Usage: enamisi config get <key>")
			os.Exit(1)
		}
		if v, ok := res.Config.GetString(args[1]); ok {
			fmt.Println(v)
		} else {
			fmt.Fprintf(os.Stderr, "unknown setting %q\n", args[1])
			os.Exit(1)
		}
	case "set":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "Usage: enamisi config set <key> [value]  (or <key>=<value>)")
			os.Exit(1)
		}
		rawKey := args[1]
		rawVal := ""
		if eq := strings.Index(rawKey, "="); eq > 0 {
			rawVal = rawKey[eq+1:]
			rawKey = rawKey[:eq]
		} else if len(args) >= 3 {
			rawVal = strings.Join(args[2:], " ")
		}
		loaded := res.Config
		key, val, err := res.Config.SetByKey(rawKey, rawVal)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		// Only what was set goes to the user's file, not what this project's file sets.
		global := config.Changed(res.Global, loaded, res.Config)
		if err := config.Save(res.GlobalPath, global); err != nil {
			fmt.Fprintf(os.Stderr, "error saving %s: %v\n", res.GlobalPath, err)
			os.Exit(1)
		}
		fmt.Printf("%s = %s (saved to %s)\n", key, val, res.GlobalPath)
		if slices.Contains(res.ProjectKeys, key) {
			fmt.Printf("%s sets %s too, and wins in this project\n", res.ProjectPath, key)
		}
	default:
		fmt.Fprintf(os.Stderr, "Usage: enamisi config [show|path|init|reset|get <key>|set <key> <value>]\n")
		os.Exit(1)
	}
}

func printCLIHelp() {
	fmt.Printf(`Enamisi (%s) — Terminal IDE

Usage:
  enamisi [path]                Open directory or file
  enamisi -s [path]             The same as a session: :detach leaves it running
  enamisi attach [name]         Come back to a session (of this project, if not named)
  enamisi sessions              List the sessions that are running
  enamisi stdlib                Browse Go standard library (GOROOT/src)
  enamisi config [subcmd]       Manage settings (%s)
    show | path | init | reset    Inspect or reset config.json
    get <key> | set <key> <val>   Read or update a setting
  enamisi doctor [flags]        Check installed toolchains & debuggers
    --json | --plain | --strict   Output format & exit mode
  enamisi unused [dir]          List the Go functions that nothing can reach
    --json                        As one JSON object
  enamisi version               Show platform & Go version
`, platform.HostSummary(), config.GlobalPath())
}

// parseSGRMouse decodes a mouse report into its button code and 0-based cell.
func parseSGRMouse(seq string) (button, col, row int, press, ok bool) {
	body, found := strings.CutPrefix(seq, "\x1b[<")
	if !found || body == "" {
		return 0, 0, 0, false, false
	}
	final := body[len(body)-1]
	parts := strings.Split(body[:len(body)-1], ";")
	if len(parts) != 3 || final != 'M' && final != 'm' {
		return 0, 0, 0, false, false
	}
	var n [3]int
	for i, p := range parts {
		v, err := strconv.Atoi(p)
		if err != nil {
			return 0, 0, 0, false, false
		}
		n[i] = v
	}
	return n[0], n[1] - 1, n[2] - 1, final == 'M', true
}

// mouseKind names the mouse events the IDE itself uses.
func mouseKind(button int, press bool) (kind string, shift, ok bool) {
	shift = button&4 != 0
	switch motion := button&32 != 0; {
	case button&64 != 0 && button&3 == 2:
		return "wheel-left", shift, true
	case button&64 != 0 && button&3 == 3:
		return "wheel-right", shift, true
	case button&64 != 0 && button&1 == 0:
		return "wheel-up", shift, true
	case button&64 != 0:
		return "wheel-down", shift, true
	case button&3 == 2 && press && !motion:
		return "menu", shift, true // the right button
	case button&3 != 0:
		return "", false, false
	case !press:
		return "release", shift, true
	case motion:
		return "drag", shift, true
	}
	if button&8 != 0 {
		return "alt-click", shift, true // the left button with Alt (Meta): marks a window
	}
	return "click", shift, true
}
