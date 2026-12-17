package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/shabunin/enamisi/internal/diagram"
	"github.com/shabunin/enamisi/internal/testrunner"
	"github.com/shabunin/enamisi/internal/ui"
)

// The graph of calls has every function once, with arrows to what it calls. It is larger than the
// panel: the panel is a window that moves over it, and goes along with what is selected.

// defaultGraph leaves a graph that can be read in a terminal. The parts are those of pprof.
var defaultGraph = testrunner.GraphOptions{Nodes: 25, NodeFraction: 0.005, EdgeFraction: 0.001}

// graphSizes are the numbers of boxes that < and > go through.
var graphSizes = []int{5, 10, 15, 25, 40, 60, 80, 120}

// profileGraph is the graph of a profile as it is laid out.
type profileGraph struct {
	options testrunner.GraphOptions
	calls   *testrunner.CallGraph
	drawing *diagram.Drawing
	labels  []string                      // of the arrows
	index   map[string]int                // function -> box
	edgeOf  map[*testrunner.GraphEdge]int // -> arrow
	texts   [][2]string
	x       int                     // the first column that is shown
	came    []*testrunner.FlameNode // from where j went down, for k to go back
}

const maxGraphName = 44

func newProfileGraph(p *testrunner.FlameProfile, o testrunner.GraphOptions) *profileGraph {
	g := &profileGraph{options: o, calls: p.Graph(o), index: make(map[string]int), edgeOf: make(map[*testrunner.GraphEdge]int)}
	share := func(v float64) string {
		return fmt.Sprintf("%s (%.1f%%)", profileValue(v, p.Unit), 100*v/p.TotalVal)
	}
	var boxes []diagram.Box
	for i, n := range g.calls.Nodes {
		g.index[n.Node.Func()] = i
		name := testrunner.ShortName(n.Node.Name)
		if VisibleWidth(name) > maxGraphName {
			name = ui.TruncateANSI(name, maxGraphName-1) + "…"
		}
		cost := share(n.Cum)
		switch n.Flat {
		case n.Cum:
		case 0:
			cost = "0 of " + cost
		default:
			cost = share(n.Flat) + " of " + cost
		}
		g.texts = append(g.texts, [2]string{name, cost})
		boxes = append(boxes, diagram.Box{W: max(VisibleWidth(name), VisibleWidth(cost)) + 2, H: 2})
	}
	var edges []diagram.Edge
	for i, e := range g.calls.Edges {
		label := profileValue(e.Weight, p.Unit)
		if e.Inline {
			label += " (inline)"
		}
		g.edgeOf[e] = i
		g.labels = append(g.labels, label)
		edges = append(edges, diagram.Edge{
			From: g.index[e.From.Node.Func()], To: g.index[e.To.Node.Func()],
			Label: label, Weight: e.Weight, Dashed: e.Residual,
		})
	}
	g.drawing = diagram.Layout(boxes, edges)
	return g
}

// graph is the graph of what is shown, made again when other functions are to be in it.
func (a *App) graph(s *profileState) *profileGraph {
	if s.graph == nil || s.graph.options != a.profileGraph {
		s.graph = newProfileGraph(s.prof, a.profileGraph)
		s.follow = true
	}
	return s.graph
}

// box is the box of a function, or of its nearest caller that has one, or -1.
func (g *profileGraph) box(n *testrunner.FlameNode) int {
	for ; n != nil; n = n.Parent {
		if i, ok := g.index[n.Func()]; ok {
			return i
		}
	}
	return -1
}

// start is the box to begin with: of those that nothing calls, the one that takes the most.
func (g *profileGraph) start() int {
	best := -1
	for i, n := range g.calls.Nodes {
		if len(n.In) == 0 && (best < 0 || n.Cum > g.calls.Nodes[best].Cum) {
			best = i
		}
	}
	if best < 0 && len(g.calls.Nodes) > 0 {
		best = 0
	}
	return best
}

// inOrder are the boxes from the top left to the bottom right.
func (g *profileGraph) inOrder() []int {
	out := make([]int, len(g.drawing.Boxes))
	for i := range out {
		out[i] = i
	}
	slices.SortFunc(out, func(a, b int) int {
		p, q := g.drawing.Boxes[a], g.drawing.Boxes[b]
		if p.Y != q.Y {
			return p.Y - q.Y
		}
		return p.X - q.X
	})
	return out
}

func (a *App) graphKey(s *profileState, raw string) bool {
	g := a.graph(s)
	cur := g.box(s.sel)
	choose := func(i int) {
		s.sel, s.follow = g.calls.Nodes[i].Node, true
	}
	switch raw {
	case "j", "\x1b[B", "k", "\x1b[A", "h", "\x1b[D", "l", "\x1b[C":
		if len(g.calls.Nodes) == 0 {
			return true
		}
		if cur < 0 {
			choose(g.start())
			return true
		}
		n := g.calls.Nodes[cur]
		switch raw {
		case "j", "\x1b[B": // the most expensive of what it calls
			if len(n.Out) > 0 {
				g.came = append(g.came, n.Node)
				choose(g.box(n.Out[0].To.Node))
			}
		case "k", "\x1b[A": // where j came from, or the caller that takes the most
			if k := len(g.came) - 1; k >= 0 {
				from := g.came[k]
				g.came = g.came[:k]
				if slices.ContainsFunc(n.In, func(e *testrunner.GraphEdge) bool { return e.From.Node == from }) {
					choose(g.box(from))
					return true
				}
				g.came = nil
			}
			if len(n.In) > 0 {
				choose(g.box(n.In[0].From.Node))
			}
		default:
			order := g.inOrder()
			at, step := slices.Index(order, cur), 1
			if raw == "h" || raw == "\x1b[D" {
				step = -1
			}
			if to := at + step; to >= 0 && to < len(order) && g.drawing.Boxes[order[to]].Y == g.drawing.Boxes[cur].Y {
				g.came = nil
				choose(order[to])
			}
		}
	case "H":
		a.panProfile(s, -max(1, a.profileBody.W/3), 0)
	case "L":
		a.panProfile(s, max(1, a.profileBody.W/3), 0)
	case ">":
		a.resizeGraph(1)
	case "<":
		a.resizeGraph(-1)
	default:
		return false
	}
	return true
}

// resizeGraph shows more functions, or fewer.
func (a *App) resizeGraph(delta int) {
	i, found := slices.BinarySearch(graphSizes, a.profileGraph.Nodes)
	if !found && delta > 0 {
		i--
	}
	a.profileGraph.Nodes = graphSizes[clampInt(i+delta, 0, len(graphSizes)-1)]
	a.StatusMsg = fmt.Sprintf("The graph has at most %d functions", a.profileGraph.Nodes)
}

// graphOption takes what follows :flame graph: how many functions at most, then the least part of
// the total that a function takes, and a call. It reports whether word is such a number.
func (a *App) graphOption(word string, parts *int) bool {
	if n, err := strconv.Atoi(word); err == nil && n > 0 {
		a.profileGraph.Nodes = min(n, graphSizes[len(graphSizes)-1])
		return true
	}
	v, err := strconv.ParseFloat(strings.TrimSuffix(word, "%"), 64)
	if err != nil || !strings.HasSuffix(word, "%") || v < 0 || v > 100 || *parts > 1 {
		return false
	}
	if *parts == 0 {
		a.profileGraph.NodeFraction = v / 100
	} else {
		a.profileGraph.EdgeFraction = v / 100
	}
	*parts++
	return true
}

// panProfile moves the window over the graph.
func (a *App) panProfile(s *profileState, dx, dy int) {
	g := a.graph(s)
	g.x += dx
	s.scroll[ViewGraph] += dy
	s.follow = false
	a.keepInGraph(s, g)
}

// keepInGraph does not let the window go off the graph.
func (a *App) keepInGraph(s *profileState, g *profileGraph) {
	g.x = clampInt(g.x, 0, max(0, g.drawing.W-a.profileBody.W))
	s.scroll[ViewGraph] = clampInt(s.scroll[ViewGraph], 0, max(0, g.drawing.H-a.profileBody.H))
}

// clickGraph selects a box, or goes to the source of the one that is selected already.
func (a *App) clickGraph(s *profileState, col, row int) {
	g := a.graph(s)
	col += g.x
	for i, b := range g.drawing.Boxes {
		if col >= b.X && col < b.X+b.W && row >= b.Y && row < b.Y+b.H {
			n := g.calls.Nodes[i].Node
			if s.sel != nil && s.sel.Func() == n.Func() {
				a.openProfiled(n, false)
				return
			}
			s.sel, g.came = n, nil
		}
	}
}

// graphHead tells how much of the profile the graph has, with buttons for more and less.
func (a *App) graphHead(s *profileState, row, col int) string {
	g := a.graph(s)
	var out strings.Builder
	button := func(payload, label string) {
		st := "\x1b[48;5;236;38;5;250m " + label + " \x1b[0m"
		if hint, ok := a.uiHintFor("prof-size", payload); ok {
			st = a.formatHintBadge(hint, false) + st
		}
		w := VisibleWidth(st)
		a.addHitbox(row, col, col+w-1, "prof-size", payload, 0)
		out.WriteString(st)
		col += w
	}
	out.WriteString(" ")
	col++
	button("-", "−")
	count := fmt.Sprintf(" %d of %d functions ", len(g.calls.Nodes), len(g.calls.Nodes)+g.calls.Left)
	out.WriteString("\x1b[38;5;252m" + count)
	col += VisibleWidth(count)
	button("+", "+")
	return out.String() + " "
}

// renderGraph draws the part of the graph that is in the window.
func (a *App) renderGraph(s *profileState, width, height int) []string {
	g := a.graph(s)
	d := g.drawing
	s.height = height
	cur := g.box(s.sel)
	if s.follow {
		s.follow = false
		at := cur
		if at < 0 {
			at = g.start()
		}
		if at >= 0 { // all of the box and the arrows at it, or the box in the middle
			b, y := d.Boxes[at], s.scroll[ViewGraph]
			if b.X < g.x || b.X+b.W > g.x+width {
				g.x = b.X + b.W/2 - width/2
			}
			if b.Y-2 < y || b.Y+b.H+2 > y+height {
				s.scroll[ViewGraph] = b.Y + b.H/2 - height/2
			}
		}
	}
	a.keepInGraph(s, g)
	left, top := g.x, s.scroll[ViewGraph]

	const blank = ""
	runes, styles := make([][]rune, height), make([][]string, height)
	for y := range runes {
		runes[y] = slices.Repeat([]rune{' '}, width)
		styles[y] = make([]string, width)
	}
	put := func(x, y int, r rune, style string) {
		if x -= left; x >= 0 && x < width && y >= top && y < top+height {
			runes[y-top][x], styles[y-top][x] = r, style
		}
	}
	text := func(x, y int, s, style string) {
		for _, r := range s {
			w := ui.RuneWidth(r)
			if w == 2 && (x-left < 0 || x-left+1 >= width) {
				r, w = ' ', 1
			}
			put(x, y, r, style)
			if w == 2 {
				put(x+1, y, 0, style)
			}
			x += w
		}
	}
	color := func(edge int) string {
		share := g.calls.Edges[edge].Weight / s.prof.TotalVal
		switch {
		case share >= 0.5:
			return "\x1b[1;38;5;203m"
		case share >= 0.3:
			return "\x1b[38;5;208m"
		case share >= 0.15:
			return "\x1b[38;5;214m"
		case share >= 0.05:
			return "\x1b[38;5;250m"
		}
		return "\x1b[38;5;243m"
	}
	for y := top; y < min(top+height, d.H); y++ {
		for x := left; x < min(left+width, d.W); x++ {
			if c := d.Lines[y][x]; c.Rune != 0 {
				put(x, y, c.Rune, color(c.Edge))
			}
		}
	}
	for i, rt := range d.Routes {
		if len(rt.Points) > 0 {
			text(rt.Label.X, rt.Label.Y, g.labels[i], color(i))
		}
	}
	if cur >= 0 { // the arrows of what is selected stand out, all the way
		const lit = "\x1b[1;38;5;81m"
		n := g.calls.Nodes[cur]
		for _, e := range slices.Concat(n.In, n.Out) {
			i := g.edgeOf[e]
			rt := d.Routes[i]
			same := func(o int) bool { // a piece of this line, and not of one that crosses it
				return o == i || !rt.Up && !d.Routes[o].Up && g.calls.Edges[o].From == e.From
			}
			for k, p := range rt.Points {
				q := p
				if k > 0 {
					q = rt.Points[k-1]
				}
				for y := min(p.Y, q.Y); y <= max(p.Y, q.Y); y++ {
					for x := min(p.X, q.X); x <= max(p.X, q.X); x++ {
						if c := d.Lines[y][x]; same(c.Edge) {
							put(x, y, c.Rune, lit)
						}
					}
				}
			}
			text(rt.Label.X, rt.Label.Y, g.labels[i], lit)
		}
	}
	palette := flamePalette(s.prof.Mode)
	for i, b := range d.Boxes {
		n := g.calls.Nodes[i]
		style := palette[testrunner.Hotness(n.Cum, s.prof.TotalVal)]
		name := style
		switch {
		case i == cur:
			style, name = "\x1b[48;5;231;38;5;16m", "\x1b[1;48;5;231;38;5;16m"
		case a.profileMatches(n.Node.Name):
			style, name = "\x1b[48;5;220;38;5;16m", "\x1b[48;5;220;38;5;16m"
		}
		for y := b.Y; y < b.Y+b.H; y++ {
			for x := b.X; x < b.X+b.W; x++ {
				put(x, y, ' ', style)
			}
		}
		text(b.X+1, b.Y, g.texts[i][0], name)
		text(b.X+1, b.Y+1, g.texts[i][1], style)
	}

	out := make([]string, height)
	for y := range out {
		var line strings.Builder
		now := blank
		for x, r := range runes[y] {
			if r == 0 {
				continue // the second cell of a wide one
			}
			if styles[y][x] != now {
				if now != blank {
					line.WriteString("\x1b[0m")
				}
				now = styles[y][x]
				line.WriteString(now)
			}
			line.WriteRune(r)
		}
		if now != blank {
			line.WriteString("\x1b[0m")
		}
		out[y] = line.String()
	}
	return out
}
