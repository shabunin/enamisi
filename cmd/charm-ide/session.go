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
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"charm-ide/internal/tui"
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
// editor, and so into its shells.

const (
	sessionServerArg = "__session"         // how this program is started as a session
	sessionEnv       = "CHARM_IDE_SESSION" // the name of the session, in what it runs
	sessionDirEnv    = "CHARM_IDE_SESSION_DIR"

	// What a client sends, and what a session sends. Each is one letter, the length of what
	// follows in four bytes, and that.
	frameHello  = 'H' // a client is here: its size, and a file to open
	frameInput  = 'I' // what was typed
	frameResize = 'R' // the size of the terminal
	frameQuery  = 'Q' // what session is this?
	frameOutput = 'O' // what to write to the terminal
	frameExit   = 'X' // the client is to go, and why
	frameInfo   = 'N' // the answer to a query

	maxFrame        = 64 << 20
	clientWriteWait = 5 * time.Second // a client that takes nothing for so long is let go
)

type sessionHello struct {
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
	Open string `json:"open,omitempty"`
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
			dir = filepath.Join(run, "charm-ide")
		} else {
			dir = filepath.Join(os.TempDir(), fmt.Sprintf("charm-ide-%d", os.Getuid()))
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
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
	if len(name) > 40 {
		name = name[:40]
	}
	return name
}

// sessionSocket is the socket of the session of a project. Two projects may have folders of
// one name: the whole path tells them apart.
func sessionSocket(dir, root string) string {
	h := fnv.New32a()
	h.Write([]byte(root))
	return filepath.Join(dir, fmt.Sprintf("%s-%08x.sock", sessionName(root), h.Sum32()))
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
	if !sessionsHere {
		fmt.Fprintln(os.Stderr, "charm-ide: sessions are not available on this system")
		return 1
	}
	list, err := sessions()
	if err != nil {
		fmt.Fprintln(os.Stderr, "charm-ide:", err)
		return 1
	}
	if len(list) == 0 {
		fmt.Println("No session is running. charm-ide -s [path] starts one.")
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
		abs, _ := filepath.Abs(arg)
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
		return sessionInfo{}, errors.New("no session is running: charm-ide -s [path] starts one")
	case len(found) == 0 && arg != "":
		return sessionInfo{}, fmt.Errorf("no session is named %s: charm-ide sessions lists them", arg)
	case len(found) == 0:
		return sessionInfo{}, errors.New("no session is of this folder: name one of charm-ide sessions")
	}
	return sessionInfo{}, fmt.Errorf("%d sessions are named %s: give a path in the project of one", len(found), arg)
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func attachCLI(args []string) int {
	if !sessionsHere {
		fmt.Fprintln(os.Stderr, "charm-ide: sessions are not available on this system")
		return 1
	}
	if os.Getenv(sessionEnv) != "" {
		fmt.Fprintln(os.Stderr, "charm-ide: this is a terminal of a session: attached here, it would be shown inside itself")
		return 1
	}
	list, err := sessions()
	if err != nil {
		fmt.Fprintln(os.Stderr, "charm-ide:", err)
		return 1
	}
	arg := ""
	if len(args) > 0 {
		arg = args[0]
	}
	cwd, _ := os.Getwd()
	s, err := pickSession(list, arg, cwd)
	if err != nil {
		fmt.Fprintln(os.Stderr, "charm-ide:", err)
		return 1
	}
	return attachSession(s.Socket, "")
}

// openSession attaches to the session of a project, which it starts if there is none. If no
// session can be started it says why and tells so: the editor is then started without one.
func openSession(root, file string) (code int, started bool) {
	if !sessionsHere {
		return 0, false
	}
	dir, err := sessionDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "charm-ide: no session:", err)
		time.Sleep(time.Second) // to be read before the screen is taken
		return 0, false
	}
	sock := sessionSocket(dir, root)
	if _, err := askSession(sock); err != nil {
		if fileExists(sock) && !refused(err) {
			fmt.Fprintln(os.Stderr, "charm-ide: the session of this project does not answer:", err)
			return 1, true
		}
		_ = os.Remove(sock)
		cols, rows := terminalSize()
		if err := startSessionServer(sock, root, file, cols, rows); err != nil {
			fmt.Fprintln(os.Stderr, "charm-ide: no session:", err)
			time.Sleep(time.Second)
			return 0, false
		}
		file = "" // the session has opened it
	}
	return attachSession(sock, file), true
}

// attachSession is the client: it gives the terminal to a session until the session lets it
// go, or the terminal is gone.
func attachSession(sock, open string) int {
	conn, err := net.DialTimeout("unix", sock, 2*time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, "charm-ide: the session does not answer:", err)
		return 1
	}
	defer conn.Close()
	cols, rows := terminalSize()
	restore := enableRawMode()
	var once sync.Once
	leave := func() {
		once.Do(func() {
			_, _ = os.Stdout.WriteString(leaveScreen)
			restore()
		})
	}
	defer leave()
	_, _ = os.Stdout.WriteString(enterScreen)

	var wmu sync.Mutex
	send := func(kind byte, payload []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		return writeFrame(conn, kind, payload)
	}
	hello, _ := json.Marshal(sessionHello{Cols: cols, Rows: rows, Open: open})
	if err := send(frameHello, hello); err != nil {
		leave()
		fmt.Fprintln(os.Stderr, "charm-ide: the session does not answer:", err)
		return 1
	}
	stop := watchResizeAndSignals(func(c, r int) {
		size, _ := json.Marshal(sessionHello{Cols: c, Rows: r})
		_ = send(frameResize, size)
	}, leave) // a signal ends this client, and the session runs on
	defer stop()
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, err := os.Stdin.Read(buf)
			if n > 0 && send(frameInput, buf[:n]) != nil {
				return
			}
			if err != nil || n == 0 {
				_ = conn.Close() // the terminal is gone: so is this client
				return
			}
		}
	}()
	for {
		kind, payload, err := readFrame(conn)
		if err != nil {
			leave()
			fmt.Fprintln(os.Stderr, "charm-ide: the session is gone")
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
		}
	}
}

// --- The session ---

type session struct {
	info  sessionInfo
	app   *tui.App
	input chan []byte

	ready chan struct{} // closed when the editor is there

	mu   sync.Mutex // guards conn, and keeps what is written to it whole
	conn net.Conn   // the client, if one is attached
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
	s.release("[detached: the session " + s.info.Name + " was attached from another terminal]")
	s.mu.Lock()
	s.conn = conn
	s.mu.Unlock()
	s.app.PostAsync(func() {
		if s.app.StatusMsg == "Detached" {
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
