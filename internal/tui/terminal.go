package tui

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"charm-ide/internal/shell"
)

func (a *App) handleShellKey(raw string) {
	// Arrow up / down history
	if raw == "\x1b[A" {
		if len(a.Shell.History) > 0 {
			if a.ShellHistIdx == -1 {
				a.ShellHistIdx = len(a.Shell.History) - 1
			} else if a.ShellHistIdx > 0 {
				a.ShellHistIdx--
			}
			a.replaceShellLine(a.Shell.History[a.ShellHistIdx])
		}
		return
	}
	if raw == "\x1b[B" {
		if a.ShellHistIdx != -1 {
			if a.ShellHistIdx < len(a.Shell.History)-1 {
				a.ShellHistIdx++
				a.replaceShellLine(a.Shell.History[a.ShellHistIdx])
			} else {
				a.ShellHistIdx = -1
				a.replaceShellLine("")
			}
		}
		return
	}
	if strings.HasPrefix(raw, "\x1b") {
		return
	}

	for _, r := range raw {
		switch r {
		case '\r', '\n':
			a.write("\r\n")
			cmd := a.ShellLine
			a.ShellLine = ""
			a.ShellHistIdx = -1
			if strings.TrimSpace(cmd) == "" {
				a.write(a.Shell.Prompt())
				continue
			}
			res := a.Shell.Execute(cmd)
			if res.LaunchCharmIDE {
				a.EnterIDE(res.LaunchTarget)
				if a.CheckFirstStartDocScan() {
					a.Render()
				}
				return
			}
			if res.ClearScreen {
				a.write("\x1b[2J\x1b[H")
			} else if res.Output != "" {
				a.write(strings.ReplaceAll(res.Output, "\n", "\r\n"))
			}
			if res.FontAction != "" {
				if res.FontAction == "show" {
					a.write(fmt.Sprintf("Terminal font size: %dpx (use: font <9-32> | font + | font - | font reset)\r\n", a.FontSize))
				} else {
					next := a.SetTerminalFontSize(res.FontAction, res.FontSize)
					a.write(fmt.Sprintf("Terminal font size: %dpx\r\n", next))
				}
			}
			a.write(a.Shell.Prompt())

		case 127, 8: // Backspace
			if len(a.ShellLine) > 0 {
				runes := []rune(a.ShellLine)
				a.ShellLine = string(runes[:len(runes)-1])
				a.write("\b \b")
			}

		case '\t':
			completed, matches := a.Shell.Complete(a.ShellLine)
			if completed != a.ShellLine {
				a.replaceShellLine(completed)
			} else if len(matches) > 1 {
				a.write("\r\n" + strings.Join(matches, "  ") + "\r\n" + a.Shell.Prompt() + a.ShellLine)
			}

		default:
			if r >= 32 {
				a.ShellLine += string(r)
				a.write(string(r))
			}
		}
	}
}

func (a *App) replaceShellLine(next string) {
	oldLen := utf8.RuneCountInString(a.ShellLine)
	if oldLen > 0 {
		a.write(strings.Repeat("\b \b", oldLen))
	}
	a.ShellLine = next
	a.write(next)
}

func (a *App) appendTermLine(ln string) {
	a.TermLines = append(a.TermLines, ln)
	if len(a.TermLines) > 400 {
		a.TermLines = a.TermLines[len(a.TermLines)-400:]
	}
}

func (a *App) flushTermStream() {
	a.termStreamMu.Lock()
	pending := a.termPendingLines
	a.termPendingLines = nil
	a.termStreamMu.Unlock()
	if len(pending) == 0 {
		return
	}
	for _, ln := range pending {
		a.appendTermLine(ln)
	}
	a.Render()
}

// CancelEmbeddedTerm stops any running async command in the embedded terminal cleanly.
func (a *App) CancelEmbeddedTerm() {
	if a.TermCancel != nil {
		a.TermCancel()
	}
}

func (a *App) startEmbeddedTermCommand(cmd string) {
	cwd := a.TermShell.Cwd
	ctx, cancel := context.WithTimeout(context.Background(), shell.DefaultCommandTimeout)
	a.TermRunning = true
	a.TermRunningCmd = cmd
	a.TermStartedAt = time.Now()
	a.TermCancel = cancel
	a.TermSpinIdx = 0
	a.StatusMsg = fmt.Sprintf("Running: %s", cmd)

	doneCh := make(chan struct{})
	// Live elapsed spinner ticker while command executes so UI never appears stuck
	go func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-doneCh:
				return
			case <-ticker.C:
				a.PostAsync(func() {
					if !a.TermRunning {
						return
					}
					a.TermSpinIdx = (a.TermSpinIdx + 1) % len(docSpinnerFrames)
					a.Render()
				})
			}
		}
	}()

	go func() {
		defer close(doneCh)
		defer cancel()
		res := a.TermShell.ExecuteExternalStream(ctx, cwd, cmd, func(line string) {
			a.termStreamMu.Lock()
			a.termPendingLines = append(a.termPendingLines, line)
			a.termStreamMu.Unlock()
			a.PostAsync(func() {
				a.flushTermStream()
			})
		})
		a.PostAsync(func() {
			a.flushTermStream()
			a.TermRunning = false
			a.TermRunningCmd = ""
			a.TermCancel = nil
			switch {
			case res.Cancelled:
				a.StatusMsg = "Terminal command cancelled (^C)"
			case res.TimedOut:
				a.StatusMsg = "Terminal command timed out after 10m"
			case res.ExitErr != nil:
				a.StatusMsg = fmt.Sprintf("Terminal finished with error: %v", res.ExitErr)
			default:
				a.StatusMsg = fmt.Sprintf("Terminal finished: %s", cmd)
			}
			a.Render()
		})
	}()
}

func (a *App) handleEmbeddedTermKey(raw string) {
	if raw == "\x1b" {
		if a.MaximizedPanel == "bottom" {
			a.MaximizedPanel = ""
		}
		a.Focus = "editor"
		if a.TermRunning {
			a.StatusMsg = fmt.Sprintf("Focused Editor (Terminal still running: %s)", a.TermRunningCmd)
		} else {
			a.StatusMsg = "Focused Editor"
		}
		return
	}
	// Ctrl+C cancels a running command immediately or clears the current input line
	if raw == "\x03" {
		if a.TermRunning && a.TermCancel != nil {
			a.TermCancel()
			a.StatusMsg = "Cancelling terminal command (^C)..."
		} else {
			if a.TermLine != "" {
				a.appendTermLine(a.TermShell.Prompt() + a.TermLine + "^C")
				a.TermLine = ""
			}
			a.TermHistIdx = len(a.TermShell.History)
		}
		return
	}
	if a.TermRunning {
		// While running asynchronously, allow PgUp/PgDn scrollback without interrupting the process
		if raw == "\x1b[5~" {
			a.scrollFocusedPanel(-1)
		} else if raw == "\x1b[6~" {
			a.scrollFocusedPanel(1)
		}
		return
	}
	// Up / Down navigate command history
	if raw == "\x1b[A" {
		if len(a.TermShell.History) > 0 {
			if a.TermHistIdx <= 0 || a.TermHistIdx > len(a.TermShell.History) {
				a.TermHistIdx = len(a.TermShell.History)
			}
			if a.TermHistIdx > 0 {
				a.TermHistIdx--
				a.TermLine = a.TermShell.History[a.TermHistIdx]
			}
		}
		return
	}
	if raw == "\x1b[B" {
		if len(a.TermShell.History) > 0 {
			if a.TermHistIdx < len(a.TermShell.History)-1 {
				a.TermHistIdx++
				a.TermLine = a.TermShell.History[a.TermHistIdx]
			} else {
				a.TermHistIdx = len(a.TermShell.History)
				a.TermLine = ""
			}
		}
		return
	}
	// Tab path completion
	if raw == "\t" {
		completed, matches := a.TermShell.Complete(a.TermLine)
		if completed != a.TermLine {
			a.TermLine = completed
		} else if len(matches) > 1 {
			a.appendTermLine(strings.Join(matches, "  "))
		}
		return
	}
	// Ignore other escape sequences (arrows, etc.) so they don't inject junk characters
	if strings.HasPrefix(raw, "\x1b") {
		return
	}
	a.setBottomScrollOffset("terminal", 0)
	for _, r := range raw {
		switch r {
		case '\r', '\n':
			cmd := strings.TrimSpace(a.TermLine)
			a.TermLine = ""
			a.appendTermLine(a.TermShell.Prompt() + cmd)
			if cmd != "" {
				if res, handled := a.TermShell.ExecuteBuiltin(cmd); handled {
					a.TermHistIdx = len(a.TermShell.History)
					if res.LaunchCharmIDE {
						a.EnterIDE(res.LaunchTarget)
						return
					}
					if res.FontAction != "" {
						if res.FontAction == "show" {
							a.appendTermLine(fmt.Sprintf("Terminal font size: %dpx (usage: font <9-32> | + | - | reset)", a.FontSize))
						} else {
							next := a.SetTerminalFontSize(res.FontAction, res.FontSize)
							a.appendTermLine(fmt.Sprintf("Terminal font size: %dpx", next))
						}
					} else if res.ClearScreen {
						a.TermLines = nil
					} else if res.Output != "" {
						for _, ln := range strings.Split(strings.TrimRight(res.Output, "\n"), "\n") {
							a.appendTermLine(ln)
						}
					}
				} else {
					a.TermHistIdx = len(a.TermShell.History)
					a.startEmbeddedTermCommand(cmd)
				}
			}
		case 127, 8:
			if len(a.TermLine) > 0 {
				runes := []rune(a.TermLine)
				a.TermLine = string(runes[:len(runes)-1])
			}
		default:
			if r >= 32 {
				a.TermLine += string(r)
			}
		}
	}
}

func (a *App) renderEmbeddedTermBody(width, height int) []string {
	var out []string
	maxHist := maxInt(0, height-1)
	maxOff := maxInt(0, len(a.TermLines)-maxHist)
	off := clampInt(a.bottomScrollOffset("terminal"), 0, maxOff)
	a.setBottomScrollOffset("terminal", off)

	end := len(a.TermLines) - off
	start := maxInt(0, end-maxHist)
	if start < end {
		out = append(out, a.TermLines[start:end]...)
	}
	cursor := "\x1b[48;5;81;38;5;16m \x1b[0m"
	if a.TermRunning {
		spin := docSpinnerFrames[a.TermSpinIdx%len(docSpinnerFrames)]
		elapsed := int(time.Since(a.TermStartedAt).Seconds())
		out = append(out, fmt.Sprintf("\x1b[1;38;5;81m%s Running:\x1b[0m \x1b[38;5;252m%s\x1b[0m \x1b[38;5;245m%ds\x1b[0m", spin, a.TermRunningCmd, elapsed))
	} else if off > 0 {
		out = append(out, fmt.Sprintf("\x1b[38;5;214m[Scrollback -%d]\x1b[0m %s%s", off, a.TermShell.Prompt(), a.TermLine))
	} else {
		out = append(out, a.TermShell.Prompt()+a.TermLine+cursor)
	}
	_ = width
	return out
}
