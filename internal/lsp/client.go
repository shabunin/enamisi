// Package lsp asks a language server what code means: clangd for C, and gopls for what more it
// finds wrong with Go.
package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/platform"
)

// keepOpen is how many files the server is told to keep in memory.
const keepOpen = 16

// Server is a language server to run.
type Server struct {
	Argv     []string // the program and its arguments
	Language string   // of the files it is told of, as the protocol names it
	Options  any      // its own settings, if it has any
	Pull     bool     // it is asked what is wrong with a file, and waited for: see Check
}

// Clangd is clangd, the server for C, at bin.
func Clangd(bin string) Server {
	return Server{Language: "c", Argv: []string{bin, "--background-index", "--completion-style=detailed",
		"--completion-parse=always", // and no guesses until it has read the headers
		"--header-insertion=iwyu",
		"--limit-results=100", "--log=error", "-j=" + strconv.Itoa(max(2, runtime.NumCPU()/2))}}
}

// Gopls is gopls, the server for Go, at bin. It is asked only for what its analyzers find: those
// that it runs unasked, and the ones named in more.
func Gopls(bin string, more ...string) Server {
	on := map[string]bool{}
	for _, name := range more {
		on[name] = true
	}
	return Server{Language: "go", Argv: []string{bin, "serve"}, Pull: true, Options: map[string]any{"pullDiagnostics": true, "analyses": on}}
}

// Client is a running server. Its methods may be called from any goroutine.
type Client struct {
	onDiagnostics func(path string)
	server        Server
	utf16         bool // columns are counted the way the protocol does by default, not in bytes

	root  string
	cmd   *exec.Cmd
	ready chan struct{} // closed when it takes requests, or never will

	out   sync.Mutex // held while writing, so that a request follows the files it is about
	queue *queue
	docs  map[string]*doc
	clock int
	sent  map[string]string // the compile commands it knows
	seen  map[string]string // the stamps of the files of the project, as far as it was told of them

	mu        sync.Mutex
	err       error // why it does not run any more
	killTimer *time.Timer
	done      chan struct{} // closed once cmd.Wait() has reaped the server
	nextID    int
	waiting   map[int]chan reply
	texts     map[string]text // what files are like that it has in memory
	found     map[string]findings
	applied   *WorkspaceEdit // what it wanted to be changed last, in wire columns
	legend    struct{ types, mods []string }
	applyMu   sync.Mutex // held while a command runs that changes files
}

// doc is a file as the server was told it is.
type doc struct {
	text    string
	stamp   string // of the file on disk, if the text came from there
	version int
	used    int
}

type text struct {
	version int
	content string
}

type findings struct {
	version int
	list    []Diagnostic
}

type reply struct {
	result json.RawMessage
	err    error
}

// ErrNotRunning says that the server is not there to be asked.
var ErrNotRunning = errors.New("the language server is not running")

// Start runs a server for a project. It takes a moment until it answers. onDiagnostics, if given,
// is called on any goroutine when there is news of what is wrong with a file.
func Start(server Server, root string, onDiagnostics func(path string)) (*Client, error) {
	fs.KnownAs(root)
	cmd := platform.Background(context.Background(), server.Argv[0], server.Argv[1:]...)
	cmd.Dir = fs.Real(root)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := &Client{
		onDiagnostics: onDiagnostics, server: server, root: root, cmd: cmd, queue: newQueue(),
		ready: make(chan struct{}), done: make(chan struct{}), docs: map[string]*doc{}, sent: map[string]string{}, seen: map[string]string{},
		waiting: map[int]chan reply{}, texts: map[string]text{}, found: map[string]findings{},
	}
	go func() {
		defer stdin.Close() // it ends when there is nothing left to read
		if err := c.queue.copyTo(stdin); err != nil {
			c.fail(err)
		}
	}()
	go c.read(stdout)
	go c.initialize()
	return c, nil
}

// Stop ends the server.
func (c *Client) Stop() {
	c.fail(ErrNotRunning)
}

// Running reports whether the server can still be asked.
func (c *Client) Running() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err == nil
}

// Ready reports whether the server has started.
func (c *Client) Ready() bool {
	select {
	case <-c.ready:
		return c.Running()
	default:
		return false
	}
}

func (c *Client) initialize() {
	defer close(c.ready)
	params := map[string]any{
		"processId": os.Getpid(),
		"rootUri":   toURI(c.root),
		"capabilities": map[string]any{
			// Columns are bytes, as everywhere in the editor.
			"general":        map[string]any{"positionEncodings": []string{"utf-8"}},
			"offsetEncoding": []string{"utf-8"},
			"workspace":      map[string]any{"applyEdit": true},
			"textDocument": map[string]any{
				"completion":         map[string]any{"completionItem": map[string]any{"documentationFormat": []string{"plaintext"}}, "editsNearCursor": true},
				"hover":              map[string]any{"contentFormat": []string{"markdown"}},
				"signatureHelp":      map[string]any{"signatureInformation": map[string]any{"documentationFormat": []string{"plaintext"}}},
				"publishDiagnostics": map[string]any{"codeActionsInline": true, "categorySupport": true},
				"codeAction":         map[string]any{"codeActionLiteralSupport": map[string]any{"codeActionKind": map[string]any{"valueSet": []string{"quickfix", "refactor"}}}},
				"documentSymbol":     map[string]any{"hierarchicalDocumentSymbolSupport": true},
				"references":         map[string]any{"container": true},
				"semanticTokens":     map[string]any{"requests": map[string]any{"full": true}, "tokenTypes": []string{}, "tokenModifiers": []string{}},
			},
		},
	}
	if c.server.Options != nil {
		params["initializationOptions"] = c.server.Options
	}
	if c.server.Pull {
		params["capabilities"].(map[string]any)["textDocument"].(map[string]any)["diagnostic"] = map[string]any{}
	}
	var result struct {
		OffsetEncoding string // as clangd says it
		Capabilities   struct {
			PositionEncoding       string
			SemanticTokensProvider struct {
				Legend struct{ TokenTypes, TokenModifiers []string }
			}
		}
	}
	ch, _ := c.begin(func() {}, "initialize", params)
	late := time.AfterFunc(30*time.Second, func() { c.fail(errStuck) })
	r := <-ch
	late.Stop()
	if r.err == nil {
		r.err = json.Unmarshal(r.result, &result)
	}
	if r.err != nil {
		c.fail(r.err)
		return
	}
	c.mu.Lock()
	c.legend.types, c.legend.mods = result.Capabilities.SemanticTokensProvider.Legend.TokenTypes, result.Capabilities.SemanticTokensProvider.Legend.TokenModifiers
	c.utf16 = result.Capabilities.PositionEncoding != "utf-8" && result.OffsetEncoding != "utf-8"
	c.mu.Unlock()
	c.out.Lock()
	c.notify("initialized", struct{}{})
	c.out.Unlock()
}

// --- Messages ---

type message struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

// write sends a message. c.out is held.
func (c *Client) write(m map[string]any) {
	m["jsonrpc"] = "2.0"
	b, err := json.Marshal(m)
	if err == nil {
		err = c.queue.put(fmt.Appendf(nil, "Content-Length: %d\r\n\r\n%s", len(b), b))
	}
	if err != nil {
		c.fail(err)
	}
}

func (c *Client) notify(method string, params any) {
	c.write(map[string]any{"method": method, "params": params})
}

// begin sends a request, right after what before sends.
func (c *Client) begin(before func(), method string, params any) (chan reply, int) {
	ch := make(chan reply, 1)
	c.mu.Lock()
	if c.err != nil {
		ch <- reply{err: c.err}
		c.mu.Unlock()
		return ch, 0
	}
	c.nextID++
	id := c.nextID
	c.waiting[id] = ch
	c.mu.Unlock()
	c.out.Lock()
	before()
	c.write(map[string]any{"id": id, "method": method, "params": params})
	c.out.Unlock()
	return ch, id
}

func (c *Client) isUTF16() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.utf16
}

func (c *Client) waitReady(ctx context.Context) error {
	select {
	case <-c.ready:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// call asks the server something about the given files.
func (c *Client) call(ctx context.Context, files Files, method string, params, result any) error {
	if err := c.waitReady(ctx); err != nil {
		return err
	}
	ch, id := c.begin(func() { c.sync(files) }, method, params)
	select {
	case r := <-ch:
		if r.err != nil || len(r.result) == 0 {
			return r.err
		}
		return json.Unmarshal(r.result, result)
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.waiting, id)
		c.mu.Unlock()
		c.out.Lock()
		c.notify("$/cancelRequest", map[string]any{"id": id})
		c.out.Unlock()
		return ctx.Err()
	}
}

// fail notes that the server is gone, and makes sure a hung child process cannot leak.
func (c *Client) fail(err error) {
	c.mu.Lock()
	first := c.err == nil
	if first {
		c.err = err
	}
	c.queue.close()
	for id, ch := range c.waiting {
		ch <- reply{err: c.err}
		delete(c.waiting, id)
	}
	if first {
		if errors.Is(err, errStuck) {
			_ = c.cmd.Process.Kill()
		} else {
			c.killTimer = time.AfterFunc(time.Second, func() { _ = c.cmd.Process.Kill() })
		}
	}
	c.mu.Unlock()
}

func (c *Client) reap() {
	_ = c.cmd.Wait()
	c.mu.Lock()
	if c.killTimer != nil {
		c.killTimer.Stop()
	}
	c.mu.Unlock()
	close(c.done)
}

// maxMessageSize bounds a single JSON-RPC frame from a language server.
const maxMessageSize = 64 << 20

// read takes what the server says.
func (c *Client) read(r io.Reader) {
	in := bufio.NewReaderSize(r, 1<<16)
	for {
		size, haveSize := 0, false
		for {
			line, err := in.ReadString('\n')
			if err != nil {
				c.fail(fmt.Errorf("%w any more", ErrNotRunning))
				c.reap()
				return
			}
			line = strings.TrimSpace(line)
			if line == "" {
				break
			}
			if name, value, ok := strings.Cut(line, ":"); ok && strings.EqualFold(name, "Content-Length") {
				n, err := strconv.Atoi(strings.TrimSpace(value))
				if err != nil || n < 0 || n > maxMessageSize {
					c.fail(fmt.Errorf("%w: invalid LSP Content-Length", errStuck))
					c.reap()
					return
				}
				size, haveSize = n, true
			}
		}
		if !haveSize {
			continue
		}
		body := make([]byte, size)
		if _, err := io.ReadFull(in, body); err != nil {
			continue // the next line fails as well
		}
		var m message
		if json.Unmarshal(body, &m) == nil {
			c.handle(m)
		}
	}
}

func (c *Client) handle(m message) {
	switch {
	case m.Method == "":
		id, _ := strconv.Atoi(string(m.ID))
		c.mu.Lock()
		ch := c.waiting[id]
		delete(c.waiting, id)
		c.mu.Unlock()
		if ch == nil {
			return
		}
		if m.Error != nil {
			ch <- reply{err: errors.New(strings.TrimSpace(m.Error.Message))}
		} else {
			ch <- reply{result: m.Result}
		}
	case m.Method == "textDocument/publishDiagnostics":
		var p struct {
			URI         string
			Version     int
			Diagnostics []Diagnostic
		}
		if json.Unmarshal(m.Params, &p) != nil {
			return
		}
		path := fromURI(p.URI)
		c.mu.Lock()
		c.found[path] = findings{p.Version, p.Diagnostics}
		c.mu.Unlock()
		if c.onDiagnostics != nil {
			c.onDiagnostics(path)
		}
	case len(m.ID) > 0:
		var result any
		if m.Method == "workspace/applyEdit" {
			var p struct{ Edit WorkspaceEdit }
			_ = json.Unmarshal(m.Params, &p)
			edit := p.Edit
			c.mu.Lock()
			c.applied = &edit
			c.mu.Unlock()
			result = map[string]any{"applied": true}
		}
		go func() { // not to keep from reading while something is being written
			c.out.Lock()
			defer c.out.Unlock()
			c.write(map[string]any{"id": m.ID, "result": result})
		}()
	}
}

// --- Files ---

// Files are the contents of files that are being edited, by path.
type Files map[string]string

// sync tells the server what the files are like. Those that it was told of before, and that are not
// among them any more, are as they are on disk. c.out is held.
func (c *Client) sync(files Files) {
	c.clock++
	for path, text := range files {
		c.put(path, text, "")
	}
	for path, d := range c.docs {
		if _, ok := files[path]; ok {
			continue
		}
		stamp := stampOf(path)
		if stamp != "" && stamp == d.stamp {
			continue
		}
		b, err := os.ReadFile(path)
		if err != nil {
			c.close(path)
			continue
		}
		used := d.used
		c.put(path, strings.ReplaceAll(string(b), "\r\n", "\n"), stamp)
		d.used = used
	}
	for len(c.docs) > max(keepOpen, len(files)) {
		oldest := ""
		for path, d := range c.docs {
			if _, ok := files[path]; !ok && (oldest == "" || d.used < c.docs[oldest].used) {
				oldest = path
			}
		}
		if oldest == "" {
			break
		}
		c.close(oldest)
	}
}

// put tells the server what a file is like.
func (c *Client) put(path, content, stamp string) {
	d := c.docs[path]
	switch {
	case d == nil:
		d = &doc{text: content, version: 1}
		c.docs[path] = d
		c.notify("textDocument/didOpen", map[string]any{"textDocument": map[string]any{
			"uri": toURI(path), "languageId": c.server.Language, "version": d.version, "text": content}})
	case d.text != content:
		d.text = content
		d.version++
		c.notify("textDocument/didChange", map[string]any{
			"textDocument":   map[string]any{"uri": toURI(path), "version": d.version},
			"contentChanges": []any{map[string]any{"text": content}}})
	}
	d.stamp, d.used = stamp, c.clock
	c.mu.Lock()
	c.texts[path] = text{d.version, content}
	c.mu.Unlock()
}

func (c *Client) close(path string) {
	delete(c.docs, path)
	c.mu.Lock()
	delete(c.texts, path)
	delete(c.found, path)
	c.mu.Unlock()
	c.notify("textDocument/didClose", map[string]any{"textDocument": map[string]any{"uri": toURI(path)}})
}

// Saved tells clangd that files on disk have changed, headers among them.
func (c *Client) Saved() {
	if !c.Ready() {
		return
	}
	c.out.Lock()
	defer c.out.Unlock()
	for path := range c.docs {
		c.notify("textDocument/didSave", map[string]any{"textDocument": map[string]any{"uri": toURI(path)}})
		return // one is enough to have all read again that need be
	}
}

// Project tells clangd which files there are. Of those that changed on disk it would not take
// notice by itself. If there are many, it reports false: then it is better to start clangd anew.
func (c *Client) Project(paths []string) bool {
	<-c.ready
	c.out.Lock()
	defer c.out.Unlock()
	first := len(c.seen) == 0
	var changed []string
	for _, path := range paths {
		stamp := stampOf(path)
		if c.seen[path] == stamp {
			continue
		}
		c.seen[path] = stamp
		if c.docs[path] == nil && stamp != "" && !first {
			changed = append(changed, path)
		}
	}
	if len(changed) > keepOpen/2 {
		return false
	}
	for _, path := range changed {
		if b, err := os.ReadFile(path); err == nil {
			c.put(path, strings.ReplaceAll(string(b), "\r\n", "\n"), c.seen[path])
		}
	}
	return true
}

// Commands tells clangd how files are compiled that no compile_commands.json is about. It also
// reads them, to know of the whole project.
func (c *Client) Commands(commands map[string][]string) {
	<-c.ready
	c.out.Lock()
	defer c.out.Unlock()
	changes := map[string]any{}
	for path, argv := range commands {
		key := strings.Join(argv, "\x00")
		if c.sent[path] == key {
			continue
		}
		c.sent[path] = key
		real := fs.Real(path)
		args := make([]string, len(argv))
		for i, arg := range argv {
			if dir, ok := strings.CutPrefix(arg, "-I"); ok {
				args[i] = "-I" + fs.Real(dir)
			} else {
				args[i] = fs.Real(arg)
			}
		}
		changes[real] = map[string]any{"workingDirectory": filepath.Dir(real), "compilationCommand": args}
	}
	if len(changes) > 0 {
		c.notify("workspace/didChangeConfiguration", map[string]any{"settings": map[string]any{"compilationDatabaseChanges": changes}})
	}
}

func stampOf(path string) string {
	st, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d.%d", st.Size(), st.ModTime().UnixNano())
}

// toURI names a file to a server by where it really is, as the server itself names what it finds.
func toURI(path string) string {
	path = filepath.ToSlash(fs.Real(path))
	if !strings.HasPrefix(path, "/") {
		path = "/" + path // C:/...
	}
	return (&url.URL{Scheme: "file", Path: path}).String()
}

func fromURI(uri string) string {
	u, err := url.Parse(uri)
	if err != nil {
		return ""
	}
	path := u.Path
	if runtime.GOOS == "windows" {
		if u.Host != "" {
			path = "//" + u.Host + path // a folder that another computer shares
		} else if len(path) > 2 && path[2] == ':' {
			path = path[1:]
		}
	}
	if path == "" {
		return ""
	}
	return fs.Native(filepath.Clean(filepath.FromSlash(path)))
}
