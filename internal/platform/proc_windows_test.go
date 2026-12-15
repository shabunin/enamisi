package platform

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// helper has the program of the tests do something else: what it names.
const helper = "ENAMISI_PLATFORM_HELPER"

func TestMain(m *testing.M) {
	switch os.Getenv(helper) {
	case "":
		os.Exit(m.Run())
	case "say":
		fmt.Println("said")
	case "shell":
		fmt.Println(UserShell())
	case "wait":
		time.Sleep(time.Minute)
	case "family": // a program that has started another one, which has started another one
		os.Setenv(helper, "parent")
		cmd := exec.Command(os.Args[0])
		cmd.Stdout = os.Stdout
		_ = cmd.Start()
		_ = cmd.Wait()
	case "parent":
		os.Setenv(helper, "wait")
		cmd := exec.Command(os.Args[0])
		_ = cmd.Start()
		fmt.Println(os.Getppid(), os.Getpid(), cmd.Process.Pid)
		_ = cmd.Wait()
	}
}

// as returns the command that runs the program of the tests as a helper.
func as(ctx context.Context, what string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, os.Args[0])
	cmd.Env = append(os.Environ(), helper+"="+what)
	return cmd
}

func gone(pid int) bool {
	for end := time.Now().Add(5 * time.Second); ProcessAlive(pid); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			return false
		}
	}
	return true
}

// family starts three programs, each started by the one before, and returns their numbers.
func family(t *testing.T, cmd *exec.Cmd) []int {
	t.Helper()
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { KillTree(cmd.Process.Pid) })
	line, err := bufio.NewReader(out).ReadString('\n')
	var pids []int
	for _, w := range strings.Fields(line) {
		pid, _ := strconv.Atoi(w)
		pids = append(pids, pid)
	}
	if err != nil || len(pids) != 3 || pids[0] != cmd.Process.Pid {
		t.Fatalf("%v: %q, want three programs, the first %d", err, line, cmd.Process.Pid)
	}
	for _, pid := range pids {
		if !ProcessAlive(pid) {
			t.Fatalf("%d does not run", pid)
		}
	}
	return pids
}

// Windows ends a program alone. What it has started has to be looked for.
func TestAProgramIsEndedWithAllThatItStarted(t *testing.T) {
	cmd := as(context.Background(), "family")
	pids := family(t, cmd)
	KillTree(pids[0])
	_ = cmd.Wait()
	for _, pid := range pids {
		if !gone(pid) {
			t.Errorf("%d of %v still runs", pid, pids)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd = as(ctx, "family")
	ConfigureProcessGroup(cmd)
	pids = family(t, cmd)
	cancel()
	if err := cmd.Wait(); !errors.Is(err, context.Canceled) && err == nil {
		t.Errorf("a command that was cancelled ended with %v", err)
	}
	for _, pid := range pids {
		if !gone(pid) {
			t.Errorf("%d of %v still runs after the command was cancelled", pid, pids)
		}
	}
}

func TestStartHeld(t *testing.T) {
	cmd := as(context.Background(), "say")
	StartHeld(cmd)
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		t.Fatal(err)
	}
	said := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(out)
		said <- strings.TrimSpace(string(b))
	}()
	select {
	case s := <-said:
		t.Errorf("it did not wait, and said %q", s)
	case <-time.After(300 * time.Millisecond):
	}
	if err := LetGo(cmd.Process.Pid); err != nil {
		t.Fatal(err)
	}
	if s := <-said; s != "said" {
		t.Errorf("it said %q", s)
	}
	if err := cmd.Wait(); err != nil {
		t.Error(err)
	}
}

// Each shell gets the script as its user wrote it, with the quotes that are in it.
func TestShellsRunScripts(t *testing.T) {
	for _, c := range []struct{ shell, script, want string }{
		{"cmd", `echo "a  b" 100% & exit 3`, `"a  b" 100%`},
		{"cmd", `"` + os.Getenv("SystemRoot") + `\System32\cmd.exe" /c "echo c d" & exit 3`, `c d`},
		{"powershell", `Write-Output "a  b" 'c "d"'; exit 3`, "a  b\nc \"d\""},
		{"bash", `echo "a  b" 'c "d"' $((6*7)); exit 3`, `a  b c "d" 42`},
	} {
		shell, err := exec.LookPath(c.shell)
		if c.shell == "bash" {
			shell = gitBash()
		}
		if err != nil && shell == "" {
			continue
		}
		cmd := Command(context.Background(), ShellArgv(shell, c.script))
		HideConsole(cmd)
		out, err := cmd.Output()
		got := strings.TrimSpace(strings.ReplaceAll(string(out), "\r\n", "\n"))
		var exit *exec.ExitError
		if got != c.want || !errors.As(err, &exit) || exit.ExitCode() != 3 {
			t.Errorf("%s, %s:\n%v, %q, want exit status 3 and %q", shell, c.script, err, got, c.want)
		}
	}
}

// gitBash is the shell of Git for Windows, or "". The bash of the system is that of a Linux, if there
// is one.
func gitBash() string {
	git, err := exec.LookPath("git")
	if err != nil {
		return ""
	}
	out, err := exec.Command(git, "--exec-path").Output()
	if err != nil {
		return ""
	}
	root, _, _ := strings.Cut(strings.TrimSpace(string(out)), "/mingw64/")
	path := root + `/usr/bin/bash.exe`
	if _, err := os.Stat(path); err != nil {
		return ""
	}
	return path
}

// The shell is the one that the editor was started from.
func TestUserShell(t *testing.T) {
	t.Setenv(helper, "shell")
	for shell, script := range map[string]string{
		"cmd":        `"` + os.Args[0] + `"`,
		"powershell": `& "` + os.Args[0] + `"`,
	} {
		path, err := exec.LookPath(shell)
		if err != nil {
			continue
		}
		out, err := Command(context.Background(), ShellArgv(path, script)).Output()
		if got := strings.TrimSpace(string(out)); err != nil || programName(got) != shell {
			t.Errorf("%v: from %s it is %q", err, path, got)
		}
	}
}

func TestExitText(t *testing.T) {
	for code, want := range map[uint32]string{
		0:          "exit status 0",
		3:          "exit status 3",
		0xffffffff: "exit status -1",
		0xc0000005: "access violation (0xc0000005)",
		0xc0001234: "exit status 0xc0001234",
	} {
		if got := ExitText(int(code)); got != want {
			t.Errorf("%#x: %q, want %q", code, got, want)
		}
	}
}

func TestProcessName(t *testing.T) {
	if got := ProcessName(os.Getpid()); !strings.EqualFold(got, programName(os.Args[0])) {
		t.Errorf("it is %q, want %q", got, programName(os.Args[0]))
	}
	if got := ProcessName(-1); got != "" {
		t.Errorf("no program is called %q", got)
	}
}
