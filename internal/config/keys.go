package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

// The user's own shortcuts are in keys.json, beside config.json: for each mode, keys to press and
// what they do instead, which is other keys or a command. Every key of the editor can so be
// given another, or taken away. A project has no such file: what a key runs is the user's to say.
//
//	{
//	  "normal": { "<C-p>": "<Space>f", "H": "gT", "L": "gt", "<F5>": ":run" },
//	  "insert": { "jk": "<Esc>" },
//	  "window": { "<C-h>": "h", "<Tab>": "w" },
//	  "panel":  { "<C-e>": "<Esc>" },
//	  "global": { "<F2>": ":wm minimize" }
//	}
//
// The keys are written as in Vim: a character as it is, and <Space>, <CR>, <Esc>, <Tab>, <BS>,
// <Del>, <Up>, <PageUp>, <F1>..<F12>, <C-x> (Ctrl), <A-x> or <M-x> (Alt), <S-Tab>, <C-Up>,
// <lt> for <, by name. What is done is keys of the editor as it has them by itself, not those
// given here (as noremap), or a command when it starts with ":" (an <CR> at its end is left
// out); <Nop> or "" does nothing.

// KeyModes are the modes that keys are given in, and what each is.
var KeyModes = map[string]string{
	"normal":   "the editor, in NORMAL mode",
	"insert":   "the editor, while typing text",
	"visual":   "the editor, while selecting",
	"window":   "window mode (Space w)",
	"panel":    "a panel that has the focus: Project, Git, the tools, Tasks",
	"debug":    "DEBUG mode, while a program is debugged",
	"terminal": "the terminal, before the key goes to the program in it",
	"global":   "every mode but insert and terminal, where the mode itself gives no other",
}

// KeyBinding is one shortcut: the keys pressed, as the terminal sends them, and what they do.
type KeyBinding struct {
	Keys    []string // the keys pressed, one token each
	Do      []string // keys that the editor gets instead, one token each
	Command string   // or a command to run, without its ":"
	Source  string   // the keys as written in the file
}

// Keymap is the user's shortcuts by mode.
type Keymap map[string][]KeyBinding

// KeysPath is the user's file of shortcuts: keys.json, beside config.json.
func KeysPath() string { return filepath.Join(filepath.Dir(GlobalPath()), "keys.json") }

// LoadKeys reads the user's shortcuts. A file that is not there is no shortcuts; what cannot be
// read of one that is is told in the problems, one each, and left out.
func LoadKeys(path string) (Keymap, []string) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, []string{err.Error()}
	}
	return ParseKeymap(data)
}

// ParseKeymap reads shortcuts as keys.json has them.
func ParseKeymap(data []byte) (Keymap, []string) {
	if strings.TrimSpace(string(data)) == "" {
		return nil, nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, []string{"keys.json: " + err.Error()}
	}
	km := Keymap{}
	var problems []string
	modes := make([]string, 0, len(raw))
	for mode := range raw {
		modes = append(modes, mode)
	}
	sort.Strings(modes)
	for _, mode := range modes {
		if strings.HasPrefix(mode, "_") { // a note
			continue
		}
		if _, ok := KeyModes[mode]; !ok {
			problems = append(problems, fmt.Sprintf("keys.json: no mode is named %q (%s)", mode, strings.Join(keyModeNames(), ", ")))
			continue
		}
		var binds map[string]string
		if err := json.Unmarshal(raw[mode], &binds); err != nil {
			problems = append(problems, fmt.Sprintf("keys.json: %s: %v", mode, err))
			continue
		}
		lhs := make([]string, 0, len(binds))
		for k := range binds {
			lhs = append(lhs, k)
		}
		sort.Strings(lhs)
		for _, k := range lhs {
			b, err := ParseBinding(k, binds[k])
			if err != nil {
				problems = append(problems, fmt.Sprintf("keys.json: %s: %v", mode, err))
				continue
			}
			km[mode] = append(km[mode], b)
		}
	}
	return km, problems
}

func keyModeNames() []string {
	names := make([]string, 0, len(KeyModes))
	for m := range KeyModes {
		names = append(names, m)
	}
	sort.Strings(names)
	return names
}

// ParseBinding reads one shortcut: the keys, and what they do.
func ParseBinding(keys, do string) (KeyBinding, error) {
	b := KeyBinding{Source: keys}
	var err error
	if b.Keys, err = ParseKeys(keys); err != nil {
		return b, fmt.Errorf("%q: %v", keys, err)
	}
	if len(b.Keys) == 0 {
		return b, fmt.Errorf("%q names no key", keys)
	}
	switch d := strings.TrimSpace(do); {
	case d == "" || strings.EqualFold(d, "<Nop>"):
	case strings.HasPrefix(d, ":"):
		b.Command = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(d[1:], "<CR>"), "<cr>"))
		if b.Command == "" {
			return b, fmt.Errorf("%q: the command is empty", keys)
		}
	default:
		if b.Do, err = ParseKeys(do); err != nil {
			return b, fmt.Errorf("%q: what it does, %q: %v", keys, do, err)
		}
	}
	return b, nil
}

// named are the keys written by name, as the terminal sends them.
var named = map[string]string{
	"space": " ", "cr": "\r", "enter": "\r", "return": "\r", "esc": "\x1b", "tab": "\t",
	"bs": "\x7f", "backspace": "\x7f", "del": "\x1b[3~", "delete": "\x1b[3~", "insert": "\x1b[2~",
	"up": "\x1b[A", "down": "\x1b[B", "right": "\x1b[C", "left": "\x1b[D",
	"home": "\x1b[H", "end": "\x1b[F", "pageup": "\x1b[5~", "pagedown": "\x1b[6~",
	"lt": "<", "bslash": "\\", "bar": "|", "nop": "",
	"f1": "\x1bOP", "f2": "\x1bOQ", "f3": "\x1bOR", "f4": "\x1bOS",
	"f5": "\x1b[15~", "f6": "\x1b[17~", "f7": "\x1b[18~", "f8": "\x1b[19~",
	"f9": "\x1b[20~", "f10": "\x1b[21~", "f11": "\x1b[23~", "f12": "\x1b[24~",
}

// ParseKeys reads keys written as in Vim into the tokens that the terminal sends for them.
func ParseKeys(s string) ([]string, error) {
	var out []string
	for i := 0; i < len(s); {
		if s[i] == '<' {
			if end := strings.IndexByte(s[i:], '>'); end > 1 {
				tok, err := namedKey(s[i+1 : i+end])
				if err != nil {
					return nil, err
				}
				if tok != "" {
					out = append(out, tok)
				}
				i += end + 1
				continue
			}
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && n <= 1 {
			return nil, fmt.Errorf("it is not UTF-8")
		}
		out = append(out, s[i:i+n])
		i += n
	}
	return out, nil
}

// namedKey is the token of a key written <name>, with C-, A-, M- or S- before it.
func namedKey(name string) (string, error) {
	ctrl, alt, shift := false, false, false
	rest := name
	for len(rest) > 2 && rest[1] == '-' {
		switch rest[0] {
		case 'C', 'c':
			ctrl = true
		case 'A', 'a', 'M', 'm':
			alt = true
		case 'S', 's':
			shift = true
		default:
			return "", fmt.Errorf("<%s>: %c- is not Ctrl, Alt or Shift (C-, A-, S-)", name, rest[0])
		}
		rest = rest[2:]
	}
	if utf8.RuneCountInString(rest) == 1 && (ctrl || alt || shift) {
		c := rest
		if shift {
			c = strings.ToUpper(c)
		}
		if ctrl {
			b := strings.ToLower(c)[0]
			switch {
			case b >= 'a' && b <= 'z':
				c = string(rune(b - 'a' + 1))
			case b == ' ' || b == '@' || b == '2':
				c = "\x00"
			case b >= '[' && b <= '_':
				c = string(rune(b - '[' + 0x1b))
			default:
				return "", fmt.Errorf("<%s>: the terminal sends no Ctrl with %q", name, rest)
			}
		}
		if alt {
			c = "\x1b" + c
		}
		return c, nil
	}
	tok, ok := named[strings.ToLower(rest)]
	if !ok {
		return "", fmt.Errorf("<%s> is not a key the editor knows", name)
	}
	if !ctrl && !alt && !shift {
		return tok, nil
	}
	if strings.ToLower(rest) == "space" {
		switch {
		case ctrl && !alt:
			return "\x00", nil
		case alt && !ctrl:
			return "\x1b ", nil
		}
	}
	if strings.ToLower(rest) == "tab" && shift && !ctrl && !alt {
		return "\x1b[Z", nil
	}
	// The keys of the cursor and those around them say their modifiers as xterm does.
	mod := 1
	if shift {
		mod++
	}
	if alt {
		mod += 2
	}
	if ctrl {
		mod += 4
	}
	switch {
	case len(tok) == 3 && tok[1] == '[': // ESC [ A
		return fmt.Sprintf("\x1b[1;%d%c", mod, tok[2]), nil
	case len(tok) == 3 && tok[1] == 'O': // ESC O P: F1..F4
		return fmt.Sprintf("\x1b[1;%d%c", mod, tok[2]), nil
	case strings.HasSuffix(tok, "~"): // ESC [ 15 ~
		return fmt.Sprintf("\x1b[%s;%d~", tok[2:len(tok)-1], mod), nil
	case alt && !ctrl && !shift:
		return "\x1b" + tok, nil
	}
	return "", fmt.Errorf("<%s>: the terminal sends nothing of its own for it", name)
}

// KeysTemplate is what :keys writes when there is no file yet: every mode, with nothing in it,
// and a note of how keys are written.
func KeysTemplate() string {
	var b strings.Builder
	b.WriteString("{\n")
	b.WriteString(`  "_note": "keys: as in Vim (<C-p>, <A-x>, <Space>, <CR>, <Esc>, <F5>, <C-Up>, <lt>); what they do: other keys of the editor, or :command, or <Nop>. Saved, it is read again. Example: \"normal\": {\"H\": \"gT\", \"<F5>\": \":run\"}",` + "\n")
	names := keyModeNames()
	for i, m := range names {
		comma := ","
		if i == len(names)-1 {
			comma = ""
		}
		fmt.Fprintf(&b, "  %q: {}%s\n", m, comma)
	}
	b.WriteString("}\n")
	return b.String()
}

// keyNames are the names that keys are written with, by the token that the terminal sends.
var keyNames = map[string]string{
	" ": "Space", "\r": "CR", "\x1b": "Esc", "\t": "Tab", "\x7f": "BS", "<": "lt",
	"\x1b[3~": "Del", "\x1b[2~": "Insert", "\x1b[Z": "S-Tab",
	"\x1b[A": "Up", "\x1b[B": "Down", "\x1b[C": "Right", "\x1b[D": "Left",
	"\x1b[H": "Home", "\x1b[F": "End", "\x1b[5~": "PageUp", "\x1b[6~": "PageDown",
	"\x1bOP": "F1", "\x1bOQ": "F2", "\x1bOR": "F3", "\x1bOS": "F4",
	"\x1b[15~": "F5", "\x1b[17~": "F6", "\x1b[18~": "F7", "\x1b[19~": "F8",
	"\x1b[20~": "F9", "\x1b[21~": "F10", "\x1b[23~": "F11", "\x1b[24~": "F12",
	"\x00": "C-Space",
}

// FormatKeys writes keys, as the terminal sends them, as keys.json has them: <C-p>, <Space>, gT.
func FormatKeys(keys []string) string {
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(keyName(k))
	}
	return b.String()
}

func keyName(k string) string {
	if n, ok := keyNames[k]; ok {
		return "<" + n + ">"
	}
	if len(k) == 1 && k[0] < 0x20 {
		if k[0] >= 1 && k[0] <= 26 {
			return "<C-" + string(rune('a'+k[0]-1)) + ">"
		}
		return "<C-" + string(rune('['+k[0]-0x1b)) + ">"
	}
	// Modified keys, as xterm says them: ESC [ 1 ; m X and ESC [ n ; m ~.
	if strings.HasPrefix(k, "\x1b[") && len(k) > 5 {
		body := k[2:]
		final := body[len(body)-1:]
		if semi := strings.IndexByte(body, ';'); semi > 0 {
			base := "\x1b[" + final
			if final == "~" {
				base = "\x1b[" + body[:semi] + "~"
			} else if final >= "P" && final <= "S" {
				base = "\x1bO" + final
			}
			var mod int
			if _, err := fmt.Sscanf(body[semi+1:len(body)-1], "%d", &mod); err == nil && mod > 1 {
				if n, ok := keyNames[base]; ok {
					mod--
					pre := ""
					if mod&4 != 0 {
						pre += "C-"
					}
					if mod&2 != 0 {
						pre += "A-"
					}
					if mod&1 != 0 {
						pre += "S-"
					}
					return "<" + pre + n + ">"
				}
			}
		}
	}
	if strings.HasPrefix(k, "\x1b") && len(k) > 1 {
		rest := k[1:]
		if n, ok := keyNames[rest]; ok {
			return "<A-" + n + ">"
		}
		if utf8.RuneCountInString(rest) == 1 {
			return "<A-" + rest + ">"
		}
	}
	if utf8.RuneCountInString(k) == 1 {
		return k
	}
	return fmt.Sprintf("%q", k)
}
