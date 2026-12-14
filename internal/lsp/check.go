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
	lines := c.linesFor(files)(path)
	for i := range report.Items {
		report.Items[i].Range = c.inBytes(lines, report.Items[i].Range)
		if len(report.Items[i].Actions) > 0 {
			for j := range report.Items[i].Actions {
				report.Items[i].Actions[j].Edit = c.workspaceEditInBytes(files, report.Items[i].Actions[j].Edit)
			}
		}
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
		f, have := c.found[path]
		t, open := c.texts[path]
		if !have || !open || f.version != t.version {
			return false
		}
		if want, ok := files[path]; ok && t.content != want {
			return false
		}
		haveSpots := make(map[spot]bool, len(f.list))
		for _, d := range f.list {
			var s spot
			if json.Unmarshal(d.wire, &s) == nil {
				haveSpots[s] = true
			}
		}
		for _, s := range spots {
			if !haveSpots[s] {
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
	lines := c.linesFor(files)(path)
	var actions []struct {
		Title       string         `json:"title"`
		Edit        *WorkspaceEdit `json:"edit"`
		Diagnostics []spot         `json:"diagnostics"`
	}
	endLine := max(len(lines)-1, 0)
	endCol := 0
	if len(lines) > 0 {
		endCol = len(lines[endLine])
		if c.utf16 {
			endCol = byteToUTF16Col(lines[endLine], endCol)
		}
	}
	err := c.call(ctx, files, "textDocument/codeAction", map[string]any{
		"textDocument": map[string]any{"uri": toURI(path)},
		"range":        Range{End: Position{Line: endLine, Col: endCol}},
		"context":      map[string]any{"diagnostics": wires, "only": []string{"quickfix"}}}, &actions)
	if err != nil {
		return nil, err
	}
	fixes := make([]*Fix, len(found))
	for _, a := range actions {
		if a.Edit == nil || len(a.Diagnostics) == 0 {
			continue
		}
		edits, ok := a.Edit.Only(path)
		if !ok {
			continue
		}
		for i, s := range spots {
			if fixes[i] == nil && s == a.Diagnostics[0] {
				fixes[i] = &Fix{Title: a.Title, Edits: c.editsInBytes(lines, edits)}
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

// linesFor returns a cached lookup of the lines of any file (from files, the server's open texts,
// or disk) so UTF-16 <-> byte conversion works across multi-file locations and edits too.
func (c *Client) linesFor(files Files) func(path string) []string {
	cache := make(map[string][]string)
	return func(path string) []string {
		if path == "" {
			return nil
		}
		if lines, ok := cache[path]; ok {
			return lines
		}
		var text string
		have := false
		if files != nil {
			text, have = files[path]
		}
		if !have {
			c.mu.Lock()
			if t, ok := c.texts[path]; ok {
				text, have = t.content, true
			}
			c.mu.Unlock()
		}
		if !have {
			if b, err := os.ReadFile(path); err == nil {
				text = strings.ReplaceAll(string(b), "\r\n", "\n")
				have = true
			}
		}
		if !have {
			cache[path] = nil
			return nil
		}
		lines := strings.Split(text, "\n")
		cache[path] = lines
		return lines
	}
}

func byteToUTF16Col(line string, byteCol int) int {
	if byteCol <= 0 {
		return 0
	}
	units := 0
	for i, r := range line {
		if i >= byteCol {
			return units
		}
		units += max(utf16.RuneLen(r), 1)
	}
	return units
}

func utf16ToByteCol(line string, u16Col int) int {
	if u16Col <= 0 {
		return 0
	}
	units := 0
	for i, r := range line {
		if units >= u16Col {
			return i
		}
		units += max(utf16.RuneLen(r), 1)
	}
	return len(line)
}

func (c *Client) posToWire(lines []string, p Position) Position {
	if !c.isUTF16() || p.Line < 0 || p.Line >= len(lines) {
		return p
	}
	return Position{Line: p.Line, Col: byteToUTF16Col(lines[p.Line], p.Col)}
}

func (c *Client) rangeToWire(lines []string, r Range) Range {
	if !c.isUTF16() {
		return r
	}
	return Range{Start: c.posToWire(lines, r.Start), End: c.posToWire(lines, r.End)}
}

// inBytes returns r with its columns counted in bytes, whatever the server counts them in.
func (c *Client) inBytes(lines []string, r Range) Range {
	if !c.isUTF16() {
		return r
	}
	col := func(p Position) Position {
		if p.Line < 0 || p.Line >= len(lines) {
			return p
		}
		return Position{Line: p.Line, Col: utf16ToByteCol(lines[p.Line], p.Col)}
	}
	return Range{Start: col(r.Start), End: col(r.End)}
}

func (c *Client) editsInBytes(lines []string, edits []TextEdit) []TextEdit {
	out := make([]TextEdit, len(edits))
	for i, e := range edits {
		out[i] = TextEdit{Range: c.inBytes(lines, e.Range), NewText: e.NewText}
	}
	return out
}

// workspaceEditInBytes returns a copy of w with all edit ranges converted to byte columns.
func (c *Client) workspaceEditInBytes(files Files, w *WorkspaceEdit) *WorkspaceEdit {
	if w == nil || !c.isUTF16() {
		return w
	}
	linesOf := c.linesFor(files)
	cp := *w
	if len(w.Changes) > 0 {
		cp.Changes = make(map[string][]TextEdit, len(w.Changes))
		for uri, edits := range w.Changes {
			cp.Changes[uri] = c.editsInBytes(linesOf(fromURI(uri)), edits)
		}
	}
	if len(w.DocumentChanges) > 0 {
		cp.DocumentChanges = append([]struct {
			Kind         string `json:"kind"`
			TextDocument struct {
				URI string `json:"uri"`
			} `json:"textDocument"`
			Edits []TextEdit `json:"edits"`
		}(nil), w.DocumentChanges...)
		for i := range cp.DocumentChanges {
			if cp.DocumentChanges[i].Kind == "" {
				p := fromURI(cp.DocumentChanges[i].TextDocument.URI)
				cp.DocumentChanges[i].Edits = c.editsInBytes(linesOf(p), cp.DocumentChanges[i].Edits)
			}
		}
	}
	return &cp
}
