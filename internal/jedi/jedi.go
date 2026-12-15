// Package jedi asks Jedi what Python code means. Jedi is a library for Python that has to be
// installed.
package jedi

import (
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"sync"
	"time"

	"github.com/shabunin/enamisi/internal/platform"
)

//go:embed server.py
var server string

// tooLong is how long Jedi may think about a question before it is taken for stuck.
var tooLong = time.Minute

// ErrMissing says that Jedi is not installed, for the Python that was asked.
var ErrMissing = errors.New("jedi is not installed")

var errStopped = errors.New("jedi is not running")

type lineRead struct {
	line []byte
	err  error
}

// Client is a running Jedi. Its methods may be called from any goroutine; it answers one question
// at a time.
type Client struct {
	cmd   *exec.Cmd
	in    io.WriteCloser
	inMu  sync.Mutex
	inEOF bool

	lines chan lineRead
	done  chan struct{} // closed once stdout finishes and cmd.Wait() reaps the process
	ready chan struct{} // closed when it takes questions, or never will
	turn  chan struct{} // holds something while a question is being answered

	mu  sync.Mutex
	err error // why it does not run any more
}

// Start runs Jedi with a Python. It takes a moment until it answers.
func Start(python string) (*Client, error) {
	return startCmd(platform.Background(context.Background(), python, "-c", server))
}

func startCmd(cmd *exec.Cmd) (*Client, error) {
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := &Client{
		cmd:   cmd,
		in:    in,
		lines: make(chan lineRead, 1),
		done:  make(chan struct{}),
		ready: make(chan struct{}),
		turn:  make(chan struct{}, 1),
	}
	go func() {
		defer func() {
			_ = cmd.Wait()
			close(c.done)
		}()
		r := bufio.NewReader(out)
		for {
			line, rerr := r.ReadBytes('\n')
			c.lines <- lineRead{line: line, err: rerr}
			if rerr != nil {
				return
			}
		}
	}()
	c.turn <- struct{}{}
	go func() {
		defer func() { <-c.turn }()
		defer close(c.ready)
		var hello struct{ Missing bool }
		if err := c.receive(&hello); err != nil {
			c.fail(err)
		} else if hello.Missing {
			c.fail(ErrMissing)
		}
	}()
	return c, nil
}

// Stop ends Jedi.
func (c *Client) Stop() { c.fail(errStopped) }

func (c *Client) closeInput() {
	c.inMu.Lock()
	defer c.inMu.Unlock()
	if !c.inEOF {
		c.inEOF = true
		_ = c.in.Close()
	}
}

func (c *Client) writeLine(b []byte) error {
	c.inMu.Lock()
	defer c.inMu.Unlock()
	if c.inEOF {
		return errStopped
	}
	_, err := c.in.Write(b)
	return err
}

func (c *Client) fail(err error) {
	c.mu.Lock()
	first := c.err == nil
	if first {
		c.err = err
	}
	c.mu.Unlock()
	if first {
		c.closeInput()
		_ = c.cmd.Process.Kill()
	}
}

// Err returns why Jedi does not run any more, or nil if it does.
func (c *Client) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Wait waits until Jedi takes questions, and returns why it does not.
func (c *Client) Wait() error {
	<-c.ready
	return c.Err()
}

// Ready reports whether Jedi takes questions.
func (c *Client) Ready() bool {
	select {
	case <-c.ready:
		return c.Err() == nil
	default:
		return false
	}
}

// Busy reports whether Jedi is answering a question.
func (c *Client) Busy() bool { return len(c.turn) > 0 }

// receive reads one answer.
func (c *Client) receive(into any) error {
	late := time.AfterFunc(tooLong, func() { c.fail(errors.New("jedi took too long")) })
	defer late.Stop()
	res, ok := <-c.lines
	if !ok {
		return io.EOF
	}
	if res.err != nil {
		return res.err
	}
	return json.Unmarshal(res.line, into)
}

// Question is what Jedi is asked: to do something about a place in a file, which is in a project.
type Question struct {
	Do      string            `json:"do"`
	Root    string            `json:"root"`
	Extra   []string          `json:"extra,omitempty"` // directories to import from
	Path    string            `json:"path"`
	Src     string            `json:"src"`
	Line    int               `json:"line"` // from 1
	Col     int               `json:"col"`  // in bytes, from 0
	Unsaved map[string]string `json:"unsaved,omitempty"`
}

// Place is a name in a file.
type Place struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Path    string `json:"path"`
	Line    int    `json:"line"` // from 1
	Col     int    `json:"col"`  // in bytes, from 0
	Preview string `json:"preview"`
	// Func is the function that it is in.
	Func     string `json:"func"`
	FuncLine int    `json:"func_line"`
	Decl     bool   `json:"decl"`
}

// Classes are the classes around one: those that it extends, and those that extend it, each
// after the one it is reached through.
type Classes struct {
	Target Place   `json:"target"`
	Method string  `json:"method"` // the method that was asked about, if one was
	Supers []Class `json:"supers"`
	Subs   []Class `json:"subs"`
}

// Class is a class that is so many steps away from another.
type Class struct {
	Place
	Depth int `json:"depth"`
	// Where it has the method that was asked about, if it has one. The line counts from 1.
	MethodLine int `json:"method_line"`
	MethodCol  int `json:"method_col"`
}

// Description says what a name is.
type Description struct {
	Place
	Module    string `json:"module"`
	Signature string `json:"signature"`
	Doc       string `json:"doc"`
}

// Signature is a call that is being written.
type Signature struct {
	Label  string   `json:"label"`
	Params []string `json:"params"`
	Index  int      `json:"index"` // of the parameter that comes now, or -1
	Doc    string   `json:"doc"`
}

// Completion is a name that could be meant.
type Completion struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
	Typed  int    `json:"typed"` // how many bytes of it there are
}

// Calls is what calls a function, and what it calls.
type Calls struct {
	Target  Place   `json:"target"`
	Callers []Place `json:"callers"`
	Callees []Place `json:"callees"`
}

// Ask has Jedi answer a question. Jedi may go on thinking about it after ctx is done.
func (c *Client) Ask(ctx context.Context, q Question, result any) error {
	b, err := json.Marshal(q)
	if err != nil {
		return err
	}
	select {
	case c.turn <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	if err := c.Err(); err != nil {
		<-c.turn
		return err
	}
	var answer struct {
		Result json.RawMessage
		Error  string
	}
	done := make(chan error, 1)
	go func() {
		err := c.writeLine(append(b, '\n'))
		if err == nil {
			err = c.receive(&answer)
		}
		if err != nil {
			c.fail(err)
		}
		<-c.turn
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			return err
		}
	case <-ctx.Done():
		return ctx.Err()
	}
	if answer.Error != "" {
		return errors.New(answer.Error)
	}
	return json.Unmarshal(answer.Result, result)
}
