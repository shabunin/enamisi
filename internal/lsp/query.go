package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sort"
	"strings"
)

// Position is a 0-based line and byte column.
type Position struct {
	Line int `json:"line"`
	Col  int `json:"character"`
}

type Range struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

// TextEdit replaces a part of a file.
type TextEdit struct {
	Range   Range  `json:"range"`
	NewText string `json:"newText"`
}

// WorkspaceEdit replaces parts of files, by URI. Servers write it in one of two ways.
type WorkspaceEdit struct {
	Changes         map[string][]TextEdit `json:"changes"`
	DocumentChanges []struct {
		Kind         string `json:"kind"` // set when a file is created, renamed or deleted
		TextDocument struct {
			URI string `json:"uri"`
		} `json:"textDocument"`
		Edits []TextEdit `json:"edits"`
	} `json:"documentChanges"`
}

// ByPath returns the text edits of w grouped by clean filesystem path.
func (w WorkspaceEdit) ByPath() map[string][]TextEdit {
	out := make(map[string][]TextEdit, len(w.Changes))
	for uri, edits := range w.Changes {
		if path := fromURI(uri); path != "" {
			out[path] = append(out[path], edits...)
		}
	}
	for _, change := range w.DocumentChanges {
		if change.Kind == "" {
			if path := fromURI(change.TextDocument.URI); path != "" {
				out[path] = append(out[path], change.Edits...)
			}
		}
	}
	return out
}

// Only returns the edits of w if all that it changes is the text of the file at path.
func (w WorkspaceEdit) Only(path string) ([]TextEdit, bool) {
	if path == "" {
		return nil, false
	}
	for _, change := range w.DocumentChanges {
		if change.Kind != "" || fromURI(change.TextDocument.URI) == "" {
			return nil, false
		}
	}
	for uri := range w.Changes {
		if fromURI(uri) == "" {
			return nil, false
		}
	}
	by := w.ByPath()
	edits, ok := by[filepath.Clean(path)]
	return edits, ok && len(by) == 1
}

// Apply returns a text with edits made, which refer to the text as it was.
func Apply(text string, edits []TextEdit) string {
	starts := []int{0}
	for i := range len(text) {
		if text[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	offset := func(p Position) int {
		if p.Line >= len(starts) {
			return len(text)
		}
		end := len(text)
		if p.Line+1 < len(starts) {
			end = starts[p.Line+1] - 1
		}
		return min(starts[max(p.Line, 0)]+max(p.Col, 0), end)
	}
	edits = append([]TextEdit(nil), edits...)
	sort.SliceStable(edits, func(i, j int) bool { return offset(edits[i].Range.Start) < offset(edits[j].Range.Start) })
	var b strings.Builder
	done := 0
	for _, e := range edits {
		start, end := offset(e.Range.Start), offset(e.Range.End)
		if start < done {
			continue
		}
		b.WriteString(text[done:start])
		b.WriteString(e.NewText)
		done = max(start, end)
	}
	return b.String() + text[done:]
}

// Location is a part of a file.
type Location struct {
	Path  string
	Range Range
	In    string // the function or struct it is in
}

type wireLocation struct {
	URI           string `json:"uri"`
	Range         Range  `json:"range"`
	ContainerName string `json:"containerName"`
}

func (c *Client) at(files Files, path string, p Position) map[string]any {
	lines := c.linesFor(files)(path)
	return map[string]any{"textDocument": map[string]any{"uri": toURI(path)}, "position": c.posToWire(lines, p)}
}

func (c *Client) locations(ctx context.Context, files Files, method, path string, p Position, extra map[string]any) ([]Location, error) {
	if err := c.waitReady(ctx); err != nil {
		return nil, err
	}
	params := c.at(files, path, p)
	for k, v := range extra {
		params[k] = v
	}
	var list []wireLocation
	err := c.call(ctx, files, method, params, &list)
	linesOf := c.linesFor(files)
	var out []Location
	for _, l := range list {
		lp := fromURI(l.URI)
		out = append(out, Location{Path: lp, Range: c.inBytes(linesOf(lp), l.Range), In: l.ContainerName})
	}
	return out, err
}

// Definition returns where what is at a position is defined, or on the definition where it is
// declared.
func (c *Client) Definition(ctx context.Context, files Files, path string, p Position) ([]Location, error) {
	return c.locations(ctx, files, "textDocument/definition", path, p, nil)
}

// TypeDefinition returns where the type of what is at a position is defined.
func (c *Client) TypeDefinition(ctx context.Context, files Files, path string, p Position) ([]Location, error) {
	return c.locations(ctx, files, "textDocument/typeDefinition", path, p, nil)
}

// References returns where what is at a position is used, with or without where it is declared.
func (c *Client) References(ctx context.Context, files Files, path string, p Position, declarations bool) ([]Location, error) {
	return c.locations(ctx, files, "textDocument/references", path, p, map[string]any{
		"context": map[string]any{"includeDeclaration": declarations},
	})
}

// Hover returns a description, in Markdown, of what is at a position.
func (c *Client) Hover(ctx context.Context, files Files, path string, p Position) (string, error) {
	if err := c.waitReady(ctx); err != nil {
		return "", err
	}
	var h struct{ Contents struct{ Value string } }
	err := c.call(ctx, files, "textDocument/hover", c.at(files, path, p), &h)
	return h.Contents.Value, err
}

// Completion is something that can be written at a position.
type Completion struct {
	Label  string `json:"label"`
	Kind   int    `json:"kind"`
	Detail string `json:"detail"`
	Filter string `json:"filterText"`
	Insert string `json:"insertText"`
	Sort   string `json:"sortText"`
	Doc    struct {
		Value string `json:"value"`
	} `json:"documentation"`
	Edit  *TextEdit  `json:"textEdit"`
	Edits []TextEdit `json:"additionalTextEdits"`
}

// What Completion.Kind can be.
const (
	KindText       = 1
	KindFunction   = 3
	KindField      = 5
	KindVariable   = 6
	KindClass      = 7
	KindEnum       = 13
	KindKeyword    = 14
	KindFile       = 17
	KindFolder     = 19
	KindEnumMember = 20
	KindStruct     = 22
)

// Complete returns what can be written at a position, the likeliest first.
func (c *Client) Complete(ctx context.Context, files Files, path string, p Position) ([]Completion, error) {
	if err := c.waitReady(ctx); err != nil {
		return nil, err
	}
	var list struct{ Items []Completion }
	err := c.call(ctx, files, "textDocument/completion", c.at(files, path, p), &list)
	if c.isUTF16() {
		lines := c.linesFor(files)(path)
		for i := range list.Items {
			if list.Items[i].Edit != nil {
				e := *list.Items[i].Edit
				e.Range = c.inBytes(lines, e.Range)
				list.Items[i].Edit = &e
			}
			if len(list.Items[i].Edits) > 0 {
				list.Items[i].Edits = c.editsInBytes(lines, list.Items[i].Edits)
			}
		}
	}
	sort.SliceStable(list.Items, func(i, j int) bool { return list.Items[i].Sort < list.Items[j].Sort })
	return list.Items, err
}

// Signature describes the call that is being written.
type Signature struct {
	Label  string
	Params []string
	Doc    string
	Active int // the parameter, -1 if there is none
}

// Signature returns the call around a position, or nil.
func (c *Client) Signature(ctx context.Context, files Files, path string, p Position) (*Signature, error) {
	if err := c.waitReady(ctx); err != nil {
		return nil, err
	}
	var h struct {
		Signatures []struct {
			Label         string
			Documentation struct{ Value string }
			Parameters    []struct{ Label string }
		}
		ActiveSignature, ActiveParameter int
	}
	if err := c.call(ctx, files, "textDocument/signatureHelp", c.at(files, path, p), &h); err != nil || len(h.Signatures) == 0 {
		return nil, err
	}
	s := h.Signatures[min(max(h.ActiveSignature, 0), len(h.Signatures)-1)]
	sig := &Signature{Label: s.Label, Doc: s.Documentation.Value, Active: h.ActiveParameter}
	for _, prm := range s.Parameters {
		sig.Params = append(sig.Params, prm.Label)
	}
	if sig.Active >= len(sig.Params) {
		sig.Active = -1
	}
	return sig, nil
}

// Token says what a part of a line is.
type Token struct {
	Line, Col, Len int
	Type           string
	Mods           []string
}

// Tokens classifies the names in a file.
func (c *Client) Tokens(ctx context.Context, files Files, path string) ([]Token, error) {
	var res struct{ Data []int }
	err := c.call(ctx, files, "textDocument/semanticTokens/full", map[string]any{"textDocument": map[string]any{"uri": toURI(path)}}, &res)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	types, mods, u16 := c.legend.types, c.legend.mods, c.utf16
	c.mu.Unlock()
	var lines []string
	if u16 {
		lines = c.linesFor(files)(path)
	}
	var out []Token
	line, col := 0, 0
	for d := res.Data; len(d) >= 5; d = d[5:] {
		if d[0] > 0 {
			line, col = line+d[0], 0
		}
		col += d[1]
		byteCol, byteLen := col, d[2]
		if u16 && line >= 0 && line < len(lines) {
			byteCol = utf16ToByteCol(lines[line], col)
			byteLen = utf16ToByteCol(lines[line], col+d[2]) - byteCol
		}
		t := Token{Line: line, Col: byteCol, Len: byteLen}
		if d[3] < len(types) {
			t.Type = types[d[3]]
		}
		for i, m := range mods {
			if d[4]>>i&1 != 0 {
				t.Mods = append(t.Mods, m)
			}
		}
		out = append(out, t)
	}
	return out, nil
}

// Call is a function that calls another, or is called.
type Call struct {
	Name  string
	At    Location // the name of the function where it is declared
	Sites []Range  // the calls, in the file of the function that calls
}

type wireItem struct {
	Name           string          `json:"name"`
	URI            string          `json:"uri"`
	SelectionRange Range           `json:"selectionRange"`
	raw            json.RawMessage // to be handed back as it is
}

func (w *wireItem) UnmarshalJSON(b []byte) error {
	type plain wireItem
	if err := json.Unmarshal(b, (*plain)(w)); err != nil {
		return err
	}
	w.raw = append(json.RawMessage(nil), b...)
	return nil
}

func (c *Client) itemLocation(linesOf func(string) []string, w wireItem) Location {
	p := fromURI(w.URI)
	return Location{Path: p, Range: c.inBytes(linesOf(p), w.SelectionRange)}
}

// Calls returns what calls the function at a position, or around it, and what that calls.
func (c *Client) Calls(ctx context.Context, files Files, path string, p Position) (target Call, callers, callees []Call, err error) {
	if err = c.waitReady(ctx); err != nil {
		return
	}
	var items []wireItem
	if err = c.call(ctx, files, "textDocument/prepareCallHierarchy", c.at(files, path, p), &items); err != nil {
		return
	}
	if len(items) == 0 {
		// The cursor is on something else: take the function that it is in.
		if p, err = c.around(ctx, files, path, p); err != nil {
			return
		}
		if err = c.call(ctx, files, "textDocument/prepareCallHierarchy", c.at(files, path, p), &items); err != nil {
			return
		}
		if len(items) == 0 {
			return target, nil, nil, errors.New("there is no function here")
		}
	}
	linesOf := c.linesFor(files)
	targetLoc := c.itemLocation(linesOf, items[0])
	target = Call{Name: items[0].Name, At: targetLoc}
	var in []struct {
		From       wireItem
		FromRanges []Range
	}
	if err = c.call(ctx, files, "callHierarchy/incomingCalls", map[string]any{"item": items[0].raw}, &in); err != nil {
		return
	}
	for _, x := range in {
		loc := c.itemLocation(linesOf, x.From)
		sites := make([]Range, len(x.FromRanges))
		fromLines := linesOf(loc.Path)
		for i, r := range x.FromRanges {
			sites[i] = c.inBytes(fromLines, r)
		}
		callers = append(callers, Call{x.From.Name, loc, sites})
	}
	var out []struct {
		To         wireItem
		FromRanges []Range
	}
	if c.call(ctx, files, "callHierarchy/outgoingCalls", map[string]any{"item": items[0].raw}, &out) != nil {
		// clangd can do it since its version 20.
		callees, err = c.calleesOf(ctx, files, targetLoc)
		return
	}
	callerLines := linesOf(targetLoc.Path)
	for _, x := range out {
		loc := c.itemLocation(linesOf, x.To)
		sites := make([]Range, len(x.FromRanges))
		for i, r := range x.FromRanges {
			sites[i] = c.inBytes(callerLines, r)
		}
		callees = append(callees, Call{x.To.Name, loc, sites})
	}
	return
}

// maxCallees bounds what is asked one by one.
const maxCallees = 200

// calleesOf finds what a function calls by the names of functions in it, for a server that does not
// tell. One that is only mentioned, such as a callback, is taken for one that is called.
func (c *Client) calleesOf(ctx context.Context, files Files, fn Location) ([]Call, error) {
	body, _, err := c.functionAt(ctx, files, fn.Path, fn.Range.Start)
	if err != nil {
		return nil, err
	}
	toks, err := c.Tokens(ctx, files, fn.Path)
	if err != nil {
		return nil, err
	}
	lines := c.linesFor(files)(fn.Path)
	var out []Call
	known := make(map[string]int)
	for _, t := range toks {
		at := Position{Line: t.Line, Col: t.Col}
		if t.Type != "function" && t.Type != "method" || before(at, body.Start) || !before(at, body.End) || at == fn.Range.Start ||
			t.Line >= len(lines) || t.Col+t.Len > len(lines[t.Line]) {
			continue
		}
		name := lines[t.Line][t.Col : t.Col+t.Len]
		site := Range{Start: at, End: Position{Line: t.Line, Col: t.Col + t.Len}}
		if i, ok := known[name]; ok {
			out[i].Sites = append(out[i].Sites, site)
			continue
		}
		if len(out) == maxCallees {
			break
		}
		where, err := c.Definition(ctx, files, fn.Path, at)
		if err != nil {
			return nil, err
		}
		if len(where) > 0 {
			known[name] = len(out)
			out = append(out, Call{Name: name, At: where[0], Sites: []Range{site}})
		}
	}
	return out, nil
}

func before(a, b Position) bool { return a.Line < b.Line || a.Line == b.Line && a.Col < b.Col }

// around returns where the name of the function is that a position is in.
func (c *Client) around(ctx context.Context, files Files, path string, p Position) (Position, error) {
	_, name, err := c.functionAt(ctx, files, path, p)
	if err != nil {
		return p, err
	}
	return name.Start, nil
}

// functionAt finds the function that a position is in, and its name.
func (c *Client) functionAt(ctx context.Context, files Files, path string, p Position) (whole, name Range, err error) {
	var list []struct {
		Kind                  int
		Range, SelectionRange Range
	}
	err = c.call(ctx, files, "textDocument/documentSymbol", map[string]any{"textDocument": map[string]any{"uri": toURI(path)}}, &list)
	if err != nil {
		return whole, name, err
	}
	lines := c.linesFor(files)(path)
	for _, s := range list {
		if s.Kind == 12 && s.Range.Start.Line <= p.Line && p.Line <= s.Range.End.Line {
			return c.inBytes(lines, s.Range), c.inBytes(lines, s.SelectionRange), nil
		}
	}
	return whole, name, errors.New("there is no function here")
}

// Diagnostic is something that is wrong with a file.
type Diagnostic struct {
	Range    Range           `json:"range"`
	Severity int             `json:"severity"` // 1 is an error, 2 a warning
	Code     json.RawMessage `json:"code"`
	Source   string          `json:"source"`
	Message  string          `json:"message"`
	Actions  []Action        `json:"codeActions"`

	wire json.RawMessage // as the server wrote it, to tell it which one is meant
}

func (d *Diagnostic) UnmarshalJSON(b []byte) error {
	type plain Diagnostic
	if err := json.Unmarshal(b, (*plain)(d)); err != nil {
		return err
	}
	d.wire = append(json.RawMessage(nil), b...)
	return nil
}

// Diagnostics returns what is wrong with a file, and the content that is true of. It fails if that
// is not known.
func (c *Client) Diagnostics(path string) (list []Diagnostic, content string, ok bool) {
	c.mu.Lock()
	f, have := c.found[path]
	t, open := c.texts[path]
	u16 := c.utf16
	if !have || !open || f.version != t.version {
		c.mu.Unlock()
		return nil, "", false
	}
	raw := append([]Diagnostic(nil), f.list...)
	content = t.content
	c.mu.Unlock()
	if !u16 {
		return raw, content, true
	}
	files := Files{path: content}
	lines := strings.Split(content, "\n")
	for i := range raw {
		raw[i].Range = c.inBytes(lines, raw[i].Range)
		if len(raw[i].Actions) > 0 {
			actions := make([]Action, len(raw[i].Actions))
			for j, a := range raw[i].Actions {
				actions[j] = a
				actions[j].Edit = c.workspaceEditInBytes(files, a.Edit)
			}
			raw[i].Actions = actions
		}
	}
	return raw, content, true
}

// Action is a change that the server can make.
type Action struct {
	Title   string          `json:"title"`
	Kind    string          `json:"kind"`
	Edit    *WorkspaceEdit  `json:"edit"`
	Command json.RawMessage `json:"command"`
}

// Tweak returns the name by which clangd knows a refactoring, or "".
func (a Action) Tweak() string {
	var cmd struct{ Arguments []struct{ TweakID string } }
	if json.Unmarshal(a.Command, &cmd) != nil || len(cmd.Arguments) == 0 {
		return ""
	}
	return cmd.Arguments[0].TweakID
}

// Actions returns the refactorings that a part of a file can undergo.
func (c *Client) Actions(ctx context.Context, files Files, path string, r Range) ([]Action, error) {
	if err := c.waitReady(ctx); err != nil {
		return nil, err
	}
	lines := c.linesFor(files)(path)
	var list []Action
	err := c.call(ctx, files, "textDocument/codeAction", map[string]any{
		"textDocument": map[string]any{"uri": toURI(path)}, "range": c.rangeToWire(lines, r),
		"context": map[string]any{"diagnostics": []any{}}}, &list)
	if c.isUTF16() {
		for i := range list {
			list[i].Edit = c.workspaceEditInBytes(files, list[i].Edit)
		}
	}
	return list, err
}

// Run returns the edits that an action makes, by path.
func (c *Client) Run(ctx context.Context, files Files, a Action) (map[string][]TextEdit, error) {
	if a.Edit != nil {
		return a.Edit.ByPath(), nil
	}
	c.applyMu.Lock()
	defer c.applyMu.Unlock()
	c.mu.Lock()
	c.applied = nil
	c.mu.Unlock()
	var result any
	if err := c.call(ctx, files, "workspace/executeCommand", a.Command, &result); err != nil {
		return nil, err
	}
	c.mu.Lock()
	raw := c.applied
	c.mu.Unlock()
	if raw == nil {
		return nil, errors.New("there is nothing to change")
	}
	out := c.workspaceEditInBytes(files, raw).ByPath()
	if len(out) == 0 {
		return nil, errors.New("there is nothing to change")
	}
	return out, nil
}
