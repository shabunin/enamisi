package tui

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/shabunin/enamisi/internal/ui"
)

// rowOf draws colored text on one row and returns the row: what the screen would show.
func rowOf(styled string, width int) string {
	c := ui.NewCanvas(width, 1)
	c.BlitRow(0, 0, width, styled, "")
	return c.RenderRow(0, width)
}

// Coloring only the part of a long line that a pane shows gives the pane what coloring all of
// the line would: the same letters in the same colors, with the cursor, the selection and the
// marks where they were.
func TestLongLineShowsWhatTheWholeLineWould(t *testing.T) {
	var b strings.Builder
	for i := 0; b.Len() < 40_000; i++ {
		fmt.Fprintf(&b, `{"id":%d,"name":"item %d","text":"don't \"quote\" me","tab":"a	b","wide":"日本語 é","ok":true},`, i, i)
	}
	line := "[" + b.String() + "]"
	const width = 90
	rng := rand.New(rand.NewSource(1))
	total := byteColToDisplayCol(line, len(line), currentTabWidth())
	for i := 0; i < 300; i++ {
		scroll := rng.Intn(total + 50)
		if i < 3 {
			scroll = []int{0, 1, total - width}[i]
		}
		at := displayColToByteCol(line, scroll+rng.Intn(width), currentTabWidth()) // on the screen
		sel, selEnd, cur, showCur := -1, -1, at, true
		var marks []lineMark
		switch i % 4 {
		case 1:
			sel, selEnd = max(at-200, 0), min(at+7, len(line))
		case 2:
			marks = []lineMark{{max(at-3, 0), min(at+5, len(line)), underlineStraight}}
		case 3:
			cur, showCur = rng.Intn(len(line)), false
		}
		for cur < len(line) && line[cur]&0xC0 == 0x80 { // not inside a letter
			cur--
		}
		whole := highlightLine("data.json", line, sel, selEnd, -1, -1, "", cur, showCur, "", nil, nil, marks)
		want := rowOf(ui.SliceANSI(whole, scroll, width), width)
		if scroll == 0 {
			want = rowOf(whole, width)
		}
		part, skip := highlightVisible("data.json", line, scroll, width, sel, selEnd, -1, -1, "", cur, showCur, "", nil, nil, marks)
		if len(part) > 20*longLine {
			t.Fatalf("scroll %d: %d bytes were colored of a pane of %d columns", scroll, len(part), width)
		}
		if skip > 0 {
			part = ui.SliceANSI(part, skip, width)
		}
		if got := rowOf(part, width); got != want {
			t.Fatalf("scroll %d, case %d:\n got %q\nwant %q", scroll, i%4, got, want)
		}
	}
}

// A line of megabytes is drawn in the time of a short one, wherever in it the pane is.
func TestLongLineIsColoredQuickly(t *testing.T) {
	line := strings.Repeat(`{"key":"value","n":12345},`, 2<<20/26)
	limit := 15 * time.Millisecond
	if raceDetector {
		limit = 60 * time.Millisecond // the machines of CI have taken 16
	}
	for _, scroll := range []int{0, len(line) / 2, len(line) - 40} {
		per := time.Hour // of the fastest: on a busy machine others are held up
		for range 20 {
			start := time.Now()
			part, skip := highlightVisible("data.json", line, scroll, 120, -1, -1, -1, -1, "", scroll, true, "", nil, nil, nil)
			_ = ui.SliceANSI(part, skip, 120)
			per = min(per, time.Since(start))
		}
		t.Logf("at column %d: %v", scroll, per)
		if per > limit {
			t.Errorf("at column %d a line of %d bytes takes %v to color", scroll, len(line), per)
		}
	}
}
