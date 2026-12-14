//go:build !windows

package main

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"charm-ide/internal/fs"
	"charm-ide/internal/tui"
)

// testSession runs a session of a small project in this process, on a socket of its own.
func testSession(t testing.TB) (s *session, sock string, root string) {
	t.Helper()
	root = t.TempDir()
	t.Setenv("CHARM_IDE_HISTORY_DIR", filepath.Join(t.TempDir(), "hist"))
	t.Setenv("CHARM_IDE_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	dir, err := os.MkdirTemp("", "cs") // a short path: that of a socket may not be long
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	t.Setenv(sessionDirEnv, dir)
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
	}
	s.app = tui.NewProjectApp(fs.NewOSFS(), 100, 30, tui.OutputCallbacks{
		Write:  s.write,
		Detach: func() bool { return s.release("[detached]") },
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

// testClient is a client of a session: what it was sent to draw is kept as text.
type testClient struct {
	t    testing.TB
	conn net.Conn
	seen strings.Builder
	exit *string
}

func attachTest(t testing.TB, sock string, cols, rows int, open string) *testClient {
	t.Helper()
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	hello, _ := json.Marshal(sessionHello{Cols: cols, Rows: rows, Open: open})
	if err := writeFrame(conn, frameHello, hello); err != nil {
		t.Fatal(err)
	}
	return &testClient{t: t, conn: conn}
}

// until reads what the session sends until the text that was drawn has something in it, or
// the session lets the client go.
func (c *testClient) until(what string) {
	c.t.Helper()
	_ = c.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for !strings.Contains(tui.StripANSI(c.seen.String()), what) {
		kind, payload, err := readFrame(c.conn)
		if err != nil {
			c.t.Fatalf("%q was not drawn: %v\n%s", what, err, tui.StripANSI(c.seen.String()))
		}
		switch kind {
		case frameOutput:
			c.seen.Write(payload)
		case frameExit:
			why := string(payload)
			c.exit = &why
			if strings.Contains(why, what) {
				return
			}
			c.t.Fatalf("let go with %q before %q was drawn", why, what)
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
	second.until("Attached to the session")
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
	c := attachTest(b, sock, 120, 36, "")
	c.until("two")
	c.keys("i")
	time.Sleep(300 * time.Millisecond)
	_ = c.conn.SetReadDeadline(time.Time{})
	drain := func() { // what is still coming of what was drawn before
		for {
			_ = c.conn.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
			if _, _, err := readFrame(c.conn); err != nil {
				_ = c.conn.SetReadDeadline(time.Time{})
				return
			}
		}
	}
	drain()
	const keys = 400
	through := make([]time.Duration, 0, keys)
	for i := range keys {
		key := []byte{byte('a' + i%26)}
		if i%60 == 59 {
			key = []byte{'\r'}
		}
		start := time.Now()
		_ = writeFrame(c.conn, frameInput, key)
		if _, _, err := readFrame(c.conn); err != nil {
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
