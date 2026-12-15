//go:build !windows

package main

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/tui"
)

// testSession runs a session of a small project in this process, on a socket of its own.
func testSession(t testing.TB) (s *session, sock string, root string) {
	t.Helper()
	root = t.TempDir()
	t.Setenv("ENAMISI_HISTORY_DIR", filepath.Join(t.TempDir(), "hist"))
	t.Setenv("ENAMISI_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	dir := os.Getenv(sessionDirEnv) // that of a session made before, in this test
	if dir == "" {
		var err error
		if dir, err = os.MkdirTemp("", "cs"); err != nil { // a short path: that of a socket may not be long
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(dir) })
		t.Setenv(sessionDirEnv, dir)
	}
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sock = sessionSocket(dir, root)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	s = &session{
		info:  sessionInfo{Name: sessionName(root), Root: root, PID: os.Getpid(), Since: time.Now()},
		input: make(chan []byte, 64),
		ready: make(chan struct{}),
		sock:  sock,
	}
	s.app = tui.NewProjectApp(fs.NewOSFS(), 100, 30, tui.OutputCallbacks{
		Write:    s.write,
		Detach:   func() bool { return s.release("[detached]") },
		Sessions: s.entries,
		SwitchSession: func(to string, failed func(why string)) {
			s.switchTo(to, 100, 30, failed)
		},
	}, root, filepath.Join(root, "notes.txt"))
	close(s.ready)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(conn)
		}
	}()
	done := make(chan struct{})
	go func() {
		runLoop(s.app, s.input)
		close(done)
	}()
	t.Cleanup(func() {
		ln.Close()
		s.release("")
		s.app.PostAsync(func() { s.app.InIDE = false })
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		s.app.CloseTerminals()
	})
	return s, sock, root
}

// testClient is a client of a session. It reads all that it is sent, as a terminal does:
// what it was sent to draw is kept as text.
type testClient struct {
	t    testing.TB
	conn net.Conn

	mu   sync.Mutex
	seen strings.Builder
	exit *string // why the session let it go
	next string  // the socket of the session that it was sent on to
	err  error
}

const sentOn = "<sent on to another session>"

func attachTest(t testing.TB, sock string, cols, rows int, open string) *testClient {
	t.Helper()
	return attachFrom(t, sock, cols, rows, open, "")
}

func attachFrom(t testing.TB, sock string, cols, rows int, open, from string) *testClient {
	t.Helper()
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	hello, _ := json.Marshal(sessionHello{Cols: cols, Rows: rows, Open: open, From: from})
	if err := writeFrame(conn, frameHello, hello); err != nil {
		t.Fatal(err)
	}
	c := &testClient{t: t, conn: conn}
	go func() {
		for {
			kind, payload, err := readFrame(conn)
			c.mu.Lock()
			switch {
			case err != nil:
				c.err = err
			case kind == frameOutput:
				c.seen.Write(payload)
			case kind == frameExit:
				why := string(payload)
				c.exit = &why
			case kind == frameSwitch:
				c.next = string(payload)
			}
			c.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return c
}

// until waits until the text that was drawn has something in it, or with sentOn until the
// session has sent the client on, or until the session has let the client go saying so.
func (c *testClient) until(what string) {
	c.t.Helper()
	for until := time.Now().Add(10 * time.Second); ; time.Sleep(2 * time.Millisecond) {
		c.mu.Lock()
		drawn, exit, next, err := tui.StripANSI(c.seen.String()), c.exit, c.next, c.err
		c.mu.Unlock()
		switch {
		case what == sentOn && next != "":
			return
		case what != sentOn && strings.Contains(drawn, what):
			return
		case exit != nil && strings.Contains(*exit, what):
			return
		case exit != nil:
			c.t.Fatalf("let go with %q before %q", *exit, what)
		case err != nil || time.Now().After(until):
			c.t.Fatalf("%q did not come: %v\n%s", what, err, drawn)
		}
	}
}

func (c *testClient) keys(keys ...string) {
	c.t.Helper()
	for _, k := range keys {
		if err := writeFrame(c.conn, frameInput, []byte(k)); err != nil {
			c.t.Fatal(err)
		}
	}
}

// A session runs on when its client goes, and another client finds it as it was left.
func TestSessionIsDetachedAndAttached(t *testing.T) {
	s, sock, root := testSession(t)

	info, err := askSession(sock)
	if err != nil || info.Root != root || info.Attached || info.PID != os.Getpid() {
		t.Fatalf("what the session tells of itself: %+v, %v", info, err)
	}
	first := attachTest(t, sock, 100, 30, "")
	first.until("two")
	if info, _ := askSession(sock); !info.Attached {
		t.Fatal("a session with a client tells that it has none")
	}
	first.keys("o", "typed", "\x1b")
	first.until("typed")
	first.keys(":", "d", "e", "t", "a", "c", "h", "\r")
	first.until("[detached]")
	if info, _ := askSession(sock); info.Attached {
		t.Fatal(":detach left the client attached")
	}

	// Another terminal, of another size: the whole screen is drawn for it, with what was typed.
	second := attachTest(t, sock, 80, 24, "")
	second.until("typed")
	waitStatus(t, s, "Attached to the session")
	if cols := s.app.Cols; cols != 80 {
		t.Fatalf("the editor is %d wide for a terminal of 80", cols)
	}
	if err := writeFrame(second.conn, frameResize, []byte(`{"cols":90,"rows":20}`)); err != nil {
		t.Fatal(err)
	}
	second.keys("o", "more", "\x1b")
	second.until("more")
	if cols := s.app.Cols; cols != 90 {
		t.Fatalf("the editor is %d wide after its terminal was made 90 wide", cols)
	}

	// A terminal that is closed: the session runs on, and what was not saved is kept.
	second.conn.Close()
	for until := time.Now().Add(5 * time.Second); s.attached() && time.Now().Before(until); {
		time.Sleep(5 * time.Millisecond)
	}
	if s.attached() {
		t.Fatal("the client of a closed terminal is still attached")
	}

	// A client that comes while another is there takes the session, and may name a file to open.
	third := attachTest(t, sock, 100, 30, "")
	third.until("more")
	if err := os.WriteFile(filepath.Join(root, "other.txt"), []byte("the other file\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fourth := attachTest(t, sock, 100, 30, filepath.Join(root, "other.txt"))
	third.until("attached from another terminal")
	fourth.until("the other file")
	fourth.keys(":", "q", "a", "!", "\r")
	fourth.until("") // nothing more is needed of it
}

// waitStatus waits until the status line of a session's editor tells something. What is
// drawn tells it only in part: of a line that changes, the cells that differ are sent.
func waitStatus(t testing.TB, s *session, what string) {
	t.Helper()
	got := ""
	for until := time.Now().Add(10 * time.Second); time.Now().Before(until); time.Sleep(5 * time.Millisecond) {
		said := make(chan string, 1)
		s.app.PostAsync(func() { said <- s.app.StatusMsg })
		if got = <-said; strings.Contains(got, what) {
			return
		}
	}
	t.Fatalf("the status line does not tell %q: %q", what, got)
}

// A session sends its terminal on to another, by its name, and back to the one it came from.
func TestTerminalGoesFromSessionToSession(t *testing.T) {
	one, sockOne, _ := testSession(t)
	two, sockTwo, rootTwo := testSession(t)
	typed := func(c *testClient, command string) {
		c.keys(":")
		for _, r := range command {
			c.keys(string(r))
		}
		c.keys("\r")
	}
	entries := func(s *session) string {
		var out []string
		for _, e := range s.entries() {
			mark := ""
			if e.Current {
				mark += "*"
			}
			if e.Last {
				mark += "<"
			}
			if e.Attached {
				mark += "+"
			}
			out = append(out, e.Name+mark)
		}
		sort.Strings(out)
		return strings.Join(out, " ")
	}

	c := attachTest(t, sockOne, 100, 30, "")
	c.until("two")
	if got, want := entries(one), one.info.Name+"*+ "+two.info.Name; got != want && got != two.info.Name+" "+one.info.Name+"*+" {
		t.Fatalf("the sessions as the first sees them: %s", got)
	}
	typed(c, "session nowhere")
	waitStatus(t, one, "Not switched: no session or folder is named nowhere")
	typed(c, "session "+one.info.Name)
	waitStatus(t, one, "Not switched: this is the session")
	typed(c, "sessions")
	waitStatus(t, one, "Sessions: the one you leave runs on")
	c.keys("\x1b")

	// By the folder of its project: the client is told the socket, and goes there.
	typed(c, "session "+rootTwo)
	c.until(sentOn)
	if c.next != sockTwo || one.attached() {
		t.Fatalf("sent on to %q, wanted %q; still attached to the first: %v", c.next, sockTwo, one.attached())
	}
	c2 := attachFrom(t, c.next, 100, 30, "", sockOne)
	c2.until("two")
	for until := time.Now().Add(5 * time.Second); !two.attached() && time.Now().Before(until); {
		time.Sleep(5 * time.Millisecond)
	}
	if got := entries(two); !strings.Contains(got, one.info.Name+"<") || !strings.Contains(got, two.info.Name+"*+") {
		t.Fatalf("the sessions as the second sees them: %s", got)
	}
	// And back to where it came from.
	typed(c2, "session -")
	c2.until(sentOn)
	if c2.next != sockOne {
		t.Fatalf("- sent the terminal to %q, wanted %q", c2.next, sockOne)
	}
}

func TestSessionOfAFolderIsFound(t *testing.T) {
	a := sessionInfo{Name: "app", Root: "/home/u/work/app"}
	b := sessionInfo{Name: "lib", Root: "/home/u/work/app/vendor/lib"}
	c := sessionInfo{Name: "app", Root: "/srv/app"}
	for _, tc := range []struct {
		list     []sessionInfo
		arg, cwd string
		want     string
	}{
		{[]sessionInfo{a, b, c}, "", "/home/u/work/app/cmd", a.Root},
		{[]sessionInfo{a, b, c}, "", "/home/u/work/app/vendor/lib/x", b.Root},
		{[]sessionInfo{a, b, c}, "lib", "/", b.Root},
		{[]sessionInfo{a, b, c}, "app", "/", ""}, // two of that name
		{[]sessionInfo{a, b, c}, "", "/etc", ""},
		{[]sessionInfo{b}, "", "/etc", b.Root}, // the only one
		{nil, "", "/etc", ""},
		{[]sessionInfo{a}, "nope", "/", ""},
	} {
		got, err := pickSession(tc.list, tc.arg, tc.cwd)
		if got.Root != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("pickSession(%d sessions, %q, in %s) = %q, %v; wanted %q", len(tc.list), tc.arg, tc.cwd, got.Root, err, tc.want)
		}
	}
	if x, y := sessionSocket("/d", "/a/app"), sessionSocket("/d", "/b/app"); x == y || !strings.HasPrefix(filepath.Base(x), "app-") {
		t.Errorf("the sockets of two projects of one name: %s, %s", x, y)
	}
	// A name of letters of two bytes each is cut between letters, not inside one.
	if name := sessionName("/p/" + strings.Repeat("ж", 30)); len(name) != 40 || !utf8.ValidString(name) {
		t.Errorf("sessionName of a long folder = %q (%d bytes)", name, len(name))
	}
	// A deep folder of sockets: the path still fits in sun_path, and still tells projects apart.
	deep := "/" + strings.Repeat("d", 70)
	x, y := sessionSocket(deep, "/a/"+strings.Repeat("п", 40)), sessionSocket(deep, "/b/"+strings.Repeat("п", 40))
	if len(x) > maxSocketPath || x == y || !utf8.ValidString(x) || !strings.HasPrefix(filepath.Base(x), "п") {
		t.Errorf("sockets in a deep folder: %s (%d bytes), %s", x, len(x), y)
	}
	deeper := "/" + strings.Repeat("d", 95)
	if z := sessionSocket(deeper, "/a/app"); filepath.Dir(z) != deeper || !strings.HasSuffix(z, ".sock") || strings.Contains(filepath.Base(z), "app") {
		t.Errorf("socket in a folder with no room for the name: %s", z)
	}
}

// The folder of the sockets is of the user alone.
func TestSessionFolderIsPrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "s")
	t.Setenv(sessionDirEnv, dir)
	got, err := sessionDir()
	if err != nil || got != dir {
		t.Fatalf("sessionDir() = %q, %v", got, err)
	}
	if info, _ := os.Stat(dir); info.Mode().Perm() != 0o700 {
		t.Fatalf("the folder is made with %o", info.Mode().Perm())
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := sessionDir(); err == nil {
		t.Fatal("a folder that others can enter is used")
	}
}

// BenchmarkSessionKey measures a key from a client to the text that the session sends back,
// and the same key given to the editor in its own process.
func BenchmarkSessionKey(b *testing.B) {
	s, sock, _ := testSession(b)
	conn, err := net.Dial("unix", sock)
	if err != nil {
		b.Fatal(err)
	}
	defer conn.Close()
	hello, _ := json.Marshal(sessionHello{Cols: 120, Rows: 36})
	_ = writeFrame(conn, frameHello, hello)
	drain := func() { // what is still coming of what was drawn before
		for {
			_ = conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
			if _, _, err := readFrame(conn); err != nil {
				_ = conn.SetReadDeadline(time.Time{})
				return
			}
		}
	}
	drain()
	_ = writeFrame(conn, frameInput, []byte("i"))
	drain()
	const keys = 400
	through := make([]time.Duration, 0, keys)
	for i := range keys {
		key := []byte{byte('a' + i%26)}
		if i%60 == 59 {
			key = []byte{'\r'}
		}
		start := time.Now()
		_ = writeFrame(conn, frameInput, key)
		if _, _, err := readFrame(conn); err != nil {
			b.Fatal(err)
		}
		through = append(through, time.Since(start))
		time.Sleep(2 * time.Millisecond) // as keys come, not as fast as they can be sent
		if i%100 == 99 {
			drain()
		}
	}
	// The same in the process of the editor, with nobody to send the frame to.
	drain()
	s.release("")
	direct := make([]time.Duration, 0, keys)
	for i := range keys {
		key := string(rune('a' + i%26))
		if i%60 == 59 {
			key = "\r"
		}
		done := make(chan time.Duration, 1)
		s.app.PostAsync(func() {
			start := time.Now()
			s.app.HandleKey(key)
			done <- time.Since(start)
		})
		direct = append(direct, <-done)
		time.Sleep(2 * time.Millisecond)
	}
	p := func(d []time.Duration, q float64) float64 {
		sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
		return float64(d[int(float64(len(d)-1)*q)].Microseconds())
	}
	b.ReportMetric(p(through, 0.5), "session-p50-µs")
	b.ReportMetric(p(through, 0.99), "session-p99-µs")
	b.ReportMetric(p(direct, 0.5), "direct-p50-µs")
	b.ReportMetric(p(direct, 0.99), "direct-p99-µs")
	b.ReportMetric(0, "ns/op")
}

func TestConcurrentClientAttachDetachesPrevious(t *testing.T) {
	s, sock, _ := testSession(t)
	const n = 8
	clients := make([]*testClient, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			clients[i] = attachTest(t, sock, 80, 24, "")
		}()
	}
	close(start)
	wg.Wait()

	// Exactly one client may stay attached; every superseded client must receive frameExit.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		exited := 0
		for _, c := range clients {
			c.mu.Lock()
			if c.exit != nil || c.err != nil {
				exited++
			}
			c.mu.Unlock()
		}
		if exited == n-1 && s.attached() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	exited := 0
	for _, c := range clients {
		c.mu.Lock()
		if c.exit != nil || c.err != nil {
			exited++
		}
		c.mu.Unlock()
	}
	t.Fatalf("expected %d detached clients and 1 attached, got %d detached (attached=%v)", n-1, exited, s.attached())
}
