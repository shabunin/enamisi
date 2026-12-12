package lsp

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"time"
	"unicode/utf16"
)

// Check asks the server what is wrong with a file, as it is in files, and waits for the answer:
// unlike the news it sends by itself, the answer is whole. Columns are in bytes.
func (c *Client) Check(ctx context.Context, files Files, path string) ([]Diagnostic, error) {
	var report struct {
		Items []Diagnostic `json:"items"`
	}
	err := c.call(ctx, files, "textDocument/diagnostic", map[string]any{"textDocument": map[string]any{"uri": toURI(path)}}, &report)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(files[path], "\n")
	for i := range report.Items {
		report.Items[i].Range = c.inBytes(lines, report.Items[i].Range)
	}
	return report.Items, nil
}

// Fix is a change to one file that mends something.
type Fix struct {
	Title string
	Edits []TextEdit
}

// Fixes returns, for each of the findings of Check about a file, the change that mends it, or nil.
// The server knows the fixes of what it has told of by itself, so that is waited for.
func (c *Client) Fixes(ctx context.Context, files Files, path string, found []Diagnostic) ([]*Fix, error) {
	type spot struct {
		Range   Range  `json:"range"`
		Message string `json:"message"`
	}
	spots := make([]spot, len(found))
	wires := make([]json.RawMessage, len(found))
	for i, d := range found {
		if json.Unmarshal(d.wire, &spots[i]) != nil {
			return nil, nil // not from Check
		}
		wires[i] = d.wire
	}
	told := func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		f, t := c.found[path], c.texts[path]
		if f.version != t.version || t.content != files[path] {
			return false
		}
		have := make(map[spot]bool, len(f.list))
		for _, d := range f.list {
			var s spot
			if json.Unmarshal(d.wire, &s) == nil {
				have[s] = true
			}
		}
		for _, s := range spots {
			if !have[s] {
				return false
			}
		}
		return true
	}
	for !told() {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	lines := strings.Split(files[path], "\n")
	var actions []struct {
		Title       string         `json:"title"`
		Edit        *WorkspaceEdit `json:"edit"`
		Diagnostics []spot         `json:"diagnostics"`
	}
	err := c.call(ctx, files, "textDocument/codeAction", map[string]any{
		"textDocument": map[string]any{"uri": toURI(path)},
		"range":        Range{End: Position{Line: len(lines) - 1}},
		"context":      map[string]any{"diagnostics": wires, "only": []string{"quickfix"}}}, &actions)
	if err != nil {
		return nil, err
	}
	fixes := make([]*Fix, len(found))
	for _, a := range actions {
		if a.Edit == nil || len(a.Diagnostics) == 0 {
			continue
		}
		edits, ok := a.Edit.only(path)
		if !ok {
			continue
		}
		for i, s := range spots {
			if fixes[i] == nil && s == a.Diagnostics[0] {
				fix := &Fix{Title: a.Title, Edits: make([]TextEdit, len(edits))}
				for j, e := range edits {
					fix.Edits[j] = TextEdit{Range: c.inBytes(lines, e.Range), NewText: e.NewText}
				}
				fixes[i] = fix
			}
		}
	}
	return fixes, nil
}

// Changed tells the server which of the files of a project have changed on disk since it was told
// last: it does not look by itself. The first time it only takes note of them.
func (c *Client) Changed(paths []string) {
	<-c.ready
	c.out.Lock()
	defer c.out.Unlock()
	first := len(c.seen) == 0
	var events []any
	now := make(map[string]bool, len(paths))
	for _, path := range paths {
		now[path] = true
		stamp := stampOf(path)
		old, known := c.seen[path]
		if known && old == stamp {
			continue
		}
		c.seen[path] = stamp
		kind := 2 // changed
		if !known {
			kind = 1 // created
		}
		events = append(events, map[string]any{"uri": toURI(path), "type": kind})
	}
	for path := range c.seen {
		if _, err := os.Stat(path); !now[path] && err != nil {
			delete(c.seen, path)
			events = append(events, map[string]any{"uri": toURI(path), "type": 3}) // deleted
		}
	}
	if !first && len(events) > 0 {
		c.notify("workspace/didChangeWatchedFiles", map[string]any{"changes": events})
	}
}

// inBytes returns r with its columns counted in bytes, whatever the server counts them in.
func (c *Client) inBytes(lines []string, r Range) Range {
	if !c.utf16 {
		return r
	}
	col := func(p Position) Position {
		if p.Line < 0 || p.Line >= len(lines) {
			return p
		}
		units := 0
		for i, r := range lines[p.Line] {
			if units >= p.Col {
				return Position{Line: p.Line, Col: i}
			}
			units += max(utf16.RuneLen(r), 1)
		}
		return Position{Line: p.Line, Col: len(lines[p.Line])}
	}
	return Range{Start: col(r.Start), End: col(r.End)}
}
