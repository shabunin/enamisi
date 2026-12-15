package main

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/platform"
	"github.com/shabunin/enamisi/internal/tui"
)

// A session is the editor running with no terminal of its own. It is started in the
// background and listens on a socket. A client, which is this program in a terminal, sends
// it what is typed and the size of the terminal, and writes what it draws. When the client
// goes, by :detach or with its terminal, the session runs on: its files, its shells and its
// debugger stay as they are, and another client finds them so.
//
// The editor draws its screen itself, so the session keeps no copy of a screen as tmux does:
// a client that comes is drawn the whole screen once.
//
// The socket is in a folder that only the user may enter. Who can write to it types into the
// editor, and so into its shells. On Windows an editor with the rights of an administrator has a
// folder of its own: the other programs of the same user have not these rights.

const (
	sessionServerArg = "__session"       // how this program is started as a session
	sessionEnv       = "ENAMISI_SESSION" // the name of the session, in what it runs
	sessionDirEnv    = "ENAMISI_SESSION_DIR"

	// What a client sends, and what a session sends. Each is one letter, the length of what
	// follows in four bytes, and that.
	frameHello  = 'H' // a client is here: its size, and a file to open
	frameInput  = 'I' // what was typed
	frameResize = 'R' // the size of the terminal
	frameQuery  = 'Q' // what session is this?
	frameOutput = 'O' // what to write to the terminal
	frameExit   = 'X' // the client is to go, and why
	frameInfo   = 'N' // the answer to a query
	frameSwitch = 'S' // the client is to go to another session: its socket

	maxFrame         = 64 << 20
	clientWriteWait  = 5 * time.Second  // a client that takes nothing for so long is let go
	sessionStartWait = 20 * time.Second // how long a session may take to answer after it is started
)

type sessionHello struct {
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
	Open string `json:"open,omitempty"`
	From string `json:"from,omitempty"` // the socket of the session that the client comes from
}

// sessionInfo is what a session tells of itself.
type sessionInfo struct {
	Name     string    `json:"name"`
	Root     string    `json:"root"`
	PID      int       `json:"pid"`
	Since    time.Time `json:"since"`
	Attached bool      `json:"attached"`
	Socket   string    `json:"-"`
}

func writeFrame(w io.Writer, kind byte, payload []byte) error {
	head := make([]byte, 5, 5+len(payload))
	head[0] = kind
	binary.BigEndian.PutUint32(head[1:], uint32(len(payload)))
	_, err := w.Write(append(head, payload...)) // one write: frames of two writers do not mix
	return err
}

func readFrame(r io.Reader) (kind byte, payload []byte, err error) {
	var head [5]byte
	if _, err = io.ReadFull(r, head[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(head[1:])
	if n > maxFrame {
		return 0, nil, errors.New("a frame that is too long")
	}
	payload = make([]byte, n)
	_, err = io.ReadFull(r, payload)
	return head[0], payload, err
}

// sessionDir returns the folder of the sockets, which it makes. Only the user may enter it.
func sessionDir() (string, error) {
	dir := os.Getenv(sessionDirEnv)
	if dir == "" {
		if run := os.Getenv("XDG_RUNTIME_DIR"); run != "" {
			dir = filepath.Join(run, "enamisi")
		} else {
			user, err := userNumber()
			if err != nil {
				return "", err
			}
			dir = filepath.Join(os.TempDir(), "enamisi-"+user)
		}
	}
	dir = fs.NewOSFS().ResolvePath(".", dir) // a socket is known by its name: that is always the same
	if err := makeAlone(dir); err != nil {
		return "", err
	}
	if err := ownedAlone(dir); err != nil {
		return "", err
	}
	return dir, nil
}

// sessionName is the name of the session of a project: that of its folder.
func sessionName(root string) string {
	name := strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r <= ' ' || r == 0x7f {
			return '_'
		}
		return r
	}, filepath.Base(root))
	return cutName(name, 40)
}

// cutName shortens a name to at most n bytes, never in the middle of a character.
func cutName(name string, n int) string {
	if len(name) <= n {
		return name
	}
	for n > 0 && !utf8.RuneStart(name[n]) {
		n--
	}
	return name[:n]
}

// maxSocketPath is the longest path a Unix socket may have: sun_path holds 108 bytes on Linux
// and 104 on macOS and the BSDs, its last for the NUL.
const maxSocketPath = 103

// sessionSocket is the socket of the session of a project. Two projects may have folders of
// one name: the whole path tells them apart. Where the folder of the sockets is deep, the name
// is shortened, or left out, so that the path still fits.
func sessionSocket(dir, root string) string {
	h := fnv.New32a()
	h.Write([]byte(root))
	tail := fmt.Sprintf("%08x.sock", h.Sum32())
	name := sessionName(root)
	if room := maxSocketPath - len(filepath.Join(dir, tail)) - 1; len(name) > room {
		name = cutName(name, max(room, 0))
	}
	if name == "" {
		return filepath.Join(dir, tail)
	}
	return filepath.Join(dir, name+"-"+tail)
}

// askSession asks the session of a socket what it is.
func askSession(sock string) (sessionInfo, error) {
	conn, err := net.DialTimeout("unix", sock, time.Second)
	if err != nil {
		return sessionInfo{}, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if err := writeFrame(conn, frameQuery, nil); err != nil {
		return sessionInfo{}, err
	}
	kind, payload, err := readFrame(conn)
	if err != nil || kind != frameInfo {
		return sessionInfo{}, errors.New("no answer")
	}
	var info sessionInfo
	if err := json.Unmarshal(payload, &info); err != nil {
		return sessionInfo{}, err
	}
	info.Socket = sock
	return info, nil
}

// sessions returns the sessions that are running. A socket that nothing listens on is of a
// session that is gone, and is removed.
func sessions() ([]sessionInfo, error) {
	dir, err := sessionDir()
	if err != nil {
		return nil, err
	}
	socks, _ := filepath.Glob(filepath.Join(dir, "*.sock"))
	var out []sessionInfo
	for _, sock := range socks {
		info, err := askSession(sock)
		if err != nil {
			if refused(err) {
				_ = os.Remove(sock)
			}
			continue
		}
		out = append(out, info)
	}
	slices.SortFunc(out, func(a, b sessionInfo) int { return strings.Compare(a.Root, b.Root) })
	return out, nil
}

func listSessionsCLI() int {
	list, err := sessions()
	if err != nil {
		fmt.Fprintln(os.Stderr, "enamisi:", err)
		return 1
	}
	if len(list) == 0 {
		fmt.Println("No session is running. enamisi -s [path] starts one.")
		return 0
	}
	for _, s := range list {
		state := "detached"
		if s.Attached {
			state = "attached"
		}
		fmt.Printf("%-24s %-8s  pid %-7d  since %s  %s\n", s.Name, state, s.PID, s.Since.Format("Jan 2 15:04"), s.Root)
	}
	return 0
}

// pickSession chooses the session that is meant: the one that is named, by its name or by a
// path in its project, or without a name that of the project here, or the only one.
func pickSession(list []sessionInfo, arg, cwd string) (sessionInfo, error) {
	var found []sessionInfo
	if arg != "" {
		abs := fs.NewOSFS().ResolvePath(cwd, arg)
		for _, s := range list {
			if s.Name == arg || contains(s.Root, abs) && fileExists(abs) {
				found = append(found, s)
			}
		}
	} else {
		deepest := -1
		for _, s := range list { // the session of the innermost project that this folder is in
			if contains(s.Root, cwd) && len(s.Root) > deepest {
				found, deepest = []sessionInfo{s}, len(s.Root)
			}
		}
		if len(found) == 0 && len(list) == 1 {
			found = list
		}
	}
	switch {
	case len(found) == 1:
		return found[0], nil
	case len(list) == 0:
		return sessionInfo{}, errors.New("no session is running: enamisi -s [path] starts one")
	case len(found) == 0 && arg != "":
		return sessionInfo{}, fmt.Errorf("no session is named %s: enamisi sessions lists them", arg)
	case len(found) == 0:
		return sessionInfo{}, errors.New("no session is of this folder: name one of enamisi sessions")
	}
	return sessionInfo{}, fmt.Errorf("%d sessions are named %s: give a path in the project of one", len(found), arg)
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func attachCLI(args []string) int {
	if os.Getenv(sessionEnv) != "" {
		fmt.Fprintln(os.Stderr, "enamisi: this is a terminal of a session: attached here, it would be shown inside itself")
		return 1
	}
	list, err := sessions()
	if err != nil {
		fmt.Fprintln(os.Stderr, "enamisi:", err)
		return 1
	}
	arg := ""
	if len(args) > 0 {
		arg = args[0]
	}
	cwd, _ := os.Getwd()
	s, err := pickSession(list, arg, fs.NewOSFS().ResolvePath(cwd, "."))
	if err != nil {
		fmt.Fprintln(os.Stderr, "enamisi:", err)
		return 1
	}
	return attachSession(s.Socket, "")
}

// openSession attaches to the session of a project, which it starts if there is none. If no
// session can be started it says why and tells so: the editor is then started without one.
func openSession(root, file string) (code int, started bool) {
	dir, err := sessionDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "enamisi: no session:", err)
		time.Sleep(time.Second) // to be read before the screen is taken
		return 0, false
	}
	sock := sessionSocket(dir, root)
	if _, err := askSession(sock); err != nil {
		if fileExists(sock) && !refused(err) {
			fmt.Fprintln(os.Stderr, "enamisi: the session of this project does not answer:", err)
			return 1, true
		}
		_ = os.Remove(sock)
		cols, rows := terminalSize()
		if err := startSessionServer(sock, root, file, cols, rows); err != nil {
			fmt.Fprintln(os.Stderr, "enamisi: no session:", err)
			time.Sleep(time.Second)
			return 0, false
		}
		file = "" // the session has opened it
	}
	return attachSession(sock, file), true
}

// attachSession is the client: it gives the terminal to a session until the session lets it
// go, or the terminal is gone. A session may send it on to another: the terminal stays as it
// is, and the other draws it anew.
func attachSession(sock, open string) int {
	restore := enableRawMode()
	var once sync.Once
	leave := func() {
		once.Do(func() {
			_, _ = os.Stdout.WriteString(leaveScreen)
			restore()
		})
	}
	defer leave()

	var mu sync.Mutex // guards conn, and keeps what is written to it whole
	var conn net.Conn
	gone := false // the terminal is
	send := func(kind byte, payload []byte) error {
		mu.Lock()
		defer mu.Unlock()
		if conn == nil {
			return net.ErrClosed
		}
		return writeFrame(conn, kind, payload)
	}
	// connect makes a session the one that this client is of.
	connect := func(sock, open, from string) error {
		c, err := net.DialTimeout("unix", sock, 2*time.Second)
		if err != nil {
			return err
		}
		cols, rows := terminalSize()
		hello, _ := json.Marshal(sessionHello{Cols: cols, Rows: rows, Open: open, From: from})
		if err := writeFrame(c, frameHello, hello); err != nil {
			_ = c.Close()
			return err
		}
		mu.Lock()
		old := conn
		conn = c
		mu.Unlock()
		if old != nil {
			_ = old.Close()
		}
		return nil
	}
	if err := connect(sock, open, ""); err != nil {
		leave()
		fmt.Fprintln(os.Stderr, "enamisi: the session does not answer:", err)
		return 1
	}
	_, _ = os.Stdout.WriteString(enterScreen)

	stop := watchResizeAndSignals(func(c, r int) {
		size, _ := json.Marshal(sessionHello{Cols: c, Rows: r})
		_ = send(frameResize, size)
	}, leave) // a signal ends this client, and the session runs on
	defer stop()
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, err := terminalInput.Read(buf)
			if n > 0 {
				_ = send(frameInput, buf[:n]) // what is typed while a session is gone to is lost
			}
			if err != nil || n == 0 {
				mu.Lock()
				gone = true
				if conn != nil {
					_ = conn.Close() // the terminal is gone: so is this client
				}
				mu.Unlock()
				return
			}
		}
	}()
	for {
		mu.Lock()
		c := conn
		mu.Unlock()
		kind, payload, err := readFrame(c)
		if err != nil {
			mu.Lock()
			switched, ended := c != conn, gone
			mu.Unlock()
			if switched {
				continue
			}
			leave()
			if ended {
				return 0
			}
			fmt.Fprintln(os.Stderr, "enamisi: the session is gone")
			return 1
		}
		switch kind {
		case frameOutput:
			_, _ = os.Stdout.Write(payload)
		case frameExit:
			leave()
			if len(payload) > 0 {
				fmt.Println(string(payload))
			}
			return 0
		case frameSwitch:
			next, openFile, _ := strings.Cut(string(payload), "\x00")
			if err := connect(next, openFile, sock); err != nil {
				leave()
				fmt.Fprintf(os.Stderr, "enamisi: the other session does not answer (%v). The one that was left runs on: enamisi attach comes back to it.\n", err)
				return 1
			}
			sock = next
		}
	}
}

// --- The session ---

type session struct {
	info  sessionInfo
	app   *tui.App
	input chan []byte

	ready chan struct{} // closed when the editor is there
	sock  string        // its own socket

	mu   sync.Mutex // guards conn and from, and keeps what is written to conn whole
	conn net.Conn   // the client, if one is attached
	from string     // the socket of the session that the last client came from
}

// write sends what the editor draws to the client. With none it is dropped: a client that
// comes is drawn the whole screen.
func (s *session) write(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn == nil {
		return
	}
	_ = s.conn.SetWriteDeadline(time.Now().Add(clientWriteWait))
	if writeFrame(s.conn, frameOutput, []byte(text)) != nil {
		_ = s.conn.Close() // its reader lets it go
		s.conn = nil
	}
}

// release lets the client go, and tells it why. It tells whether there was one.
func (s *session) release(why string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn == nil {
		return false
	}
	_ = s.conn.SetWriteDeadline(time.Now().Add(time.Second))
	_ = writeFrame(s.conn, frameExit, []byte(why))
	_ = s.conn.Close()
	s.conn = nil
	return true
}

func (s *session) attached() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.conn != nil
}

// serve takes what one connection asks: what session this is, or to be its client.
func (s *session) serve(conn net.Conn) {
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	kind, payload, err := readFrame(conn)
	_ = conn.SetReadDeadline(time.Time{})
	switch {
	case err != nil:
		_ = conn.Close()
		return
	case kind == frameQuery:
		info := s.info
		info.Attached = s.attached()
		answer, _ := json.Marshal(info)
		_ = writeFrame(conn, frameInfo, answer)
		_ = conn.Close()
		return
	case kind != frameHello:
		_ = conn.Close()
		return
	}
	var hello sessionHello
	_ = json.Unmarshal(payload, &hello)
	<-s.ready // a client that came while the editor was starting
	// One client at a time: the one that comes takes the session from the one that has it.
	s.mu.Lock()
	old := s.conn
	s.conn = conn
	if hello.From != "" {
		s.from = hello.From
	}
	s.mu.Unlock()
	if old != nil {
		_ = old.SetWriteDeadline(time.Now().Add(time.Second))
		_ = writeFrame(old, frameExit, []byte("[detached: the session "+s.info.Name+" was attached from another terminal]"))
		_ = old.Close()
	}
	s.app.PostAsync(func() {
		if s.app.StatusMsg == "Detached" || strings.HasPrefix(s.app.StatusMsg, "Going to the session") {
			s.app.StatusMsg = "Attached to the session " + s.info.Name
		}
		if hello.Open != "" {
			s.app.OpenFile(hello.Open)
		}
		s.app.Resize(hello.Cols, hello.Rows) // which draws the whole screen
	})
	for {
		kind, payload, err := readFrame(conn)
		if err != nil {
			break
		}
		switch kind {
		case frameInput:
			s.input <- payload
		case frameResize:
			var size sessionHello
			if json.Unmarshal(payload, &size) == nil && size.Cols > 0 && size.Rows > 0 {
				s.app.PostAsync(func() { s.app.Resize(size.Cols, size.Rows) })
			}
		}
	}
	s.mu.Lock()
	gone := s.conn == conn
	if gone {
		s.conn = nil
	}
	s.mu.Unlock()
	_ = conn.Close()
	if gone {
		// Its terminal may have been closed with work that is not saved: that is kept, as
		// it is when the editor loses its terminal.
		s.app.PostAsync(s.app.WriteRecovery)
	}
}

// sendTo sends the client on to another session, by its socket (and optional file to open),
// and tells whether there was a client to send.
func (s *session) sendTo(sock, open string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn == nil {
		return false
	}
	payload := sock
	if open != "" {
		payload += "\x00" + open
	}
	_ = s.conn.SetWriteDeadline(time.Now().Add(time.Second))
	_ = writeFrame(s.conn, frameSwitch, []byte(payload))
	_ = s.conn.Close()
	s.conn = nil
	return true
}

// entries lists the sessions that are running, for the editor to show.
func (s *session) entries() []tui.SessionEntry {
	list, _ := sessions()
	s.mu.Lock()
	from := s.from
	s.mu.Unlock()
	out := make([]tui.SessionEntry, 0, len(list))
	for _, info := range list {
		out = append(out, tui.SessionEntry{
			Name: info.Name, Root: info.Root, Attached: info.Attached,
			Current: info.Socket == s.sock, Last: info.Socket == from && info.Socket != s.sock,
		})
	}
	return out
}

// switchTo sends the client to the session that is meant: one that runs, by its name or by a
// path in its project, or that of a folder or a file, which is started. "-" is the session
// that the client came from. It takes a moment, and is not done by the editor itself.
func (s *session) switchTo(to string, cols, rows int, failed func(why string)) {
	go func() {
		list, err := sessions()
		if err != nil {
			failed(err.Error())
			return
		}
		target, openFile := "", ""
		if to == "-" || to == "last" {
			s.mu.Lock()
			target = s.from
			s.mu.Unlock()
			if !slices.ContainsFunc(list, func(i sessionInfo) bool { return i.Socket == target }) {
				failed("the session this terminal came from is not running")
				return
			}
		} else {
			abs := fs.NewOSFS().ResolvePath(s.info.Root, to)
			for _, info := range list {
				if info.Name == to || info.Root == abs {
					if target != "" {
						failed("two sessions are named " + to + ": give a folder")
						return
					}
					target = info.Socket
				}
			}
			if target == "" { // none runs: that of the folder or the file is started
				st, err := os.Stat(abs)
				if err != nil {
					failed("no session or folder is named " + to)
					return
				}
				root, file := abs, ""
				home, _ := os.UserHomeDir()
				if !st.IsDir() {
					root, file = projectOf(filepath.Dir(abs), home, os.TempDir()), abs
				}
				dir, err := sessionDir()
				if err != nil {
					failed(err.Error())
					return
				}
				target = sessionSocket(dir, root)
				if _, err := askSession(target); err != nil {
					if fileExists(target) && !refused(err) {
						failed("the session of that project does not answer: " + err.Error())
						return
					}
					_ = os.Remove(target)
					if err := startSessionServer(target, root, file, cols, rows); err != nil {
						failed("not started: " + err.Error())
						return
					}
				} else {
					openFile = file // already running: ask it to open the file when we attach
				}
			}
		}
		if target == s.sock {
			failed("this is the session " + s.info.Name)
			return
		}
		if !s.sendTo(target, openFile) {
			failed("no terminal is attached")
		}
	}()
}

// startSessionServer starts this program as the session of a project, with no terminal, and
// waits until it answers.
func startSessionServer(sock, root, file string, cols, rows int) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	logPath := sessionLog(sock)
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	cmd, err := startAlone(logFile, root, exe, sessionServerArg, sock, root, file, strconv.Itoa(cols), strconv.Itoa(rows))
	_ = logFile.Close()
	if err != nil {
		return err
	}
	ended := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(ended)
	}()
	for until := time.Now().Add(sessionStartWait); time.Now().Before(until); {
		if _, err := askSession(sock); err == nil {
			return nil
		}
		select {
		case <-ended:
			said, _ := os.ReadFile(logPath)
			return fmt.Errorf("it ended at once: %s", strings.TrimSpace(string(said)))
		case <-time.After(20 * time.Millisecond):
		}
	}
	return errors.New("it did not answer in time")
}

// runSessionServer is the session: the editor of a project, with clients for a terminal.
func runSessionServer(args []string) int {
	if len(args) != 5 {
		fmt.Fprintln(os.Stderr, "enamisi: a session is started with enamisi -s")
		return 2
	}
	sock, root, file := args[0], args[1], args[2]
	cols, _ := strconv.Atoi(args[3])
	rows, _ := strconv.Atoi(args[4])
	platform.UserShell() // is found while the one that has started this is still there
	ln, err := listenAlone(sock)
	if err != nil {
		fmt.Fprintln(os.Stderr, "enamisi:", err)
		return 1
	}
	defer os.Remove(sock)
	defer ln.Close()

	s := &session{
		info:  sessionInfo{Name: sessionName(root), Root: root, PID: os.Getpid(), Since: time.Now()},
		input: make(chan []byte, 64),
		ready: make(chan struct{}),
		sock:  sock,
	}
	_ = os.Setenv(sessionEnv, s.info.Name) // its shells know that they are in a session
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(conn)
		}
	}()

	app, stop := startApp(cols, rows, tui.OutputCallbacks{
		Write: s.write,
		CopyClip: func(text string) {
			if text != "" {
				s.write(clipboardSequence(text))
			}
		},
		Detach: func() bool {
			return s.release("[detached: enamisi attach " + s.info.Name + " comes back to the session]")
		},
		Sessions: s.entries,
		SwitchSession: func(to string, failed func(why string)) {
			s.switchTo(to, s.app.Cols, s.app.Rows, failed)
		},
	}, root, file)
	s.app = app
	close(s.ready)

	signal.Ignore(syscall.SIGHUP)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sig
		// Buffers belong to the UI goroutine: it stores what is not saved, if it is not hung.
		stored := make(chan struct{})
		app.PostAsync(func() {
			app.WriteRecovery()
			close(stored)
		})
		select {
		case <-stored:
		case <-time.After(2 * time.Second):
		}
		s.release("[the session " + s.info.Name + " was ended]")
		_ = os.Remove(sock)
		dropEmptyLog(sock)
		platform.CleanupTemp()
		os.Exit(143)
	}()

	runLoop(app, s.input)
	stop()
	if app.FatalMsg != "" {
		fmt.Fprintln(os.Stderr, app.FatalMsg)
		s.release(app.FatalMsg)
	}
	s.release("")
	platform.CleanupTemp()
	dropEmptyLog(sock)
	return 0
}

// sessionLog is the file that takes what a session writes of its errors.
func sessionLog(sock string) string { return strings.TrimSuffix(sock, ".sock") + ".log" }

// dropEmptyLog removes what a session wrote of its errors, if it wrote none.
func dropEmptyLog(sock string) {
	log := sessionLog(sock)
	if info, err := os.Stat(log); err == nil && info.Size() == 0 {
		// Both are that file, and Windows does not remove one that is open.
		_ = os.Stdout.Close()
		_ = os.Stderr.Close()
		_ = os.Remove(log)
	}
}
