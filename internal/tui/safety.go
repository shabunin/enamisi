package tui

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/platform"
)

// maxPanicBurst is how many internal errors within a few seconds end the session instead of looping.
const maxPanicBurst = 6

// Guard runs fn on the UI thread and turns a panic into a status message, after storing unsaved work.
func (a *App) Guard(what string, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			a.handlePanic(what, r, debug.Stack())
		}
	}()
	fn()
}

// PanicCount reports how many internal errors were recovered (tests assert it stays zero).
func (a *App) PanicCount() int { return a.panicCount }

func (a *App) handlePanic(what string, r any, stack []byte) {
	// Nothing below may panic again out of this handler.
	defer func() {
		if r2 := recover(); r2 != nil {
			a.InIDE = false
		}
	}()
	now := time.Now()
	if now.Sub(a.lastPanic) > 5*time.Second {
		a.panicBurst = 0
	}
	a.lastPanic = now
	a.panicCount++
	a.panicBurst++

	logPath := writeCrashLog(what, r, stack)
	a.WriteRecovery()
	a.Overlay = OverlayNone
	a.PendingLeader = ""
	a.VimpPrefix = ""
	if a.Vim != nil {
		a.Vim.ClearPending()
		a.Vim.Mode = editor.VimNormal
		a.VimMode = editor.VimNormal
	}
	for _, b := range a.Buffers {
		if b != nil {
			b.Anchor = nil
			b.Clamp()
		}
	}
	a.prevCanvasValid = false
	a.StatusMsg = fmt.Sprintf("Internal error in %s (recovered, log: %s)", what, logPath)
	if a.panicBurst >= maxPanicBurst {
		a.FatalMsg = fmt.Sprintf("enamisi stopped after repeated internal errors: %v\nLog: %s\nUnsaved files were stored; reopen them and run :recover.", r, logPath)
		a.InIDE = false
	}
}

// cacheDir is where what the editor keeps for itself is: copies of what is not saved, and what is
// known of each project. As for the other caches, XDG_CACHE_HOME wins on every system, which also
// keeps the tests out of the user's own.
func cacheDir(sub string) string {
	base := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME"))
	if base == "" {
		base, _ = os.UserCacheDir()
	}
	if base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "enamisi", sub)
}

func writeCrashLog(what string, r any, stack []byte) string {
	dir := cacheDir("")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "unavailable"
	}
	p := filepath.Join(dir, "crash.log")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return "unavailable"
	}
	defer f.Close()
	_, _ = fmt.Fprintf(f, "=== %s · %s · %v\n%s\n", time.Now().Format(time.RFC3339), what, r, stack)
	return p
}

// background runs fn in a goroutine whose panic is reported instead of killing the program.
func (a *App) background(what string, fn func()) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				logPath := writeCrashLog(what, r, debug.Stack())
				a.PostAsync(func() {
					a.panicCount++
					a.StatusMsg = fmt.Sprintf("Internal error in %s (log: %s)", what, logPath)
					a.Render()
				})
			}
		}()
		fn()
	}()
}

// PostAsync enqueues a UI-thread callback from any goroutine. Callbacks are never dropped and keep
// their order: when the channel is full they wait in an overflow list drained by one goroutine.
func (a *App) PostAsync(fn func()) {
	if fn == nil || a.Events == nil {
		return
	}
	a.eventsMu.Lock()
	defer a.eventsMu.Unlock()
	if !a.eventsDraining {
		select {
		case a.Events <- fn:
			return
		default:
		}
		a.eventsDraining = true
		go a.drainEvents()
	}
	a.eventsOverflow = append(a.eventsOverflow, fn)
}

func (a *App) drainEvents() {
	for {
		a.eventsMu.Lock()
		batch := a.eventsOverflow
		a.eventsOverflow = nil
		if len(batch) == 0 {
			a.eventsDraining = false
			a.eventsMu.Unlock()
			return
		}
		a.eventsMu.Unlock()
		for _, fn := range batch {
			a.Events <- fn
		}
	}
}

// --- Crash recovery of unsaved buffers ---

type recoveryFile struct {
	Path    string    `json:"path"`
	PID     int       `json:"pid"`
	Time    time.Time `json:"time"`
	Content string    `json:"content"`
}

func recoveryPath(fp string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(fp)))
	return filepath.Join(cacheDir("recovery"), hex.EncodeToString(sum[:12])+".json")
}

// bigRecovery is the size from which a recovery copy is written in the background: to encode
// and write megabytes takes longer than a key should wait.
const bigRecovery = 1 << 20

// WriteRecovery stores every unsaved buffer outside the project so that a crash or a closed
// terminal cannot lose it, and returns when they are stored. It is cheap to call repeatedly:
// unchanged buffers are skipped.
func (a *App) WriteRecovery() { a.writeRecovery(false) }

// WriteRecoverySoon is WriteRecovery for while the editor is in use: the copy of a large buffer
// is written in the background.
func (a *App) WriteRecoverySoon() { a.writeRecovery(true) }

func (a *App) writeRecovery(soon bool) {
	if a.FS == nil || !a.FS.IsOS() {
		return
	}
	if a.recovered == nil {
		a.recovered = make(map[string]string)
	}
	for fp, b := range a.Buffers {
		if b == nil || b.LoadErr != "" {
			continue
		}
		last, stored := a.recovered[fp]
		if !b.Dirty {
			if stored {
				a.dropRecovery(fp)
			}
			continue
		}
		content := b.Content()
		if stored && content == last {
			continue
		}
		a.recSeq++
		seq := a.recSeq
		if !soon || len(content) < bigRecovery {
			if a.storeRecovery(fp, content, seq) {
				a.recovered[fp] = content
			}
			continue
		}
		if a.recBusy[fp] {
			continue // the one before is still being written; the next tick has this one
		}
		if a.recBusy == nil {
			a.recBusy = make(map[string]bool)
		}
		a.recBusy[fp] = true
		a.background("recovery copy", func() {
			ok := a.storeRecovery(fp, content, seq)
			a.PostAsync(func() {
				delete(a.recBusy, fp)
				if !ok {
					return
				}
				a.recMu.Lock()
				stale := a.recDropped[fp] > seq || a.recWritten[fp] > seq
				a.recMu.Unlock()
				if stale {
					return
				}
				a.recovered[fp] = content
				if b := a.Buffers[fp]; b == nil || !b.Dirty {
					a.dropRecovery(fp) // saved or closed meanwhile
				}
			})
		})
	}
}

// storeRecovery writes one recovery copy, unless a newer one of the file was written or the
// file was saved since the copy was taken. It is safe to call from any goroutine.
func (a *App) storeRecovery(fp, content string, seq uint64) bool {
	data, err := json.Marshal(recoveryFile{Path: fp, PID: os.Getpid(), Time: time.Now(), Content: content})
	if err != nil {
		return false
	}
	a.recMu.Lock()
	defer a.recMu.Unlock()
	if a.recWritten[fp] > seq || a.recDropped[fp] > seq {
		return false
	}
	p := recoveryPath(fp)
	if os.MkdirAll(filepath.Dir(p), 0o700) != nil {
		return false
	}
	tmp := fmt.Sprintf("%s.%d.tmp", p, os.Getpid())
	if os.WriteFile(tmp, data, 0o600) != nil || os.Rename(tmp, p) != nil {
		return false
	}
	if a.recWritten == nil {
		a.recWritten = make(map[string]uint64)
	}
	a.recWritten[fp] = seq
	return true
}

// dropRecovery forgets this session's recovery copy of fp. A copy that is being written in the
// background is older than this, and is not kept.
func (a *App) dropRecovery(fp string) {
	a.recMu.Lock()
	defer a.recMu.Unlock()
	a.recSeq++
	if a.recDropped == nil {
		a.recDropped = make(map[string]uint64)
	}
	a.recDropped[fp] = a.recSeq
	// Only a copy of this session: the file of another one that runs is its own.
	_, written := a.recWritten[fp]
	if _, ok := a.recovered[fp]; ok || written {
		delete(a.recovered, fp)
		delete(a.recWritten, fp)
		_ = os.Remove(recoveryPath(fp))
	}
}

// noteRecovery checks, when a file is opened, whether an earlier session left unsaved work behind.
func (a *App) noteRecovery(b *editor.Buffer) {
	if a.FS == nil || !a.FS.IsOS() {
		return
	}
	p := recoveryPath(b.FilePath)
	data, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var rec recoveryFile
	if json.Unmarshal(data, &rec) != nil || rec.Path != b.FilePath {
		return
	}
	if rec.PID != os.Getpid() && platform.ProcessAlive(rec.PID) {
		return // another running instance owns it
	}
	_ = os.Remove(p)
	if rec.Content == b.Content() {
		return
	}
	if a.pendingRecovery == nil {
		a.pendingRecovery = make(map[string]recoveryFile)
	}
	a.pendingRecovery[b.FilePath] = rec
	// Local history keeps it even if the user ignores the prompt.
	a.recordLocalHistory(b.FilePath, "recovered", rec.Content)
}

// announceRecovery tells the user about unsaved work found for the active file.
func (a *App) announceRecovery() {
	if rec, ok := a.pendingRecovery[a.ActiveFile]; ok {
		a.StatusMsg = fmt.Sprintf("Unsaved changes to %s from %s were found", filepath.Base(a.ActiveFile), rec.Time.Format("Jan 2 15:04"))
		a.tip("RECOVER", ":recover", "Restore Them")
	}
}

// recoverActive implements `:recover`.
func (a *App) recoverActive() {
	buf := a.ActiveBuffer()
	rec, ok := a.pendingRecovery[a.ActiveFile]
	if buf == nil || !ok {
		a.StatusMsg = "No unsaved changes to recover for this file (see :history)"
		return
	}
	delete(a.pendingRecovery, a.ActiveFile)
	buf.ReplaceAll(rec.Content)
	a.reanalyzeActive()
	a.StatusMsg = "Recovered unsaved changes"
	a.tip("RECOVERED", "u", "Undo", ":w", "Keep Them")
}
