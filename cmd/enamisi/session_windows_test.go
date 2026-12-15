package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shabunin/enamisi/internal/platform"
)

// dialArg has the program of the tests dial a socket, and tell what came of it.
const dialArg = "__dial"

func dialTest(sock string) {
	conn, err := net.Dial("unix", sock)
	if err != nil {
		fmt.Print(err)
		return
	}
	_ = conn.Close()
	fmt.Print("let in")
}

func icacls(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("icacls", args...).CombinedOutput(); err != nil {
		t.Fatalf("icacls %v: %v\n%s", args, err, out)
	}
}

// The folder of the sockets is of the user alone, whatever the folder that it is in allows.
func TestSessionFolderIsPrivate(t *testing.T) {
	const everybody = "*S-1-1-0"
	open := t.TempDir()
	icacls(t, open, "/grant", everybody+":(OI)(CI)F")
	dir := filepath.Join(open, "s")
	t.Setenv(sessionDirEnv, dir)
	got, err := sessionDir()
	if err != nil || !strings.EqualFold(got, dir) {
		t.Fatalf("sessionDir() = %q, %v", got, err)
	}
	if got, err := sessionDir(); err != nil { // one that is there already
		t.Fatalf("sessionDir() = %q, %v", got, err)
	}
	sock := filepath.Join(dir, "a.sock")
	ln, err := listenAlone(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if err := ownedAlone(sock); err == nil || !strings.Contains(err.Error(), "not a folder") {
		t.Errorf("a socket is taken for a folder: %v", err)
	}

	icacls(t, dir, "/grant", everybody+":(RX)")
	if _, err := sessionDir(); err == nil {
		t.Error("a folder that others can enter is used")
	}
	plain := filepath.Join(open, "plain") // which has its permissions from the folder above
	if err := os.Mkdir(plain, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(sessionDirEnv, plain)
	if _, err := sessionDir(); err == nil {
		t.Error("a folder that another user could have made is used")
	}
}

// What has fewer rights than the session cannot type into it, though it is run by the same user. The tests
// have not the rights of an administrator: here it is a program with fewer rights still, as a browser runs
// the pages with.
func TestProgramsWithFewerRightsAreKeptOut(t *testing.T) {
	_, sock, _ := testSession(t)
	exe, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	low := filepath.Join(t.TempDir(), "low.exe")
	if err := os.WriteFile(low, exe, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ level, want string }{{"Medium", "let in"}, {"Low", "forbidden"}} {
		icacls(t, low, "/setintegritylevel", tc.level)
		cmd := exec.Command(low, dialArg, sock)
		cmd.Env = append(os.Environ(), asEditor+"=1")
		if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), tc.want) {
			t.Errorf("a program of the level %s: %s, %v", tc.level, out, err)
		}
	}
}

// TestSessionInATerminal leaves a session and comes back to it, as a person does.
func TestSessionInATerminal(t *testing.T) {
	dir, err := os.MkdirTemp("", "cs") // a short path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv(sessionDirEnv, filepath.Join(dir, "s"))
	root := t.TempDir()
	path := filepath.Join(root, "notes.txt")
	for name, text := range map[string]string{"notes.txt": "one\ntwo\n", "other.txt": "the other file\n", "pyproject.toml": ""} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	running := func() []sessionInfo {
		t.Helper()
		list, err := sessions()
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	t.Cleanup(func() { // in case that it has not ended by itself
		list, _ := sessions()
		for _, s := range list {
			platform.KillTree(s.PID)
		}
	})
	left := func(e editor) {
		t.Helper()
		select {
		case <-e.Done():
		case <-time.After(10 * time.Second):
			t.Fatalf("the terminal is not given back:\n%s", e.screen())
		}
	}

	e := runEditor(t, "-s", path)
	e.until("two")
	e.keys("onot saved\x1b")
	e.until("not saved")
	list := running()
	if len(list) != 1 || !list[0].Attached || !strings.EqualFold(list[0].Root, root) {
		t.Fatalf("the sessions: %+v", list)
	}
	e.keys(":detach\r")
	left(e)
	if !strings.Contains(e.screen(), "[detached: enamisi attach "+list[0].Name) || e.ExitText() != "exit status 0" || e.State().AltScreen {
		t.Fatalf("it ended with %s and left:\n%s", e.ExitText(), e.screen())
	}

	// The list of them is for a person, and so are the ways to name one.
	e = runEditor(t, "sessions")
	left(e)
	if got := e.screen(); !strings.Contains(got, "detached") || !strings.Contains(got, fmt.Sprint("pid ", list[0].PID)) {
		t.Fatalf("enamisi sessions:\n%s", got)
	}
	e = runEditor(t, "attach", strings.ToUpper(filepath.ToSlash(root)))
	e.until("not saved")
	e.Resize(70, 20)
	for end := time.Now().Add(5 * time.Second); len(strings.Split(strings.TrimRight(e.screen(), "\n "), "\n")) != 20; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("the screen of 70x20 is not drawn:\n%s", e.screen())
		}
	}

	// Its terminals run on while there is none to show them, also when the window is just closed.
	e.keys(":!ping -n 3 127.0.0.1 >nul & echo it has ended\r")
	e.Close()
	left(e)
	for end := time.Now().Add(5 * time.Second); running()[0].Attached; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("a terminal that is closed is still attached")
		}
	}
	time.Sleep(2500 * time.Millisecond)
	e = runEditor(t, "-s", filepath.Join(root, "other.txt"))
	e.until("the other file")
	e.until("it has ended")
	if now := running(); len(now) != 1 || now[0].PID != list[0].PID {
		t.Fatalf("the sessions: %+v", now)
	}

	e.keys("\x1b", ":e notes.txt\r")
	e.until("not saved")
	e.keys(":w\r")
	e.file(path, "one\nnot saved\ntwo\n")
	e.keys(":qa\r")
	left(e)
	for end := time.Now().Add(5 * time.Second); platform.ProcessAlive(list[0].PID); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the session has not ended")
		}
	}
	if rest, _ := os.ReadDir(filepath.Join(dir, "s")); len(rest) != 0 {
		t.Errorf("a session leaves %v", rest)
	}
}
