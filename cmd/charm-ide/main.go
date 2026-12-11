//go:build !js

package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"unicode/utf8"

	"charm-ide/internal/analysis"
	"charm-ide/internal/config"
	"charm-ide/internal/fs"
	"charm-ide/internal/platform"
	"charm-ide/internal/tui"
)

func main() {
	// Handle standalone CLI subcommands before switching terminal to raw alternate screen
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "doctor", "check", "diag":
			runDoctorCLI(os.Args[2:])
			return
		case "config", "settings", "cfg":
			runConfigCLI(os.Args[2:])
			return
		case "version", "--version", "-v":
			fmt.Printf("charm-ide (%s · %s)\n", platform.HostSummary(), runtime.Version())
			return
		case "help", "--help", "-h":
			printCLIHelp()
			return
		}
	}

	osfs := fs.NewOSFS()
	cwd, _ := os.Getwd()

	target := "."
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "stdlib", "goroot":
			target = filepath.Join(analysis.GoRootSrcDir(osfs), "fmt")
		default:
			target = os.Args[1]
		}
	}

	resolved := osfs.ResolvePath(cwd, target)
	openFile := ""
	if osfs.Exists(resolved) && !osfs.IsDir(resolved) {
		openFile = resolved
		resolved = filepath.Dir(resolved)
	}

	cols, rows := terminalSize()
	restore := enableRawMode()
	cleanup := func() {
		_, _ = os.Stdout.WriteString("\x1b[?2004l\x1b[?1002l\x1b[?1000l\x1b[?1006l\x1b[?25h\x1b[?1049l")
		restore()
	}
	defer cleanup()

	// Enter alternate screen buffer, enable SGR button-event mouse tracking + bracketed paste mode, and hide cursor cleanly
	_, _ = os.Stdout.WriteString("\x1b[?1049h\x1b[?1002h\x1b[?1006h\x1b[?2004h\x1b[?25l")

	loadedCfg := config.Load(resolved)
	fontSize := loadedCfg.Config.FontSize
	if fontSize < 9 || fontSize > 32 {
		fontSize = 14
	}

	app := tui.NewApp(osfs, cols, rows, tui.OutputCallbacks{
		Write: func(ansi string) {
			_, _ = os.Stdout.WriteString(ansi)
		},
		CopyClip: func(text string) {
			if text == "" {
				return
			}
			encoded := base64.StdEncoding.EncodeToString([]byte(text))
			_, _ = os.Stdout.WriteString("\x1b]52;c;" + encoded + "\x07")
		},
		SetFontSize: func(action string, size int) int {
			switch action {
			case "inc":
				fontSize++
			case "dec":
				fontSize--
			case "reset":
				fontSize = 14
			case "set":
				fontSize = size
			}
			if fontSize < 9 {
				fontSize = 9
			}
			if fontSize > 32 {
				fontSize = 32
			}
			_, _ = os.Stdout.WriteString(fmt.Sprintf("\x1b]9999;font:%s:%d\x07", action, fontSize))
			return fontSize
		},
	}, true, resolved)
	if app.FontSize != fontSize {
		fontSize = app.FontSize
	}
	if loadedCfg.GlobalLoaded || loadedCfg.ProjectLoaded {
		_, _ = os.Stdout.WriteString(fmt.Sprintf("\x1b]9999;font:set:%d\x07", fontSize))
	}
	app.StartStatusTicker()
	defer func() {
		app.StopStatusTicker()
		app.CancelBgJobs()
		app.CancelEmbeddedTerm()
		if app.Debug != nil {
			app.Debug.Close()
		}
	}()
	if openFile != "" {
		app.OpenFile(openFile)
	}
	if app.CheckFirstStartDocScan() || openFile != "" {
		app.Render()
	}

	// Listen for terminal resize events and graceful shutdown signals across Unix & Windows
	stopSignals := watchResizeAndSignals(func(c, r int) {
		app.PostAsync(func() {
			app.Resize(c, r)
		})
	}, cleanup)
	defer stopSignals()

	// Read stdin asynchronously so background indexing/scanning events stream smoothly into the UI loop
	stdinCh := make(chan string, 64)
	go func() {
		defer close(stdinCh)
		buf := make([]byte, 1024)
		for {
			n, err := os.Stdin.Read(buf)
			if err != nil || n <= 0 {
				return
			}
			stdinCh <- string(buf[:n])
		}
	}()

	var pendingInput string
	for app.InIDE {
		select {
		case chunk, ok := <-stdinCh:
			if !ok {
				return
			}
			pendingInput += chunk
			// Drain any immediately queued chunks so multi-chunk pastes or fast mouse drags are coalesced
			for len(stdinCh) > 0 {
				nextChunk, more := <-stdinCh
				if !more {
					break
				}
				pendingInput += nextChunk
			}
			var tokens []string
			tokens, pendingInput = splitTermStream(pendingInput, false)
			for _, raw := range tokens {
				if !app.InIDE {
					break
				}
				if strings.HasPrefix(raw, "\x1b[<") {
					if kind, col, row, shift, ok := parseSGRMouse(raw); ok {
						app.HandleMouse(kind, col, row, shift)
						continue
					}
				}
				app.HandleKey(raw)
			}
		case ev := <-app.Events:
			if ev != nil {
				ev()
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
		p, err := config.EnsureFile(res.Config)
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
			fmt.Fprintln(os.Stderr, "Usage: charm-ide config get <key>")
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
			fmt.Fprintln(os.Stderr, "Usage: charm-ide config set <key> [value]  (or <key>=<value>)")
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
		key, val, err := res.Config.SetByKey(rawKey, rawVal)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		if err := config.Save(res.GlobalPath, res.Config); err != nil {
			fmt.Fprintf(os.Stderr, "error saving %s: %v\n", res.GlobalPath, err)
			os.Exit(1)
		}
		fmt.Printf("%s = %s (saved to %s)\n", key, val, res.GlobalPath)
	default:
		fmt.Fprintf(os.Stderr, "Usage: charm-ide config [show|path|init|reset|get <key>|set <key> <value>]\n")
		os.Exit(1)
	}
}

func printCLIHelp() {
	fmt.Printf(`CharmIDE (%s) — Terminal IDE

Usage:
  charm-ide [path]                Open directory or file
  charm-ide stdlib                Browse Go standard library (GOROOT/src)
  charm-ide config [subcmd]       Manage settings (%s)
    show | path | init | reset    Inspect or reset config.json
    get <key> | set <key> <val>   Read or update a setting
  charm-ide doctor [flags]        Check installed toolchains & debuggers
    --json | --plain | --strict   Output format & exit mode
  charm-ide version               Show platform & Go version
`, platform.HostSummary(), config.GlobalPath())
}

// splitTermTokens splits a raw PTY read chunk into atomic ANSI escape sequences, bracketed paste tokens, or individual UTF-8 runes.
func splitTermTokens(s string) []string {
	tokens, rem := splitTermStream(s, true)
	if rem != "" {
		tokens = append(tokens, rem)
	}
	return tokens
}

// splitTermStream parses s into complete terminal tokens and returns any trailing incomplete CSI or bracketed-paste sequence in remainder when flush==false.
func splitTermStream(s string, flush bool) (tokens []string, remainder string) {
	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			// Check for bracketed paste start: \x1b[200~ ... \x1b[201~
			if strings.HasPrefix(s[i:], "\x1b[200~") {
				endIdx := strings.Index(s[i+6:], "\x1b[201~")
				if endIdx < 0 {
					if !flush && len(s)-i < 65536 {
						return tokens, s[i:]
					}
					// Flush unclosed paste as a single bracketed paste token
					tokens = append(tokens, s[i:]+"\x1b[201~")
					return tokens, ""
				}
				totalLen := 6 + endIdx + 6
				tokens = append(tokens, s[i:i+totalLen])
				i += totalLen
				continue
			}
			if i+1 >= len(s) {
				// Bare ESC at end of chunk is emitted immediately so Esc key feels instantaneous
				tokens = append(tokens, "\x1b")
				i++
				continue
			}
			if s[i+1] == '[' {
				j := i + 2
				complete := false
				for j < len(s) {
					b := s[j]
					j++
					if b >= 0x40 && b <= 0x7e {
						complete = true
						break
					}
				}
				if !complete && !flush && len(s)-i < 64 {
					return tokens, s[i:]
				}
				tokens = append(tokens, s[i:j])
				i = j
				continue
			}
			if s[i+1] == 'O' {
				if i+2 >= len(s) && !flush {
					return tokens, s[i:]
				}
				if i+2 < len(s) {
					tokens = append(tokens, s[i:i+3])
					i += 3
					continue
				}
			}
			tokens = append(tokens, "\x1b")
			i++
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		if size <= 0 {
			size = 1
		}
		tokens = append(tokens, s[i:i+size])
		i += size
	}
	return tokens, ""
}

func parseSGRMouse(seq string) (kind string, col, row int, shift bool, ok bool) {
	if !strings.HasPrefix(seq, "\x1b[<") {
		return "", 0, 0, false, false
	}
	body := seq[3:]
	endIdx := strings.IndexAny(body, "Mm")
	if endIdx < 0 {
		return "", 0, 0, false, false
	}
	pressed := body[endIdx] == 'M'
	parts := strings.Split(body[:endIdx], ";")
	if len(parts) != 3 {
		return "", 0, 0, false, false
	}
	btn, err1 := strconv.Atoi(parts[0])
	c, err2 := strconv.Atoi(parts[1])
	r, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil {
		return "", 0, 0, false, false
	}
	shift = (btn & 4) != 0
	if (btn & 64) != 0 {
		if (btn & 1) == 0 {
			return "wheel-up", c - 1, r - 1, shift, true
		}
		return "wheel-down", c - 1, r - 1, shift, true
	}
	// Left-button drag motion (bit 32 = motion flag, bits 0..1 = 0 for left button)
	if pressed && (btn&32) != 0 && (btn&3) == 0 {
		return "drag", c - 1, r - 1, shift, true
	}
	// Left-button press
	if pressed && (btn&32) == 0 && (btn&3) == 0 {
		return "click", c - 1, r - 1, shift, true
	}
	// Left-button release
	if !pressed && (btn&3) == 0 {
		return "release", c - 1, r - 1, shift, true
	}
	return "", 0, 0, false, false
}
