package main

import (
	"bytes"
	"unicode/utf8"
)

const (
	pasteStart = "\x1b[200~"
	pasteEnd   = "\x1b[201~"
	// maxPaste bounds the memory one paste may take; anything beyond it is discarded, never typed.
	maxPaste = 64 << 20
)

// inputDecoder turns the raw terminal byte stream into keys, escape sequences, and whole pastes.
// Sequences split across reads are held back until complete.
type inputDecoder struct {
	pending []byte
	paste   []byte
	inPaste bool
}

// Feed consumes a chunk and returns the complete tokens it produced. Pastes are returned as one
// token wrapped in bracketed-paste markers.
func (d *inputDecoder) Feed(chunk []byte) []string {
	var out []string
	if !d.inPaste {
		chunk = append(d.pending, chunk...)
		d.pending = nil
	}
	for len(chunk) > 0 {
		if d.inPaste {
			chunk = d.feedPaste(chunk, &out)
			continue
		}
		n, complete := nextToken(chunk)
		if !complete {
			d.pending = append([]byte(nil), chunk...)
			break
		}
		tok := string(chunk[:n])
		chunk = chunk[n:]
		if tok == pasteStart {
			d.inPaste = true
			d.paste = d.paste[:0]
			continue
		}
		out = append(out, tok)
	}
	return out
}

// feedPaste appends chunk to the paste in progress and returns whatever follows its end marker.
func (d *inputDecoder) feedPaste(chunk []byte, out *[]string) []byte {
	// The end marker may straddle reads, so search from just before the new bytes.
	from := max(0, len(d.paste)-len(pasteEnd)+1)
	d.paste = append(d.paste, chunk...)
	i := bytes.Index(d.paste[from:], []byte(pasteEnd))
	if i < 0 {
		if len(d.paste) > maxPaste+len(pasteEnd) {
			// Keep the tail so the end marker is still recognized.
			tail := append([]byte(nil), d.paste[len(d.paste)-len(pasteEnd):]...)
			d.paste = append(d.paste[:maxPaste], tail...)
		}
		return nil
	}
	end := from + i
	rest := append([]byte(nil), d.paste[end+len(pasteEnd):]...)
	*out = append(*out, d.finishPaste(end))
	return rest
}

func (d *inputDecoder) finishPaste(end int) string {
	tok := pasteStart + string(d.paste[:end]) + pasteEnd
	d.paste = nil
	d.inPaste = false
	return tok
}

// Waiting reports whether an incomplete sequence is being held back.
func (d *inputDecoder) Waiting() bool { return len(d.pending) > 0 || d.inPaste }

// Pasting reports whether a paste has started but not ended.
func (d *inputDecoder) Pasting() bool { return d.inPaste }

// Flush releases held-back input after a pause: a lone Esc key, or a paste whose end never came.
func (d *inputDecoder) Flush() []string {
	if d.inPaste {
		return []string{d.finishPaste(len(d.paste))}
	}
	if len(d.pending) == 0 {
		return nil
	}
	p := d.pending
	d.pending = nil
	// Esc and O, or [, with nothing after them are two keys too: the rest of a sequence comes with them.
	if p[0] == 0x1b && len(p) > 1 && (len(p) == 2 || p[1] != '[' && p[1] != 'O') {
		return []string{"\x1b", string(p[1:])}
	}
	return []string{string(p)}
}

// nextToken returns the length of the first token in b, and whether it is complete.
func nextToken(b []byte) (int, bool) {
	if b[0] != 0x1b {
		if !utf8.FullRune(b) {
			return 0, false
		}
		_, n := utf8.DecodeRune(b)
		return n, true
	}
	if len(b) == 1 {
		return 0, false
	}
	switch b[1] {
	case '[':
		for i := 2; i < len(b); i++ {
			if b[i] >= 0x40 && b[i] <= 0x7e {
				return i + 1, true
			}
			if i >= 64 {
				return i, true // not a real sequence
			}
		}
		return 0, false
	case 'O':
		if len(b) < 3 {
			return 0, false
		}
		if b[2] < 0x20 {
			return 1, true // Esc, O, and another key or a paste
		}
		return 3, true
	case 0x1b:
		return 1, true
	}
	// Alt+key, or Esc and a key typed right after it.
	if !utf8.FullRune(b[1:]) {
		return 0, false
	}
	_, n := utf8.DecodeRune(b[1:])
	return 1 + n, true
}
