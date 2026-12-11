package shell

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"charm-ide/internal/fs"
	"charm-ide/internal/platform"
)

// DefaultCommandTimeout caps runaway non-interactive shell commands while still allowing
// cold Go stdlib builds and package installs inside emulated ARM64 VMs to finish cleanly.
const DefaultCommandTimeout = 10 * time.Minute

// ExecResult captures the outcome of running a shell command.
type ExecResult struct {
	Output         string
	ClearScreen    bool
	LaunchCharmIDE bool
	LaunchTarget   string
	FontAction     string // "set", "inc", "dec", "reset", "show"
	FontSize       int
	Cancelled      bool
	TimedOut       bool
	ExitErr        error
}

// Session tracks the embedded interactive OS shell inside CharmIDE.
type Session struct {
	FS      fs.FileSystem
	Cwd     string
	History []string
	Env     map[string]string
}

// NewSession creates a real OS shell session rooted at startDir.
func NewSession(fsys fs.FileSystem, startDir string) *Session {
	if startDir == "" {
		if wd, err := os.Getwd(); err == nil {
			startDir = wd
		} else {
			startDir = "/workspace"
		}
	}
	if !fsys.Exists(startDir) {
		startDir = "/"
	}
	return &Session{
		FS:  fsys,
		Cwd: startDir,
		Env: map[string]string{
			"TERM": "xterm-256color",
		},
	}
}

// Prompt renders a crisp ANSI shell prompt showing the current directory.
func (s *Session) Prompt() string {
	return fmt.Sprintf("\x1b[1;38;5;81mcharm\x1b[0m:\x1b[1;38;5;141m%s\x1b[0m$ ", s.Cwd)
}

// ExecuteBuiltin handles fast in-process shell built-ins (cd, clear, font, help) synchronously.
// Returns (result, true) if handled, or (zero, false) if the command should run via the OS shell.
func (s *Session) ExecuteBuiltin(raw string) (ExecResult, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ExecResult{}, true
	}
	s.History = append(s.History, trimmed)
	args := strings.Fields(trimmed)
	cmd := args[0]
	rest := args[1:]

	switch cmd {
	case "clear":
		return ExecResult{ClearScreen: true}, true
	case "help":
		return ExecResult{Output: fmt.Sprintf(helpText, platform.ShellName(), platform.HostSummary())}, true
	case "cd":
		target := "/workspace"
		if len(rest) > 0 {
			target = rest[0]
		}
		if target == "~" {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				target = home
			}
		} else if strings.HasPrefix(target, "~/") {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				target = filepath.Join(home, target[2:])
			}
		}
		if !filepath.IsAbs(target) {
			target = filepath.Clean(filepath.Join(s.Cwd, target))
		}
		info, err := os.Stat(target)
		if err != nil || !info.IsDir() {
			return ExecResult{Output: fmt.Sprintf("cd: %s: No such directory\n", target)}, true
		}
		s.Cwd = target
		return ExecResult{}, true
	case "font":
		if len(rest) == 0 {
			return ExecResult{FontAction: "show"}, true
		}
		switch rest[0] {
		case "+", "inc", "up":
			return ExecResult{FontAction: "inc"}, true
		case "-", "dec", "down":
			return ExecResult{FontAction: "dec"}, true
		case "reset", "default":
			return ExecResult{FontAction: "reset"}, true
		default:
			if sz, err := strconv.Atoi(rest[0]); err == nil && sz >= 9 && sz <= 32 {
				return ExecResult{FontAction: "set", FontSize: sz}, true
			}
			return ExecResult{Output: "Usage: font <9-32> | + | - | reset\n"}, true
		}
	}
	return ExecResult{}, false
}

// Execute runs a real OS command via /bin/sh -c in s.Cwd synchronously (with built-in cd, clear, font, help).
func (s *Session) Execute(raw string) ExecResult {
	if res, handled := s.ExecuteBuiltin(raw); handled {
		return res
	}
	ctx, cancel := context.WithTimeout(context.Background(), DefaultCommandTimeout)
	defer cancel()
	return s.ExecuteExternalStream(ctx, s.Cwd, strings.TrimSpace(raw), nil)
}

// ExecuteExternalStream runs an external OS command in cwd, streaming combined stdout/stderr
// line-by-line to onLine (if non-nil) and returning the final ExecResult.
// Safe to invoke from a background goroutine because it does not mutate Session fields.
func (s *Session) ExecuteExternalStream(ctx context.Context, cwd, trimmed string, onLine func(string)) ExecResult {
	if trimmed == "" {
		return ExecResult{}
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultCommandTimeout)
		defer cancel()
	}

	execCmd, coldNotice := maybeInjectColdGoVerbose(trimmed, resolveGoCacheDir())
	if coldNotice != "" && onLine != nil {
		onLine(coldNotice)
	}

	c := platform.ShellCommand(ctx, execCmd)
	c.Dir = cwd
	c.Env = os.Environ()
	platform.ConfigureProcessGroup(c)

	pr, pw := io.Pipe()
	c.Stdout = pw
	c.Stderr = pw

	var outBuilder strings.Builder
	scanDone := make(chan struct{})
	go func() {
		defer close(scanDone)
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 0, 16*1024), 1024*1024)
		for sc.Scan() {
			line := strings.TrimRight(sc.Text(), "\r")
			outBuilder.WriteString(line)
			outBuilder.WriteByte('\n')
			if onLine != nil {
				onLine(line)
			}
		}
	}()

	startErr := c.Start()
	if startErr != nil {
		_ = pw.Close()
		<-scanDone
		_ = pr.Close()
		msg := startErr.Error()
		if onLine != nil {
			onLine(msg)
		}
		return ExecResult{Output: msg + "\n", ExitErr: startErr}
	}

	waitErr := c.Wait()
	_ = pw.Close()
	<-scanDone
	_ = pr.Close()

	out := outBuilder.String()
	res := ExecResult{Output: out, ExitErr: waitErr}
	if ctx.Err() == context.Canceled {
		res.Cancelled = true
		notice := "^C [cancelled]"
		res.Output += notice + "\n"
		if onLine != nil {
			onLine(notice)
		}
	} else if ctx.Err() == context.DeadlineExceeded {
		res.TimedOut = true
		notice := "[command timed out after 10m]"
		res.Output += "\n" + notice + "\n"
		if onLine != nil {
			onLine(notice)
		}
	} else if waitErr != nil && out == "" {
		msg := waitErr.Error()
		res.Output = msg + "\n"
		if onLine != nil {
			onLine(msg)
		}
	}
	return res
}

// Complete provides real filesystem path completion for the embedded terminal.
func (s *Session) Complete(line string) (string, []string) {
	if line == "" {
		return line, nil
	}
	lastSpace := strings.LastIndexAny(line, " \t")
	head := ""
	last := line
	if lastSpace >= 0 {
		head = line[:lastSpace+1]
		last = line[lastSpace+1:]
	}
	dir := s.Cwd
	subDir := ""
	prefix := last
	if strings.Contains(last, "/") {
		idx := strings.LastIndex(last, "/")
		subDir = last[:idx+1]
		prefix = last[idx+1:]
		if filepath.IsAbs(subDir) {
			dir = subDir
		} else {
			dir = filepath.Join(s.Cwd, subDir)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return line, nil
	}
	var matches []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, prefix) {
			if e.IsDir() {
				name += "/"
			}
			matches = append(matches, name)
		}
	}
	if len(matches) == 0 {
		return line, nil
	}
	if len(matches) == 1 {
		return head + subDir + matches[0], matches
	}
	lcp := matches[0]
	for _, m := range matches[1:] {
		for !strings.HasPrefix(m, lcp) && len(lcp) > 0 {
			lcp = lcp[:len(lcp)-1]
		}
	}
	if len(lcp) > len(prefix) {
		return head + subDir + lcp, matches
	}
	return line, matches
}

const coldGoCacheThreshold = 30

func resolveGoCacheDir() string {
	if v := strings.TrimSpace(os.Getenv("GOCACHE")); v != "" {
		return v
	}
	if dir, err := os.UserCacheDir(); err == nil && dir != "" {
		return filepath.Join(dir, "go-build")
	}
	return ""
}

func isGoCacheCold(cacheDir string) bool {
	if cacheDir == "" || cacheDir == "off" {
		return false
	}
	count := 0
	stopErr := fmt.Errorf("warm")
	err := filepath.WalkDir(cacheDir, func(_ string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if !d.IsDir() {
			count++
			if count >= coldGoCacheThreshold {
				return stopErr
			}
		}
		return nil
	})
	if err == stopErr {
		return false
	}
	return count < coldGoCacheThreshold
}

// maybeInjectColdGoVerbose inserts -v into simple `go run/build/test` commands when the
// Go build cache is still cold so users see each stdlib package compiling live.
func maybeInjectColdGoVerbose(trimmed, cacheDir string) (string, string) {
	if !isGoCacheCold(cacheDir) {
		return trimmed, ""
	}
	if strings.ContainsAny(trimmed, "|;&><`\n") || strings.Contains(trimmed, "$(") {
		return trimmed, ""
	}
	fields := strings.Fields(trimmed)
	if len(fields) < 2 || fields[0] != "go" {
		return trimmed, ""
	}
	sub := fields[1]
	if sub != "run" && sub != "build" && sub != "test" {
		return trimmed, ""
	}
	for _, f := range fields[2:] {
		if f == "--" {
			break
		}
		if f == "-v" || f == "-json" || f == "-x" || f == "-n" ||
			strings.HasPrefix(f, "-v=") || strings.HasPrefix(f, "-json=") {
			return trimmed, ""
		}
	}
	// Preserve original quoting/spacing after `go <subcmd>` by locating the subcommand token.
	afterGo := strings.TrimLeft(trimmed[len("go"):], " \t")
	rest := afterGo[len(sub):]
	rewritten := "go " + sub + " -v" + rest
	notice := "[go] Warming Go build cache (one-time)..."
	return rewritten, notice
}

const helpText = `CharmIDE Shell (%s · %s):
  make asm | c | py | go        Build & run workspace targets
  go run ./go · go test ./...   Go toolchain
  gcc -O2 -Wall c/main.c        C compiler
  as -g -o a.o asm/fib.s        Assembler & linker
  python3 python/main.py        Python 3
  gdb / lldb / dlv              Debuggers
  charm-ide doctor              Check installed toolchains
  cd · clear · font <9-32|+|-|reset> · Ctrl+C cancel · Esc editor
`
