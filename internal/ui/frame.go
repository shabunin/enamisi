package ui

// The frame of a window is drawn with thin lines, and that of the window in focus may be bolder.

// frameStyles are the bolder frames: for each piece of a thin one, what stands in its place. The top
// and the bottom have pieces of their own, as a block lies at the outer side of its cell.
var frameStyles = map[string]struct{ top, bottom, left, right map[rune]rune }{
	"thick": {
		top:    map[rune]rune{'╭': '┏', '─': '━', '╮': '┓'},
		bottom: map[rune]rune{'╰': '┗', '─': '━', '╯': '┛'},
		left:   map[rune]rune{'│': '┃', '├': '┠'},
		right:  map[rune]rune{'│': '┃', '┤': '┨'},
	},
	"double": {
		top:    map[rune]rune{'╭': '╔', '─': '═', '╮': '╗'},
		bottom: map[rune]rune{'╰': '╚', '─': '═', '╯': '╝'},
		left:   map[rune]rune{'│': '║', '├': '╟'},
		right:  map[rune]rune{'│': '║', '┤': '╢'},
	},
	"block": {
		top:    map[rune]rune{'╭': '▛', '─': '▀', '╮': '▜'},
		bottom: map[rune]rune{'╰': '▙', '─': '▄', '╯': '▟'},
		left:   map[rune]rune{'│': '▌', '├': '▌'},
		right:  map[rune]rune{'│': '▐', '┤': '▐'},
	},
}

// Reframe draws the thin frame around r, which is on the canvas already, in another style. The title
// and the buttons in it stay as they are, and so does all of it in a style that is not known.
func (c *Canvas) Reframe(r Rect, style string) {
	f, ok := frameStyles[style]
	if !ok || r.W < 2 || r.H < 2 {
		return
	}
	put := func(x, y int, as map[rune]rune) {
		if x < 0 || x >= c.Cols || y < 0 || y >= c.Rows {
			return
		}
		if cell := &c.cells[y*c.Cols+x]; as[cell.ch] != 0 {
			cell.ch = as[cell.ch]
		}
	}
	for x := r.X; x < r.X+r.W; x++ {
		put(x, r.Y, f.top)
		put(x, r.Y+r.H-1, f.bottom)
	}
	for y := r.Y + 1; y < r.Y+r.H-1; y++ {
		put(r.X, y, f.left)
		put(r.X+r.W-1, y, f.right)
	}
}
