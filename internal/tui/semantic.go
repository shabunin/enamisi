package tui

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/platform"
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

// semLater is sem for the background: it returns what gives there the semantic layer as of now
// and the text of fp. The texts that are not joined yet are joined there, and not here, where
// a key may be waiting.
func (a *App) semLater(fp string) func() (analysis.Sem, string) {
	texts := make(map[string]func() string)
	for file, b := range a.Buffers {
		if b != nil && (file == fp || b.Dirty && b.LoadErr == "") {
			texts[file] = b.TextLater()
		}
	}
	dirty := a.Buffers[fp] != nil && a.Buffers[fp].Dirty && a.Buffers[fp].LoadErr == ""
	sem := analysis.Sem{FS: a.FS, Root: a.ProjectRoot, Index: a.Index}
	return func() (analysis.Sem, string) {
		src := ""
		for file, text := range texts {
			if file == fp {
				if src = text(); !dirty {
					continue
				}
			}
			if sem.Unsaved == nil {
				sem.Unsaved = make(map[string]string)
			}
			sem.Unsaved[file] = text()
		}
		return sem, src
	}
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

// UseClangd has clangd, if it is installed, answer questions about C.
func (a *App) UseClangd() {
	analysis.UseClangd(func(file string) { a.PostAsync(func() { a.showClangDiagnostics(file) }) })
	a.reanalyzeActive()
}

// UseJedi has Jedi, if it is installed, answer questions about Python.
func (a *App) UseJedi() {
	analysis.UseJedi()
	a.jediStarting = false
	// Jedi is started for the file that is open, now: what a Python file is asked next is
	// answered by it. The analysis below starts it only a moment after, when typing pauses.
	if buf := a.ActiveBuffer(); buf != nil && analysis.DetectLang(buf.FilePath) == analysis.LangPython {
		a.warmPython(buf.FilePath, buf.Content())
	}
	a.reanalyzeActive()
}

// warmPython starts Jedi, in the background, if it is not running.
func (a *App) warmPython(fp, src string) {
	if analysis.JediReady() || a.jediStarting {
		return
	}
	a.jediStarting = true
	a.jediSeq++
	seq, fsys, root := a.jediSeq, a.FS, a.ProjectRoot
	a.background("jedi", func() {
		analysis.WarmPython(fsys, root, fp, src)
		a.PostAsync(func() {
			if seq == a.jediSeq {
				a.jediStarting = false
			}
		})
	})
}

// refreshC asks clangd, in the background, about a C file that is being edited. What is wrong with
// the file it says when it has found out.
func (a *App) refreshC(fp string) {
	if a.FS == nil || !a.FS.IsOS() {
		return
	}
	a.cSeq++
	seq := a.cSeq
	time.AfterFunc(60*time.Millisecond, func() {
		a.PostAsync(func() {
			buf := a.Buffers[fp]
			if seq != a.cSeq || buf == nil {
				return
			}
			later, files := a.semLater(fp), a.Files // the text is joined where no key waits for it
			warm := !analysis.ClangdReady(a.ProjectRoot)
			a.background("clangd", func() {
				sem, src := later()
				sem.Wait = 30 * time.Second
				if warm {
					analysis.WarmC(sem.FS, sem.Root, files)
				}
				d, ok := computeSemDecor(sem, fp, src)
				a.PostAsync(func() {
					if ok && seq == a.cSeq {
						a.setSemDecor(fp, d)
						a.Render()
					}
				})
			})
		})
	})
}

// showClangDiagnostics shows what clangd has found wrong with a file. What it found is read, and
// what the compiler said of the same text looked for, in the background: to look for that, the
// text is hashed and the directories of the project are read for how the file is built. That
// was 1 ms of the interface in a file of 10,000 lines each time clangd answered, and 18 ms
// every two seconds in a project that is not in a repository.
func (a *App) showClangDiagnostics(fp string) {
	if a.Buffers[fp] == nil {
		return
	}
	if a.clangNews == nil {
		a.clangNews = make(map[string]uint64)
	}
	a.clangNews[fp]++
	seq, root, live := a.clangNews[fp], a.ProjectRoot, a.Settings.LiveDiagnostics
	a.background("clangd", func() {
		diags, src, ok := analysis.CDiagnostics(root, fp)
		if !ok {
			return
		}
		var known []analysis.Diagnostic
		shown := false
		if live {
			known, shown = analysis.LookupCachedNativeDiagnostics(fp, src)
		}
		a.PostAsync(func() {
			// Not what an answer that came before this one found, if this one is the slower.
			if buf := a.Buffers[fp]; seq != a.clangNews[fp] || buf == nil || !buf.TextIs(src) {
				return
			}
			if a.VetDiagnostics == nil {
				a.VetDiagnostics = make(map[string]vetResult)
			}
			a.VetDiagnostics[fp] = vetResult{src, diags}
			if shown && a.Settings.LiveDiagnostics {
				a.Diagnostics[fp] = a.withInspections(fp, a.withCompilerDiags(fp, known))
				a.Render()
			}
		})
	})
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

// callStart finds the bracket that opens the call the cursor is in, on its line or one of the
// few before it.
func callStart(buf *editor.Buffer) (at editor.Pos, ok bool) {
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
					return editor.Pos{Line: l, Col: i}, true
				}
				depth--
			}
		}
	}
	return at, false
}

// sigDelay is how long after a key the signature of the call being written is asked for, and
// sigTries how many times that long it waits for the text of the file.
const (
	sigDelay = 30 * time.Millisecond
	sigTries = 7
)

// signatureTip returns the signature of the call being written, while inserting text.
//
// It is asked for a moment after the key, and not if another key came, and it is worked out in
// the background. Until it is there, there is what was known of the call before. A key between
// the brackets of a call so costs what a key anywhere else does: in a Go file the package was
// checked for it at each key, 1.8 ms in a file of a thousand lines.
func (a *App) signatureTip() *analysis.SignatureInfo {
	buf := a.ActiveBuffer()
	lang := analysis.LangOther
	if buf != nil {
		lang = analysis.DetectLang(buf.FilePath)
	}
	if buf == nil || a.Vim == nil || a.Vim.Mode != editor.VimInsert || a.Focus != "editor" ||
		(a.Overlay != OverlayNone && a.Overlay != OverlayComplete) ||
		lang != analysis.LangGo && lang != analysis.LangC && lang != analysis.LangPython ||
		buf.Cursor.Line < 0 || buf.Cursor.Line >= len(buf.Lines) {
		a.sigKey, a.sigInfo = "", nil
		return nil
	}
	call, inCall := callStart(buf)
	if !inCall {
		a.sigKey, a.sigInfo = "", nil
		return nil
	}
	if call != a.sigCall || buf.FilePath != a.sigFile {
		a.sigCall, a.sigFile, a.sigInfo = call, buf.FilePath, nil // another call: not its signature
	}
	key := fmt.Sprintf("%s|%d|%d|%d|%s", buf.FilePath, buf.Cursor.Line, buf.Cursor.Col, len(buf.Lines), buf.Lines[buf.Cursor.Line])
	if key != a.sigKey {
		a.sigKey = key
		a.askSignatureIn(sigDelay, key, sigTries)
	}
	return a.sigInfo
}

// askSignatureIn asks for the signature of the call at the cursor after a delay, if the cursor
// is still where key says then.
//
// The text of the file is needed for it. Where the analysis of a file waits for a pause in
// typing, the lines are not joined at each key: they are when the pause comes, and until then
// the signature waits as well, for tries more delays. A hundred thousand lines were joined for
// it between two keys, and their package was checked in the background for each of them.
func (a *App) askSignatureIn(delay time.Duration, key string, tries int) {
	time.AfterFunc(delay, func() {
		a.PostAsync(func() {
			buf := a.ActiveBuffer()
			if key != a.sigKey || buf == nil {
				return
			}
			if a.sigBusy {
				a.sigAgain = true // one at a time: the one that is out answers for an older text
				return
			}
			if tries > 0 && !buf.ContentJoined() {
				a.askSignatureIn(sigDelay, key, tries-1)
				return
			}
			fp, at, later := buf.FilePath, buf.Cursor, a.semLater(buf.FilePath)
			a.sigBusy = true
			a.background("signature help", func() {
				sem, src := later()
				sig := sem.SignatureHelp(fp, src, at.Line, at.Col)
				a.PostAsync(func() {
					a.sigBusy = false
					if key == a.sigKey {
						a.sigInfo = sig
						a.Render()
					} else if a.sigAgain && a.sigKey != "" {
						a.askSignatureIn(0, a.sigKey, sigTries)
					}
					a.sigAgain = false
				})
			})
		})
	})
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
	row := r.Y + 1 + buf.RowOf(buf.ScrollTop, buf.Cursor.Line)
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
	diags = a.withModuleFindings(fp, diags)
	v, ok := a.VetDiagnostics[fp]
	if !ok || len(v.diags) == 0 || !a.Settings.CodeInspections {
		return diags
	}
	if buf := a.Buffers[fp]; buf != nil && !buf.TextIs(v.src) {
		return diags
	}
	if analysis.DetectLang(fp) == analysis.LangC {
		return analysis.MergeCDiagnostics(diags, v.diags)
	}
	return analysis.MergeDiagnostics(diags, v.diags)
}

// scheduleGoVet runs the analyzers on the package of fp in the background, shortly after the
// last request, and shows what they find.
func (a *App) scheduleGoVet(fp string) {
	a.scheduleModuleChecks(fp)
	goAsm := analysis.DetectLang(fp) == analysis.LangASM && analysis.KnownAsmSyntax(fp).Dialect == analysis.AsmGo
	if !a.Settings.CodeInspections || !a.Settings.LiveDiagnostics || analysis.DetectLang(fp) != analysis.LangGo && !goAsm || !a.FS.IsOS() {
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
			checks := analysis.GoChecks{Style: a.Settings.StyleInspections, Errors: a.Settings.UnhandledErrors}
			unsaved := a.unsavedBuffers()
			src := a.readCurrentContent(fp)
			gopls, goFiles := a.Settings.Gopls, []string(nil)
			if goAsm {
				gopls = analysis.GoplsOff
			}
			if gopls == analysis.GoplsLive {
				goFiles = a.goplsFiles()
			}
			a.background("inspections", func() {
				found := analysis.AnalyzeGoVet(fsys, root, fp, src, unsaved, checks)
				defer a.askGopls(gopls, root, fp, src, unsaved, goFiles, found[fp])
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
					if a.vetChecked == nil {
						a.vetChecked = make(map[string]string)
					}
					a.vetChecked[fp] = src
					dir := filepath.Dir(fp)
					for file := range a.VetDiagnostics {
						if filepath.Dir(file) == dir {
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

// askGopls adds what gopls finds in a file to what our analyzers found, if the user wants it. It
// takes longer than they do, so it comes after them. It is called in the background.
func (a *App) askGopls(mode, root, fp, src string, unsaved map[string]string, goFiles []string, ours []analysis.Diagnostic) {
	more := analysis.GoplsFindings(mode, root, fp, src, unsaved, goFiles, ours)
	if len(more) == 0 {
		return
	}
	a.PostAsync(func() {
		// It holds for the text it was asked about, whatever was asked since.
		v, ok := a.VetDiagnostics[fp]
		if ok && v.src != src || !ok && !a.textIs(fp, src) {
			return
		}
		diags := slices.DeleteFunc(slices.Clone(v.diags), func(d analysis.Diagnostic) bool { return strings.HasPrefix(d.Code, "GOPLS-") })
		if a.VetDiagnostics == nil {
			a.VetDiagnostics = make(map[string]vetResult)
		}
		a.VetDiagnostics[fp] = vetResult{src: src, diags: append(diags, more...)}
		if a.Settings.LiveDiagnostics {
			a.Diagnostics[fp] = a.withInspections(fp, a.Diagnostics[fp])
		}
		a.Render()
	})
}

// goplsFiles lists the files of the project that gopls reads, for it to be told which changed.
func (a *App) goplsFiles() []string {
	var out []string
	for _, fp := range a.Files {
		switch filepath.Base(fp) {
		case "go.mod", "go.sum", "go.work":
			out = append(out, fp)
		default:
			if strings.HasSuffix(fp, ".go") {
				out = append(out, fp)
			}
		}
	}
	return out
}

// inspectOnOpen runs the inspections on a file that is opened, unless they ran on what it holds.
func (a *App) inspectOnOpen(fp string) {
	if src, ok := a.vetChecked[fp]; ok && src == a.readCurrentContent(fp) {
		return
	}
	a.scheduleGoVet(fp)
}

// addImport adds an import of importPath to the Go buffer unless it has one, keeping the cursor
// on the same text. It reports whether the buffer changed.
func (a *App) addImport(buf *editor.Buffer, importPath string) bool {
	next, added := analysis.AddGoImport(buf.Content(), importPath)
	if added {
		a.replaceAbove(buf, next)
	}
	return added
}

// replaceAbove gives buf a content that differs only above the cursor, which stays on its line.
func (a *App) replaceAbove(buf *editor.Buffer, next string) {
	lines := strings.Split(next, "\n")
	grown := len(lines) - len(buf.Lines)
	buf.Lines = lines
	buf.Cursor.Line += grown
	if buf.Anchor != nil {
		buf.Anchor.Line += grown
	}
	buf.ScrollTop += grown
	buf.Dirty = true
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
		return strings.HasPrefix(filepath.Base(dir), ".") || fs.SkippedDir(dir)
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
		base := filepath.Base(p)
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
	case analysis.SymStruct, analysis.SymInterface, analysis.SymType, analysis.SymClass:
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
	"extract-function":  {"Extract a function (:extract-function name)", "Calls it in place of the selection, with what it needs as parameters", "extract-function "},
	"extract-variable":  {"Extract a variable (:extract-variable name)", "Gives the selected expression a name", "extract-variable "},
	"inline":            {"Inline `%s` (:inline)", "Puts its value where it is used and removes the declaration", "inline"},
	"signature":         {"Change the signature of `%s` (:signature)", "Changes the parameters, and all calls accordingly", "signature"},
	"implement":         {"Implement an interface on `%s` (:implement io.Reader)", "Generates the methods that are missing", "implement "},
	"extract-interface": {"Extract an interface from `%s` (:extract-interface Name)", "Declares an interface with its exported methods", "extract-interface "},
	"move":              {"Move `%s` to another file (:move file.go)", "Takes the imports it needs along", "move "},
	"safe-delete":       {"Safe delete `%s` (:safe-delete)", "Deletes it only if nothing in the project uses it", "safe-delete"},
}

// refactoringActions returns the Quick Actions for the refactorings that apply at the cursor.
func (a *App) refactoringActions(buf *editor.Buffer) []analysis.CodeAction {
	src := buf.Content()
	lang := analysis.DetectLang(buf.FilePath)
	switch lang {
	case analysis.LangGo, analysis.LangPython:
	case analysis.LangC:
		return a.sem().CActions(buf.FilePath, src, a.selectionOf(buf))
	default:
		return nil
	}
	var applicable []string
	if lang == analysis.LangPython {
		applicable = analysis.PythonRefactorings(src, a.selectionOf(buf))
	} else if buf.Anchor != nil {
		applicable = a.sem().ExtractionsAt(buf.FilePath, src, a.selectionOf(buf))
	} else {
		applicable = a.sem().RefactoringsAt(buf.FilePath, src, buf.Cursor.Line, buf.Cursor.Col)
	}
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
				ID: string(lang) + "-" + kind, Title: title, Category: "Refactor", Detail: t.detail,
				Kind: analysis.ActionKindExCommand, Payload: t.cmd,
			})
		}
	}
	return out
}

// runRefactoring applies one of the refactorings at the cursor. The engine
// refuses a change after which the program would not compile, so nothing is half done.
func (a *App) runRefactoring(kind, arg string) {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	if a.isDebugMode() {
		a.readOnlyInDebug()
		return
	}
	sem, fp, src, at, sel := a.sem(), buf.FilePath, buf.Content(), buf.Cursor, a.selectionOf(buf)
	var res analysis.RefactorResult
	a.soon("refactor", "Refactoring", func() (err error) {
		res, err = sem.Refactor(kind, fp, src, at.Line, at.Col, sel, arg)
		return err
	}, func(err error) {
		a.finishRefactoring(buf, kind, sel, res, err)
	})
}

// selectionOf returns what is selected in buf, or the place of the cursor.
func (a *App) selectionOf(buf *editor.Buffer) analysis.Selection {
	start, end, _ := a.selected(buf)
	return analysis.Selection{Line: start.Line, Col: start.Col, EndLine: end.Line, EndCol: end.Col}
}

// selected returns what is selected in buf, from its first character up to the one after its
// last. In VISUAL mode the character under the cursor is selected too, be it the only one, and
// in VISUAL LINE mode whole lines are. Without a selection both ends are the cursor.
//
// Every command that works on the selection is to read it here. Those that read the anchor and
// the cursor themselves took a VISUAL selection one character short: the actions for "helper",
// selected with viw or with the mouse, were those for "helpe".
func (a *App) selected(buf *editor.Buffer) (start, end editor.Pos, ok bool) {
	visual := editor.VimNormal
	if a.Vim != nil && buf == a.ActiveBuffer() && buf.Anchor != nil {
		visual = a.Vim.Mode
	}
	start, end, ok = buf.SelectionBounds()
	if !ok {
		start, end = buf.Cursor, buf.Cursor
		ok = visual == editor.VimVisual || visual == editor.VimVisualLine
	}
	if !ok || end.Line >= len(buf.Lines) {
		return start, end, ok
	}
	switch visual {
	case editor.VimVisual:
		end.Col = editor.StepColRight(buf.Lines[end.Line], end.Col, 1)
	case editor.VimVisualLine:
		start.Col, end.Col = 0, len(buf.Lines[end.Line])
	}
	return start, end, true
}

// textBetween returns the text of buf from one place up to another.
func textBetween(buf *editor.Buffer, start, end editor.Pos) string {
	if start.Line < 0 || end.Line >= len(buf.Lines) || end.Line < start.Line {
		return ""
	}
	cut := func(p editor.Pos) int { return min(max(p.Col, 0), len(buf.Lines[p.Line])) }
	if start.Line == end.Line {
		return buf.Lines[start.Line][cut(start):max(cut(start), cut(end))]
	}
	var out strings.Builder
	out.WriteString(buf.Lines[start.Line][cut(start):])
	for l := start.Line + 1; l < end.Line; l++ {
		out.WriteString("\n" + buf.Lines[l])
	}
	out.WriteString("\n" + buf.Lines[end.Line][:cut(end)])
	return out.String()
}

// extract implements `:extract-function` and `:extract-variable` for the selection. Without a name
// it asks for one in the command line.
func (a *App) extract(kind, name string) {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	lang := analysis.DetectLang(buf.FilePath)
	if lang != analysis.LangGo && lang != analysis.LangPython && (lang != analysis.LangC || kind != "extract-variable") {
		a.StatusMsg = "Refused: code can be extracted like this in Go and Python files"
		return
	}
	if buf.Anchor == nil {
		a.StatusMsg = "Select the code first (v or V)"
		return
	}
	if name == "" {
		a.openCommandLine(kind + " ")
		return
	}
	a.runRefactoring(kind, name)
}

// changeSignature implements `:signature`. Without parameters it puts the ones that the function
// has into the command line, to be changed there.
func (a *App) changeSignature(params string) {
	buf := a.ActiveBuffer()
	if buf == nil {
		return
	}
	if params != "" {
		a.runRefactoring("signature", params)
		return
	}
	params, err := a.sem().Parameters(buf.FilePath, buf.Content(), buf.Cursor.Line, buf.Cursor.Col)
	if err != nil {
		a.StatusMsg = "Refused: " + err.Error()
		return
	}
	a.openCommandLine("signature (" + params + ")")
	a.editCommandLine("\x1b[D") // into the parentheses
	a.StatusMsg = "Change the parameters; `= value` after a new one is what calls will pass for it"
}

// finishRefactoring applies what a refactoring of buf came up with.
func (a *App) finishRefactoring(buf *editor.Buffer, kind string, sel analysis.Selection, res analysis.RefactorResult, err error) {
	if err != nil {
		var used *analysis.StillUsedError
		if errors.As(err, &used) && len(used.Refs) > 0 {
			a.showReferences(used.Name, used.Refs)
			a.StatusMsg = fmt.Sprintf("Not deleted: %s is still used in %d place(s)", used.Name, len(used.Refs))
			a.tip("STILL USED", "Enter", "Go There")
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
			failed = fmt.Errorf("%s: %s", filepath.Base(fp), errText(err))
		}
	}
	selecting := buf.Anchor != nil
	if err := a.applyFileEdits(edits, kind); err != nil && failed == nil {
		failed = err
	}
	if selecting {
		a.clearVisualSelection(buf)
		buf.Cursor = editor.Pos{Line: sel.Line, Col: sel.Col}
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
	if len(res.Left) > 0 {
		a.StatusMsg += " — have a look at " + strings.Join(res.Left, ", ")
	}
}
