package lsp

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// script returns a program to run in place of clangd.
func script(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell")
	}
	bin := filepath.Join(t.TempDir(), "clangd")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

const greeting = `printf 'Content-Length: 38\r\n\r\n{"id":1,"jsonrpc":"2.0","result":{  }}'`

func TestClangdThatIsStuck(t *testing.T) {
	c, err := Start(Clangd(script(t, greeting+"\nexec sleep 60")), t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.cmd.Process.Kill() }()
	defer c.Stop()
	<-c.ready
	if !c.Ready() {
		t.Fatal("not ready:", c.err)
	}
	// More than fits into a pipe. The one who asks does not wait for longer than they said.
	start := time.Now()
	for range 5 {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		_, err := c.Hover(ctx, Files{"/a.c": strings.Repeat("int a;\n", 100_000)}, "/a.c", Position{})
		cancel()
		if err == nil {
			t.Error("got an answer")
		}
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("waited for %v", d)
	}
}

func TestClangdThatFails(t *testing.T) {
	for _, body := range []string{"exit 1", greeting + "\nexit 1", "echo nonsense; echo; echo more"} {
		c, err := Start(Clangd(script(t, body)), t.TempDir(), nil)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if _, err := c.Hover(ctx, Files{"/a.c": "int a;"}, "/a.c", Position{}); err == nil || ctx.Err() != nil {
			t.Errorf("%q: %v", body, err)
		}
		cancel()
		for end := time.Now().Add(5 * time.Second); c.Running() && time.Now().Before(end); {
			time.Sleep(time.Millisecond)
		}
		if c.Running() || c.Ready() {
			t.Errorf("%q: still running", body)
		}
		c.Stop()
	}
}
