package lsp

import (
	"context"
	"encoding/json"
	"errors"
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

func (w WorkspaceEdit) byPath() map[string][]TextEdit {
	out := make(map[string][]TextEdit, len(w.Changes))
	for uri, edits := range w.Changes {
		out[fromURI(uri)] = edits
	}
	for _, change := range w.DocumentChanges {
		if change.Kind == "" {
			path := fromURI(change.TextDocument.URI)
			out[path] = append(out[path], change.Edits...)
		}
	}
	return out
}

// only returns the edits of w if all that it changes is the text of the file at path.
func (w WorkspaceEdit) only(path string) ([]TextEdit, bool) {
	for _, change := range w.DocumentChanges {
		if change.Kind != "" {
			return nil, false
		}
	}
	by := w.byPath()
	edits, ok := by[path]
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

func at(path string, p Position) map[string]any {
	return map[string]any{"textDocument": map[string]any{"uri": toURI(path)}, "position": p}
}

func (c *Client) locations(ctx context.Context, files Files, method string, params any) ([]Location, error) {
	var list []wireLocation
	err := c.call(ctx, files, method, params, &list)
	var out []Location
	for _, l := range list {
		out = append(out, Location{Path: fromURI(l.URI), Range: l.Range, In: l.ContainerName})
	}
	return out, err
}

// Definition returns where what is at a position is defined, or on the definition where it is
// declared.
func (c *Client) Definition(ctx context.Context, files Files, path string, p Position) ([]Location, error) {
	return c.locations(ctx, files, "textDocument/definition", at(path, p))
}

// TypeDefinition returns where the type of what is at a position is defined.
func (c *Client) TypeDefinition(ctx context.Context, files Files, path string, p Position) ([]Location, error) {
	return c.locations(ctx, files, "textDocument/typeDefinition", at(path, p))
}

// References returns where what is at a position is used, with or without where it is declared.
func (c *Client) References(ctx context.Context, files Files, path string, p Position, declarations bool) ([]Location, error) {
	params := at(path, p)
	params["context"] = map[string]any{"includeDeclaration": declarations}
	return c.locations(ctx, files, "textDocument/references", params)
}

// Hover returns a description, in Markdown, of what is at a position.
func (c *Client) Hover(ctx context.Context, files Files, path string, p Position) (string, error) {
	var h struct{ Contents struct{ Value string } }
	err := c.call(ctx, files, "textDocument/hover", at(path, p), &h)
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
	var list struct{ Items []Completion }
	err := c.call(ctx, files, "textDocument/completion", at(path, p), &list)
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
	var h struct {
		Signatures []struct {
			Label         string
			Documentation struct{ Value string }
			Parameters    []struct{ Label string }
		}
		ActiveSignature, ActiveParameter int
	}
	if err := c.call(ctx, files, "textDocument/signatureHelp", at(path, p), &h); err != nil || len(h.Signatures) == 0 {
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
	types, mods := c.legend.types, c.legend.mods
	c.mu.Unlock()
	var out []Token
	line, col := 0, 0
	for d := res.Data; len(d) >= 5; d = d[5:] {
		if d[0] > 0 {
			line, col = line+d[0], 0
		}
		col += d[1]
		t := Token{Line: line, Col: col, Len: d[2]}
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

func (w wireItem) location() Location { return Location{Path: fromURI(w.URI), Range: w.SelectionRange} }

// Calls returns what calls the function at a position, or around it, and what that calls.
func (c *Client) Calls(ctx context.Context, files Files, path string, p Position) (target Call, callers, callees []Call, err error) {
	var items []wireItem
	if err = c.call(ctx, files, "textDocument/prepareCallHierarchy", at(path, p), &items); err != nil {
		return
	}
	if len(items) == 0 {
		// The cursor is on something else: take the function that it is in.
		if p, err = c.around(ctx, files, path, p); err != nil {
			return
		}
		if err = c.call(ctx, files, "textDocument/prepareCallHierarchy", at(path, p), &items); err != nil {
			return
		}
		if len(items) == 0 {
			return target, nil, nil, errors.New("there is no function here")
		}
	}
	target = Call{Name: items[0].Name, At: items[0].location()}
	var in []struct {
		From       wireItem
		FromRanges []Range
	}
	if err = c.call(ctx, files, "callHierarchy/incomingCalls", map[string]any{"item": items[0].raw}, &in); err != nil {
		return
	}
	for _, x := range in {
		callers = append(callers, Call{x.From.Name, x.From.location(), x.FromRanges})
	}
	var out []struct {
		To         wireItem
		FromRanges []Range
	}
	if err = c.call(ctx, files, "callHierarchy/outgoingCalls", map[string]any{"item": items[0].raw}, &out); err != nil {
		return
	}
	for _, x := range out {
		callees = append(callees, Call{x.To.Name, x.To.location(), x.FromRanges})
	}
	return
}

// around returns where the name of the function is that a position is in.
func (c *Client) around(ctx context.Context, files Files, path string, p Position) (Position, error) {
	var list []struct {
		Kind                  int
		Range, SelectionRange Range
	}
	err := c.call(ctx, files, "textDocument/documentSymbol", map[string]any{"textDocument": map[string]any{"uri": toURI(path)}}, &list)
	if err != nil {
		return p, err
	}
	for _, s := range list {
		if s.Kind == 12 && s.Range.Start.Line <= p.Line && p.Line <= s.Range.End.Line {
			return s.SelectionRange.Start, nil
		}
	}
	return p, errors.New("there is no function here")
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
	defer c.mu.Unlock()
	f, have := c.found[path]
	t, open := c.texts[path]
	if !have || !open || f.version != t.version {
		return nil, "", false
	}
	return f.list, t.content, true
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
	var list []Action
	err := c.call(ctx, files, "textDocument/codeAction", map[string]any{
		"textDocument": map[string]any{"uri": toURI(path)}, "range": r,
		"context": map[string]any{"diagnostics": []any{}}}, &list)
	return list, err
}

// Run returns the edits that an action makes, by path.
func (c *Client) Run(ctx context.Context, files Files, a Action) (map[string][]TextEdit, error) {
	if a.Edit != nil {
		return a.Edit.byPath(), nil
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
	defer c.mu.Unlock()
	if len(c.applied) == 0 {
		return nil, errors.New("there is nothing to change")
	}
	return c.applied, nil
}
