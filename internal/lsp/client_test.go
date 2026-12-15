package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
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

// greeting has a server answer the first request, once it has come: an answer to nothing is dropped.
const greeting = `read -r line; printf 'Content-Length: 38\r\n\r\n{"id":1,"jsonrpc":"2.0","result":{  }}'`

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

func TestNegativeContentLengthDoesNotPanic(t *testing.T) {
	c, err := Start(Clangd(script(t, `printf 'Content-Length: -5\r\n\r\n'`)), t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := c.Hover(ctx, Files{"/a.c": "int a;"}, "/a.c", Position{}); err == nil {
		t.Fatal("expected error on negative Content-Length")
	}
	select {
	case <-c.done:
	case <-time.After(2 * time.Second):
		t.Fatal("server process was not reaped after invalid Content-Length")
	}
}

func TestStuckServerProcessIsKilledAndReaped(t *testing.T) {
	c, err := Start(Clangd(script(t, "exec sleep 60")), t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	c.fail(errStuck)
	select {
	case <-c.done:
	case <-time.After(2 * time.Second):
		_ = c.cmd.Process.Kill()
		t.Fatal("stuck server process leaked and was not reaped")
	}
}

func TestWorkspaceEditOnlyMatchesExactFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "space dir", "util.h")
	sibling := filepath.Join(dir, "space dir", "my_util.h")
	otherDir := filepath.Join(dir, "other", "util.h")
	sample := []TextEdit{{Range: Range{Start: Position{0, 0}, End: Position{0, 3}}, NewText: "int"}}

	// Exact percent-encoded URI via Changes matches target, not sibling or otherDir.
	w := WorkspaceEdit{Changes: map[string][]TextEdit{toURI(target): sample}}
	if edits, ok := w.Only(target); !ok || len(edits) != 1 {
		t.Fatalf("exact target should match: ok=%v edits=%v", ok, edits)
	}
	if _, ok := w.Only(sibling); ok {
		t.Fatal("my_util.h must not match util.h")
	}
	if _, ok := w.Only(otherDir); ok {
		t.Fatal("other/util.h must not match space dir/util.h")
	}

	// Multi-file edit must not match Only(target).
	multi := WorkspaceEdit{Changes: map[string][]TextEdit{
		toURI(target):   sample,
		toURI(otherDir): sample,
	}}
	if _, ok := multi.Only(target); ok {
		t.Fatal("multi-file edit must not pass Only")
	}

	// DocumentChanges for the exact target matches; file creation/rename Kind does not.
	var docEdit WorkspaceEdit
	raw, _ := json.Marshal(map[string]any{
		"documentChanges": []any{
			map[string]any{
				"textDocument": map[string]any{"uri": toURI(target)},
				"edits":        sample,
			},
		},
	})
	if err := json.Unmarshal(raw, &docEdit); err != nil {
		t.Fatal(err)
	}
	if edits, ok := docEdit.Only(target); !ok || len(edits) != 1 {
		t.Fatalf("DocumentChanges exact target should match: ok=%v edits=%v", ok, edits)
	}
}

// TestHelperUTF16Server acts as a child UTF-16 LSP server when GO_WANT_UTF16_LSP=1.
func TestHelperUTF16Server(t *testing.T) {
	if os.Getenv("GO_WANT_UTF16_LSP") != "1" {
		return
	}
	in := bufio.NewReader(os.Stdin)
	writeMsg := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = fmt.Fprintf(os.Stdout, "Content-Length: %d\r\n\r\n%s", len(b), b)
	}
	for {
		size := -1
		for {
			line, err := in.ReadString('\n')
			if err != nil {
				os.Exit(0)
			}
			line = strings.TrimSpace(line)
			if line == "" {
				break
			}
			if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(k, "Content-Length") {
				size, _ = strconv.Atoi(strings.TrimSpace(v))
			}
		}
		if size < 0 {
			continue
		}
		body := make([]byte, size)
		if _, err := io.ReadFull(in, body); err != nil {
			os.Exit(0)
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		_ = json.Unmarshal(body, &m)
		switch m.Method {
		case "initialize":
			// Negotiate UTF-16 (omit utf-8 positionEncoding, like gopls).
			writeMsg(map[string]any{
				"jsonrpc": "2.0", "id": m.ID,
				"result": map[string]any{
					"capabilities": map[string]any{
						"positionEncoding": "utf-16",
						"semanticTokensProvider": map[string]any{
							"legend": map[string]any{"tokenTypes": []string{"variable"}, "tokenModifiers": []string{}},
						},
					},
				},
			})
		case "textDocument/didOpen", "textDocument/didChange":
			var p struct {
				TextDocument struct {
					URI     string `json:"uri"`
					Version int    `json:"version"`
				} `json:"textDocument"`
			}
			_ = json.Unmarshal(m.Params, &p)
			// Line 0: `/* café 😀 */ int val = old;`
			// UTF-8 bytes before `old`:
			// "/* " (3) + "caf" (3) + "é" (2 bytes, 1 u16) + " " (1) + "😀" (4 bytes, 2 u16) + " */ int val = " (14)
			// Total bytes before `old` = 27; `old` is bytes [27, 30).
			// Total UTF-16 units before `old` = 3 + 3 + 1 + 1 + 2 + 14 = 24; `old` is u16 [24, 27).
			writeMsg(map[string]any{
				"jsonrpc": "2.0",
				"method":  "textDocument/publishDiagnostics",
				"params": map[string]any{
					"uri":     p.TextDocument.URI,
					"version": p.TextDocument.Version,
					"diagnostics": []any{
						map[string]any{
							"range":    Range{Start: Position{0, 24}, End: Position{0, 27}},
							"severity": 1,
							"message":  "replace old",
							"codeActions": []any{
								map[string]any{
									"title": "Use fresh",
									"edit": map[string]any{
										"changes": map[string]any{
											p.TextDocument.URI: []any{
												TextEdit{Range: Range{Start: Position{0, 24}, End: Position{0, 27}}, NewText: "fresh"},
											},
										},
									},
								},
							},
						},
					},
				},
			})
		case "textDocument/definition":
			var p struct {
				TextDocument struct{ URI string } `json:"textDocument"`
				Position     Position             `json:"position"`
			}
			_ = json.Unmarshal(m.Params, &p)
			// Echo incoming wire col as Start.Col so test verifies outgoing byte->UTF-16 conversion too!
			writeMsg(map[string]any{
				"jsonrpc": "2.0", "id": m.ID,
				"result": []any{
					map[string]any{
						"uri":   p.TextDocument.URI,
						"range": Range{Start: Position{0, p.Position.Col}, End: Position{0, p.Position.Col + 3}},
					},
				},
			})
		case "textDocument/completion":
			writeMsg(map[string]any{
				"jsonrpc": "2.0", "id": m.ID,
				"result": map[string]any{
					"items": []any{
						map[string]any{
							"label":    "fresh",
							"textEdit": TextEdit{Range: Range{Start: Position{0, 24}, End: Position{0, 27}}, NewText: "fresh"},
						},
					},
				},
			})
		case "textDocument/semanticTokens/full":
			// Token for `val` at u16 col 18..21 (bytes 21..24) and `old` at u16 delta +6 (col 24..27, bytes 27..30).
			writeMsg(map[string]any{
				"jsonrpc": "2.0", "id": m.ID,
				"result": map[string]any{"data": []int{0, 18, 3, 0, 0, 0, 6, 3, 0, 0}},
			})
		case "textDocument/codeAction":
			var p struct {
				TextDocument struct{ URI string } `json:"textDocument"`
				Range        Range                `json:"range"`
			}
			_ = json.Unmarshal(m.Params, &p)
			writeMsg(map[string]any{
				"jsonrpc": "2.0", "id": m.ID,
				"result": []any{
					map[string]any{
						"title": "Direct edit",
						"edit": map[string]any{
							"changes": map[string]any{
								p.TextDocument.URI: []any{
									TextEdit{Range: p.Range, NewText: "fresh"},
								},
							},
						},
					},
					map[string]any{
						"title":   "Command edit",
						"command": map[string]any{"command": "fix", "arguments": []any{p.TextDocument.URI}},
					},
				},
			})
		case "workspace/executeCommand":
			var cmd struct {
				Arguments []string `json:"arguments"`
			}
			_ = json.Unmarshal(m.Params, &cmd)
			uri := cmd.Arguments[0]
			writeMsg(map[string]any{
				"jsonrpc": "2.0", "id": 99, "method": "workspace/applyEdit",
				"params": map[string]any{
					"edit": map[string]any{
						"changes": map[string]any{
							uri: []any{TextEdit{Range: Range{Start: Position{0, 24}, End: Position{0, 27}}, NewText: "viaCmd"}},
						},
					},
				},
			})
			writeMsg(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": map[string]any{}})
		}
	}
}

func TestUTF16ConversionAcrossAllQueriesAndEdits(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	// Wrap test binary with GO_WANT_UTF16_LSP=1.
	wrapper := script(t, fmt.Sprintf("GO_WANT_UTF16_LSP=1 exec %q -test.run=^TestHelperUTF16Server$", exe))
	_ = exec.Command // keep import clarity
	diagReady := make(chan struct{}, 4)
	c, err := Start(Server{Argv: []string{wrapper}, Language: "c"}, dir, func(string) {
		select {
		case diagReady <- struct{}{}:
		default:
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Stop()

	file := filepath.Join(dir, "main.c")
	const src = "/* café 😀 */ int val = old;\n"
	const wantStart, wantEnd = 27, 30 // byte span of "old"
	if src[wantStart:wantEnd] != "old" {
		t.Fatalf("bad test fixture offsets: %q", src[wantStart:wantEnd])
	}
	files := Files{file: src}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Definition round-trips byte 27 -> UTF-16 24 -> byte 27..30.
	locs, err := c.Definition(ctx, files, file, Position{0, wantStart})
	if err != nil || len(locs) != 1 || locs[0].Range.Start.Col != wantStart || locs[0].Range.End.Col != wantEnd {
		t.Fatalf("Definition got %+v (err=%v), want cols [%d,%d)", locs, err, wantStart, wantEnd)
	}

	// 2. Completion converts textEdit range to byte offsets so Apply preserves UTF-8 intact.
	items, err := c.Complete(ctx, files, file, Position{0, wantEnd})
	if err != nil || len(items) != 1 || items[0].Edit == nil {
		t.Fatalf("Complete got %+v (%v)", items, err)
	}
	if got := Apply(src, []TextEdit{*items[0].Edit}); !utf8.ValidString(got) || got != "/* café 😀 */ int val = fresh;\n" {
		t.Fatalf("Complete Apply corrupted UTF-8: %q", got)
	}

	// 3. Semantic tokens convert both start column and length to byte offsets.
	toks, err := c.Tokens(ctx, files, file)
	if err != nil || len(toks) != 2 {
		t.Fatalf("Tokens got %+v (%v)", toks, err)
	}
	line0 := strings.Split(src, "\n")[0]
	if got0, got1 := line0[toks[0].Col:toks[0].Col+toks[0].Len], line0[toks[1].Col:toks[1].Col+toks[1].Len]; got0 != "val" || got1 != "old" {
		t.Fatalf("Tokens sliced %q and %q, want val and old", got0, got1)
	}

	// 4. Actions + Run convert both inline WorkspaceEdits (without double-converting) and workspace/applyEdit.
	acts, err := c.Actions(ctx, files, file, Range{Start: Position{0, wantStart}, End: Position{0, wantEnd}})
	if err != nil || len(acts) != 2 {
		t.Fatalf("Actions got %+v (%v)", acts, err)
	}
	directMap, err := c.Run(ctx, files, acts[0])
	if err != nil || Apply(src, directMap[file]) != "/* café 😀 */ int val = fresh;\n" {
		t.Fatalf("Direct Run got %q (err=%v)", Apply(src, directMap[file]), err)
	}
	cmdMap, err := c.Run(ctx, files, acts[1])
	if err != nil || Apply(src, cmdMap[file]) != "/* café 😀 */ int val = viaCmd;\n" {
		t.Fatalf("Command Run got %q (err=%v)", Apply(src, cmdMap[file]), err)
	}

	// 5. Diagnostics converts ranges + inline quickfixes idempotently across repeated calls.
	<-diagReady
	for pass := range 2 {
		diags, content, ok := c.Diagnostics(file)
		if !ok || len(diags) != 1 {
			t.Fatalf("pass %d: Diagnostics ok=%v len=%d", pass, ok, len(diags))
		}
		if diags[0].Range.Start.Col != wantStart || diags[0].Range.End.Col != wantEnd {
			t.Fatalf("pass %d: diag range = %+v, want [%d,%d)", pass, diags[0].Range, wantStart, wantEnd)
		}
		edits, ok := diags[0].Actions[0].Edit.Only(file)
		if !ok || Apply(content, edits) != "/* café 😀 */ int val = fresh;\n" {
			t.Fatalf("pass %d: diag quickfix produced %q (ok=%v)", pass, Apply(content, edits), ok)
		}
	}
}
