package tui

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"charm-ide/internal/analysis"
	"charm-ide/internal/editor"
	"charm-ide/internal/fs"
	"charm-ide/internal/platform"
)

// unsavedBuffers returns the content of every open buffer that differs from its file on disk.
func (a *App) unsavedBuffers() map[string]string {
	var out map[string]string
	for fp, b := range a.Buffers {
		if b == nil || !b.Dirty || b.LoadErr != "" {
			continue
		}
		if out == nil {
			out = make(map[string]string)
		}
		out[fp] = b.Content()
	}
	return out
}

// sem returns the semantic layer as of now: the project on disk with the unsaved buffers.
func (a *App) sem() analysis.Sem {
	return analysis.Sem{FS: a.FS, Root: a.ProjectRoot, Index: a.Index, Unsaved: a.unsavedBuffers()}
}

// semDecor is what the type checker adds to the picture of a file: what each name is, and the
// types that declarations leave out.
type semDecor struct {
	tokens map[int][]analysis.SemToken
	hints  map[int]string
}

// refreshSemDecor recomputes the semantic highlighting and type hints of fp. It never waits for
// packages to load; until they are, the file keeps what it had.
func (a *App) refreshSemDecor(fp, src string) {
	if !a.Settings.SemanticHighlight && !a.Settings.InlayHints {
		delete(a.SemDecor, fp)
		return
	}
	if d, ok := computeSemDecor(a.sem(), fp, src); ok {
		a.setSemDecor(fp, d)
	}
}

func computeSemDecor(sem analysis.Sem, fp, src string) (*semDecor, bool) {
	tokens, ok := sem.SemanticTokens(fp, src)
	if !ok {
		return nil, false
	}
	d := &semDecor{tokens: tokens, hints: make(map[int]string)}
	for _, h := range sem.InlayHints(fp, src) {
		d.hints[h.Line] = h.Text
	}
	return d, true
}

func (a *App) setSemDecor(fp string, d *semDecor) {
	if a.SemDecor == nil {
		a.SemDecor = make(map[string]*semDecor)
	}
	a.SemDecor[fp] = d
}

// semTokensFor returns the classified names of a line, if semantic highlighting is on.
func (a *App) semTokensFor(fp string, line int) []analysis.SemToken {
	if !a.Settings.SemanticHighlight {
		return nil
	}
	if d := a.SemDecor[fp]; d != nil {
		return d.tokens[line]
	}
	return nil
}

// inlayHintFor returns the dimmed text shown after a line: the types of what it declares.
func (a *App) inlayHintFor(fp string, line int, lineText string) string {
	if !a.Settings.InlayHints {
		return ""
	}
	d := a.SemDecor[fp]
	if d == nil {
		return ""
	}
	h := d.hints[line]
	if h == "" {
		return ""
	}
	// The hints are for the text they were computed from; a line that changed since must still
	// declare the first name they speak of.
	name, _, _ := strings.Cut(h, " ")
	if !strings.Contains(lineText, name) {
		return ""
	}
	return "\x1b[38;5;240m  ‣ " + h + "\x1b[0m"
}

// --- Signature help ---

// insideCall reports whether the cursor may be between the parentheses of a call, looking at
// the current line and a few before it. It only spares the type checker pointless questions.
func insideCall(buf *editor.Buffer) bool {
	depth := 0
	for l := buf.Cursor.Line; l >= 0 && l >= buf.Cursor.Line-8; l-- {
		line := buf.Lines[l]
		if l == buf.Cursor.Line {
			line = line[:minInt(buf.Cursor.Col, len(line))]
		}
		for i := len(line) - 1; i >= 0; i-- {
			switch line[i] {
			case ')':
				depth++
			case '(':
				if depth == 0 {
					return true
				}
				depth--
			}
		}
	}
	return false
}

// signatureTip returns the signature of the call being written, while inserting text.
func (a *App) signatureTip() *analysis.SignatureInfo {
	buf := a.ActiveBuffer()
	if buf == nil || a.Vim == nil || a.Vim.Mode != editor.VimInsert || a.Focus != "editor" ||
		(a.Overlay != OverlayNone && a.Overlay != OverlayComplete) ||
		analysis.DetectLang(buf.FilePath) != analysis.LangGo ||
		buf.Cursor.Line < 0 || buf.Cursor.Line >= len(buf.Lines) || !insideCall(buf) {
		a.sigKey, a.sigInfo = "", nil
		return nil
	}
	key := fmt.Sprintf("%s|%d|%d|%d|%s", buf.FilePath, buf.Cursor.Line, buf.Cursor.Col, len(buf.Lines), buf.Lines[buf.Cursor.Line])
	if key != a.sigKey {
		a.sigKey = key
		a.sigInfo = a.sem().SignatureHelp(buf.FilePath, buf.Content(), buf.Cursor.Line, buf.Cursor.Col)
	}
	return a.sigInfo
}

// renderSignatureTip formats the tip, with the parameter being written set off.
func renderSignatureTip(sig *analysis.SignatureInfo, maxW int) string {
	label := sig.Label
	lo, hi := -1, -1
	if sig.Active >= 0 && sig.Active < len(sig.Spans) {
		lo, hi = sig.Spans[sig.Active][0], sig.Spans[sig.Active][1]
	}
	const base, active = "\x1b[48;5;237;38;5;250m", "\x1b[1;48;5;237;38;5;220m"
	var b strings.Builder
	b.WriteString(base + " ")
	if lo >= 0 && hi <= len(label) && lo < hi {
		b.WriteString(label[:lo] + active + label[lo:hi] + "\x1b[0m" + base + label[hi:])
	} else {
		b.WriteString(label)
	}
	b.WriteString(" \x1b[0m")
	return FitANSI(b.String(), maxW)
}

// signatureTipPlacement returns where the tip goes: on the row above the cursor, starting at the
// call if it fits, or below when the cursor is on the first row.
func (a *App) signatureTipPlacement(sig *analysis.SignatureInfo) (x, y, w int, ok bool) {
	buf := a.ActiveBuffer()
	if buf == nil {
		return 0, 0, 0, false
	}
	r := a.Layout.EditorRect
	gutter := 8
	if win := a.activeWindow(); win != nil && win.Rect.W > 0 && !a.ZenMode {
		r = win.Rect
	}
	line := buf.Lines[buf.Cursor.Line][:minInt(buf.Cursor.Col, len(buf.Lines[buf.Cursor.Line]))]
	line = strings.ReplaceAll(line, "\t", strings.Repeat(" ", maxInt(1, a.Settings.TabWidth)))
	row := r.Y + 1 + buf.Cursor.Line - buf.ScrollTop
	y = row - 1
	if y <= r.Y {
		y = row + 1
	}
	if a.Overlay == OverlayComplete && y > row {
		return 0, 0, 0, false // the completion list is there
	}
	w = minInt(VisibleWidth(sig.Label)+2, maxInt(20, r.W-gutter-2))
	x = r.X + gutter + VisibleWidth(line) - buf.ScrollLeft - 2
	x = clampInt(x, r.X+gutter, maxInt(r.X+gutter, r.X+r.W-w-1))
	if y < 1 || y >= a.Rows-1 || w < 8 {
		return 0, 0, 0, false
	}
	return x, y, w, true
}

// --- Background inspections (go vet, modernize) ---

// vetResult is the findings of the analyzers for one file, and the text they are about.
type vetResult struct {
	src   string
	diags []analysis.Diagnostic
}

// withInspections adds the analyzers' findings to diags, unless the file changed since.
func (a *App) withInspections(fp string, diags []analysis.Diagnostic) []analysis.Diagnostic {
	v, ok := a.VetDiagnostics[fp]
	if !ok || len(v.diags) == 0 || !a.Settings.CodeInspections {
		return diags
	}
	if buf := a.Buffers[fp]; buf != nil && buf.Content() != v.src {
		return diags
	}
	return analysis.MergeDiagnostics(diags, v.diags)
}

// scheduleGoVet runs the analyzers on the package of fp in the background, shortly after the
// last request, and shows what they find.
func (a *App) scheduleGoVet(fp string) {
	if !a.Settings.CodeInspections || !a.Settings.LiveDiagnostics || analysis.DetectLang(fp) != analysis.LangGo || !a.FS.IsOS() {
		return
	}
	a.vetSeq++
	seq := a.vetSeq
	time.AfterFunc(400*time.Millisecond, func() {
		a.PostAsync(func() {
			if seq != a.vetSeq {
				return
			}
			fsys, root := a.FS, a.ProjectRoot
			unsaved := a.unsavedBuffers()
			src := a.readCurrentContent(fp)
			a.background("inspections", func() {
				found := analysis.AnalyzeGoVet(fsys, root, fp, src, unsaved)
				texts := make(map[string]string, len(found))
				for file := range found {
					if content, ok := unsaved[file]; ok {
						texts[file] = content
					} else if file == fp {
						texts[file] = src
					} else {
						texts[file], _ = fsys.ReadFile(file)
					}
				}
				a.PostAsync(func() {
					if seq != a.vetSeq {
						return
					}
					if a.VetDiagnostics == nil {
						a.VetDiagnostics = make(map[string]vetResult)
					}
					dir := path.Dir(fp)
					for file := range a.VetDiagnostics {
						if path.Dir(file) == dir {
							delete(a.VetDiagnostics, file)
						}
					}
					for file, diags := range found {
						a.VetDiagnostics[file] = vetResult{src: texts[file], diags: diags}
					}
					if a.Settings.LiveDiagnostics {
						for file := range found {
							a.Diagnostics[file] = a.withInspections(file, a.Diagnostics[file])
						}
					}
					a.Render()
				})
			})
		})
	})
}

// addImport adds an import of importPath to the Go buffer unless it has one, keeping the cursor
// on the same text. It reports whether the buffer changed.
func (a *App) addImport(buf *editor.Buffer, importPath string) bool {
	next, added := analysis.AddGoImport(buf.Content(), importPath)
	if !added {
		return false
	}
	lines := strings.Split(next, "\n")
	grown := len(lines) - len(buf.Lines)
	buf.Lines = lines
	buf.Cursor.Line += grown
	if buf.Anchor != nil {
		buf.Anchor.Line += grown
	}
	buf.ScrollTop += grown
	buf.Dirty = true
	return true
}

// watchProject starts watching the project for changes made by other programs: a checkout, a
// code generator, another editor. Where the platform cannot watch, such changes are noticed
// when the open files are polled and when the project is refreshed.
func (a *App) watchProject() {
	root := a.ProjectRoot
	if !a.watching || a.watchedRoot == root || a.FS == nil || !a.FS.IsOS() || root == "" {
		return
	}
	a.watcher.Close()
	a.watcher, a.watchedRoot = nil, root
	w, err := platform.Watch(root, func(dir string) bool {
		return strings.HasPrefix(path.Base(dir), ".") || fs.SkippedDir(dir)
	}, func(paths []string) {
		a.PostAsync(func() { a.onProjectChanged(root, paths) })
	})
	if err == nil {
		a.watcher = w
	}
}

// onProjectChanged takes in changes that the watcher reported. What the editor wrote itself is
// already known and costs nothing.
func (a *App) onProjectChanged(root string, paths []string) {
	if root != a.ProjectRoot {
		return
	}
	relevant := false
	for _, p := range paths {
		if buf := a.Buffers[p]; buf != nil && buf.LoadErr == "" {
			// An open file: reloaded below if it differs from what was loaded or saved.
			if raw, err := a.FS.ReadFile(p); err == nil && buf.DecodeEOL(raw) == buf.SavedContent() {
				continue
			}
		}
		base := path.Base(p)
		if analysis.IsSupportedSource(p) || analysis.IsHTTPFile(p) || base == "go.mod" || base == "go.work" || a.FS.IsDir(p) || !a.FS.Exists(p) {
			relevant = true
		}
	}
	changed := a.pollDiskChanges()
	if relevant {
		a.RefreshWorkspace()
		if a.ActiveFile != "" && a.Buffers[a.ActiveFile] != nil {
			a.reanalyzeActive()
		}
	}
	if (changed || relevant) && a.InIDE {
		a.Render()
	}
}

// completionKindBadge is the one-letter mark of what a completion candidate is.
func completionKindBadge(kind analysis.SymbolKind) string {
	letter, color := "v", "250"
	switch kind {
	case analysis.SymFunc:
		letter, color = "f", "117"
	case analysis.SymMethod:
		letter, color = "m", "117"
	case analysis.SymStruct, analysis.SymInterface, analysis.SymType:
		letter, color = "t", "81"
	case analysis.SymConst:
		letter, color = "c", "214"
	case analysis.SymField:
		letter, color = "·", "222"
	case analysis.SymPackage:
		letter, color = "p", "209"
	}
	return "\x1b[38;5;" + color + "m" + letter + "\x1b[0m"
}

// refactoringTitles describes the type-aware refactorings in the Quick Actions menu. Those
// whose command ends with a space need an argument, which is then typed in the command line.
var refactoringTitles = map[string]struct{ title, detail, cmd string }{
	"fillstruct":        {"Fill in the missing fields (:fillstruct)", "Adds every field of the struct with its zero value", "fillstruct"},
	"inline":            {"Inline `%s` (:inline)", "Puts its value where it is used and removes the declaration", "inline"},
	"implement":         {"Implement an interface on `%s` (:implement io.Reader)", "Generates the methods that are missing", "implement "},
	"extract-interface": {"Extract an interface from `%s` (:extract-interface Name)", "Declares an interface with its exported methods", "extract-interface "},
	"move":              {"Move `%s` to another file (:move file.go)", "Takes the imports it needs along", "move "},
	"safe-delete":       {"Safe delete `%s` (:safe-delete)", "Deletes it only if nothing in the project uses it", "safe-delete"},
}

// refactoringActions returns the Quick Actions for the refactorings that apply at the cursor.
func (a *App) refactoringActions(buf *editor.Buffer) []analysis.CodeAction {
	if analysis.DetectLang(buf.FilePath) != analysis.LangGo {
		return nil
	}
	src := buf.Content()
	applicable := a.sem().RefactoringsAt(buf.FilePath, src, buf.Cursor.Line, buf.Cursor.Col)
	if len(applicable) == 0 {
		return nil
	}
	name := analysis.NameAt(src, buf.Cursor.Line, buf.Cursor.Col)
	var out []analysis.CodeAction
	for _, kind := range analysis.Refactorings {
		for _, have := range applicable {
			if have != kind {
				continue
			}
			t := refactoringTitles[kind]
			title := t.title
			if strings.Contains(title, "%s") {
				title = fmt.Sprintf(title, name)
			}
			out = append(out, analysis.CodeAction{
				ID: "go-" + kind, Title: title, Category: "Refactor", Detail: t.detail,
				Kind: analysis.ActionKindExCommand, Payload: t.cmd,
			})
		}
	}
	return out
}

// runRefactoring applies one of the type-aware Go refactorings at the cursor. The engine
// refuses a change after which the package would not compile, so nothing is half done.
func (a *App) runRefactoring(kind, arg string) {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	if a.isDebugMode() {
		a.StatusMsg = "DEBUG mode is read-only — Hold q / Esc for NORMAL mode"
		return
	}
	res, err := a.sem().Refactor(kind, buf.FilePath, buf.Content(), buf.Cursor.Line, buf.Cursor.Col, arg)
	if err != nil {
		var used *analysis.StillUsedError
		if errors.As(err, &used) && len(used.Refs) > 0 {
			a.showReferences(used.Name, used.Refs)
			a.StatusMsg = fmt.Sprintf("Not deleted: %s is still used in %d place(s) — Enter to jump", used.Name, len(used.Refs))
			return
		}
		a.StatusMsg = "Refused: " + err.Error()
		return
	}
	var failed error
	edits := make(map[string]string, len(res.Files))
	for fp, content := range res.Files {
		if !res.Created[fp] || a.Buffers[fp] != nil || a.FS.Exists(fp) {
			edits[fp] = content
			continue
		}
		if err := a.FS.WriteFile(fp, content); err != nil && failed == nil {
			failed = fmt.Errorf("%s: %s", path.Base(fp), errText(err))
		}
	}
	if err := a.applyFileEdits(edits, kind); err != nil && failed == nil {
		failed = err
	}
	buf.Clamp()
	a.RefreshWorkspace()
	a.reanalyzeActive()
	a.ensureBufVisible(buf)
	a.syncActiveWindowFromBuffer()
	if failed != nil {
		a.StatusMsg = "Incomplete: " + failed.Error()
		return
	}
	a.StatusMsg = res.Title
	if n := len(res.Files); n > 1 {
		a.StatusMsg += fmt.Sprintf(" (%d files)", n)
	}
}
