// Package diagram lays out boxes and the arrows between them in the cells of a terminal.
//
// The boxes stand in layers, and an arrow goes down from layer to layer; one that closes a circle
// goes up. The arrows that leave a box share a line until their ways part, which keeps most of the
// lines out of a graph of many calls. Those that arrive at a box arrive apart, each with its label,
// so below a fork every line belongs to one arrow, and where two lines cross they do not join.
package diagram

import (
	"cmp"
	"math"
	"slices"
)

// Box is a size in cells.
type Box struct{ W, H int }

// Edge is an arrow from a box to another, by their indexes.
type Edge struct {
	From, To int
	Label    string  // shown where the arrow ends; a cell for each rune
	Weight   float64 // the heavier ones are drawn straighter
	Dashed   bool
}

// Rect is where a box stands. Point is a cell.
type (
	Rect  struct{ X, Y, W, H int }
	Point struct{ X, Y int }
)

// Route is the way of an arrow: the corners, from the cell below the box it leaves to the one
// above the box it goes to. An arrow that goes up has them from its end to its start.
type Route struct {
	Points []Point
	Up     bool
	Label  Point // where the label begins
}

// Tip is the cell with the head of the arrow.
func (r Route) Tip() Point {
	if r.Up {
		return r.Points[0]
	}
	return r.Points[len(r.Points)-1]
}

// Drawing is a graph that is laid out.
type Drawing struct {
	W, H   int
	Boxes  []Rect
	Routes []Route // of each edge
	Lines  [][]Cell
}

// Cell is a piece of a line. Rune is 0 where there is none.
type Cell struct {
	Rune rune
	Edge int // the heaviest of the arrows that go through it
}

// item is something in a layer: a box, or a line that passes it.
type item struct {
	box  int // -1: a line
	w    int
	x    int
	rank int
	pos  int // in its layer
}

// net is a line with all its branches: the arrows that leave a box, or one that goes up to it.
type net struct {
	top   int // the box it hangs on
	up    bool
	edges []int
	lines map[int]int // its item in the layers that it passes
}

// link is a net between a layer and the next.
type link struct {
	net    int
	from   int // item
	port   int // the column in which it leaves
	to     []end
	weight float64
	track  int // the row in which it goes aside, or -1
}

// end is where a link arrives.
type end struct {
	item int
	edge int // -1: the line goes on
	port int
}

type layout struct {
	boxes  []Box
	edges  []Edge
	items  []item
	nets   []net
	layers [][]int  // items
	links  [][]link // below each layer
	heavy  float64  // the weight of the heaviest arrow
}

// Layout places the boxes and routes the arrows. An arrow from a box to itself has no route.
func Layout(boxes []Box, edges []Edge) *Drawing {
	l := &layout{boxes: slices.Clone(boxes), edges: edges}
	if len(boxes) == 0 {
		return &Drawing{}
	}
	for _, e := range edges {
		l.heavy = max(l.heavy, e.Weight)
	}
	l.rank()
	need := make([]int, len(boxes)) // room for the labels of what arrives
	for k := range l.nets {
		for _, e := range l.nets[k].edges {
			need[l.bottom(&l.nets[k], e)] += labelRoom(edges[e])
		}
	}
	for i := range l.boxes {
		l.items[i].w = max(l.boxes[i].W, need[i]+1, 5)
	}
	l.connect()
	l.order()
	l.place()
	for range 200 { // a circle of lines that would have to be above each other is rare
		at := l.route()
		if at < 0 {
			break
		}
		it := l.items[at]
		for _, i := range l.layers[it.rank][it.pos:] {
			l.items[i].x++
		}
	}
	return l.draw()
}

// labelRoom is what an arrow and its label take: "▼ 10ms ".
func labelRoom(e Edge) int { return len([]rune(e.Label)) + 3 }

// rank gives each box its layer, below all that point to it. Arrows that close a circle do not count.
func (l *layout) rank() {
	n := len(l.boxes)
	out, in := make([][]int, n), make([][]int, n)
	for i, e := range l.edges {
		if e.From != e.To {
			out[e.From] = append(out[e.From], i)
			in[e.To] = append(in[e.To], i)
		}
	}
	const onWay, done = 1, 2
	state := make([]int, n)
	up := make([]bool, len(l.edges))
	var order []int // callers last
	var visit func(v int)
	visit = func(v int) {
		state[v] = onWay
		for _, e := range out[v] {
			switch to := l.edges[e].To; state[to] {
			case onWay:
				up[e] = true
			case 0:
				visit(to)
			}
		}
		state[v] = done
		order = append(order, v)
	}
	for v := range n {
		if len(in[v]) == 0 {
			visit(v)
		}
	}
	for v := range n {
		if state[v] == 0 {
			visit(v)
		}
	}
	ends := func(e int) (top, bottom int) {
		if up[e] {
			return l.edges[e].To, l.edges[e].From
		}
		return l.edges[e].From, l.edges[e].To
	}
	above, below := make([][]int, n), make([][]int, n)
	for e := range l.edges {
		if top, bottom := ends(e); top != bottom {
			above[bottom] = append(above[bottom], top)
			below[top] = append(below[top], bottom)
		}
	}
	rank := make([]int, n)
	for _, v := range slices.Backward(order) {
		for _, b := range below[v] {
			rank[b] = max(rank[b], rank[v]+1)
		}
	}
	for range 8 { // closer to the others, where that makes the lines shorter
		for _, v := range order {
			if len(below[v]) > len(above[v]) {
				low := math.MaxInt
				for _, b := range below[v] {
					low = min(low, rank[b]-1)
				}
				rank[v] = low
			} else if len(above[v]) > 0 {
				high := 0
				for _, a := range above[v] {
					high = max(high, rank[a]+1)
				}
				rank[v] = high
			}
		}
	}
	used := slices.Clone(rank)
	slices.Sort(used)
	used = slices.Compact(used)
	l.layers = make([][]int, len(used))
	for v, b := range l.boxes {
		r, _ := slices.BinarySearch(used, rank[v])
		l.items = append(l.items, item{box: v, w: b.W, rank: r})
	}

	byTop := make(map[int]int)
	for i, e := range l.edges {
		if e.From == e.To {
			continue
		}
		if up[i] {
			l.nets = append(l.nets, net{top: e.To, up: true, edges: []int{i}})
			continue
		}
		k, ok := byTop[e.From]
		if !ok {
			k = len(l.nets)
			byTop[e.From] = k
			l.nets = append(l.nets, net{top: e.From})
		}
		l.nets[k].edges = append(l.nets[k].edges, i)
	}
}

// bottom is the box at the lower end of an arrow.
func (l *layout) bottom(n *net, edge int) int {
	if n.up {
		return l.edges[edge].From
	}
	return l.edges[edge].To
}

// connect makes the items of the lines that pass a layer, and the links between the layers.
func (l *layout) connect() {
	l.links = make([][]link, len(l.layers))
	for k := range l.nets {
		n := &l.nets[k]
		n.lines = make(map[int]int)
		first := l.items[n.top].rank
		last := first
		for _, e := range n.edges {
			last = max(last, l.items[l.bottom(n, e)].rank)
		}
		from := n.top
		for r := first; r < last; r++ {
			ln := link{net: k, from: from, track: -1}
			deeper := 0.0
			for _, e := range n.edges {
				switch b := l.bottom(n, e); {
				case l.items[b].rank == r+1:
					ln.to = append(ln.to, end{item: b, edge: e})
					ln.weight = max(ln.weight, l.edges[e].Weight)
				case l.items[b].rank > r+1:
					deeper = max(deeper, l.edges[e].Weight)
				}
			}
			if r+1 < last {
				from = len(l.items)
				l.items = append(l.items, item{box: -1, w: 1, rank: r + 1})
				n.lines[r+1] = from
				ln.to = append(ln.to, end{item: from, edge: -1})
				ln.weight = max(ln.weight, deeper)
			}
			l.links[r] = append(l.links[r], ln)
		}
	}
}

// order puts the items of the layers in an order in which few lines cross.
func (l *layout) order() {
	up, down := make([][]int, len(l.items)), make([][]int, len(l.items))
	for _, links := range l.links {
		for _, ln := range links {
			for _, to := range ln.to {
				down[ln.from] = append(down[ln.from], to.item)
				up[to.item] = append(up[to.item], ln.from)
			}
		}
	}
	// First what hangs together side by side.
	seen := make([]bool, len(l.items))
	var visit func(i int)
	visit = func(i int) {
		if seen[i] {
			return
		}
		seen[i] = true
		l.items[i].pos = len(l.layers[l.items[i].rank])
		l.layers[l.items[i].rank] = append(l.layers[l.items[i].rank], i)
		for _, d := range down[i] {
			visit(d)
		}
	}
	for i := range l.items {
		if len(up[i]) == 0 {
			visit(i)
		}
	}
	for i := range l.items {
		visit(i)
	}

	number := func(layer []int) {
		for p, i := range layer {
			l.items[i].pos = p
		}
	}
	// crossed counts the crossings of the lines of a with those of b, when a is on the left.
	crossed := func(a, b int) (n int) {
		for _, side := range [][][]int{up, down} {
			for _, x := range side[a] {
				for _, y := range side[b] {
					if l.items[x].pos > l.items[y].pos {
						n++
					}
				}
			}
		}
		return n
	}
	crossings := func() (n int) {
		for _, layer := range l.layers {
			for i, a := range layer {
				for _, b := range layer[i+1:] {
					for _, x := range down[a] {
						for _, y := range down[b] {
							if l.items[x].pos > l.items[y].pos {
								n++
							}
						}
					}
				}
			}
		}
		return n
	}
	save := func() (c [][]int) {
		for _, layer := range l.layers {
			c = append(c, slices.Clone(layer))
		}
		return c
	}
	best, fewest := save(), crossings()
	for pass := 0; pass < 24 && fewest > 0; pass++ {
		side := up
		if pass%2 == 1 {
			side = down
		}
		for r := range l.layers {
			if pass%2 == 1 {
				r = len(l.layers) - 1 - r
			}
			layer := l.layers[r]
			mean := make(map[int]float64)
			for p, i := range layer {
				mean[i] = float64(p)
				if len(side[i]) > 0 {
					sum := 0
					for _, o := range side[i] {
						sum += l.items[o].pos
					}
					mean[i] = float64(sum) / float64(len(side[i]))
				}
			}
			slices.SortStableFunc(layer, func(a, b int) int { return cmp.Compare(mean[a], mean[b]) })
			number(layer)
		}
		for range 4 {
			better := false
			for _, layer := range l.layers {
				for i := 0; i+1 < len(layer); i++ {
					a, b := layer[i], layer[i+1]
					if crossed(a, b) > crossed(b, a) {
						layer[i], layer[i+1] = b, a
						l.items[a].pos, l.items[b].pos = i+1, i
						better = true
					}
				}
			}
			if !better {
				break
			}
		}
		if n := crossings(); n < fewest {
			best, fewest = save(), n
		}
	}
	l.layers = best
	for _, layer := range l.layers {
		number(layer)
	}
}

// gap is the room between two items side by side.
func (l *layout) gap(a, b int) int {
	if l.items[a].box < 0 && l.items[b].box < 0 {
		return 1
	}
	return 3
}

// place gives every item its column: as near to what it is joined with as the others let it.
func (l *layout) place() {
	type tie struct {
		to     int
		weight float64
	}
	up, down := make([][]tie, len(l.items)), make([][]tie, len(l.items))
	for _, links := range l.links {
		for _, ln := range links {
			for _, to := range ln.to {
				w := 1.0
				if to.edge >= 0 && l.heavy > 0 {
					w += 3 * l.edges[to.edge].Weight / l.heavy
				}
				if l.items[ln.from].box < 0 && to.edge < 0 { // a long line is straight
					w = 8
				}
				down[ln.from] = append(down[ln.from], tie{to.item, w})
				up[to.item] = append(up[to.item], tie{ln.from, w})
			}
		}
	}
	for _, layer := range l.layers {
		x := 0
		for p, i := range layer {
			if p > 0 {
				x += l.gap(layer[p-1], i)
			}
			l.items[i].x = x
			x += l.items[i].w
		}
	}
	settle := func(layer []int, sides ...[][]tie) {
		want, weight, off := make([]float64, len(layer)), make([]float64, len(layer)), make([]int, len(layer))
		for p, i := range layer {
			if p > 0 {
				prev := layer[p-1]
				off[p] = off[p-1] + l.items[prev].w + l.gap(prev, i)
			}
			sum := 0.0
			for _, side := range sides {
				for _, t := range side[i] {
					o := l.items[t.to]
					sum += t.weight * (float64(o.x) + float64(o.w-l.items[i].w)/2)
					weight[p] += t.weight
				}
			}
			if weight[p] > 0 {
				want[p] = sum / weight[p]
			} else {
				want[p], weight[p] = float64(l.items[i].x), 0.1
			}
		}
		for p, x := range spread(want, weight, off) {
			l.items[layer[p]].x = x
		}
	}
	for range 12 {
		for _, layer := range l.layers {
			settle(layer, up)
		}
		for _, layer := range slices.Backward(l.layers) {
			settle(layer, down)
		}
	}
	for range 4 {
		for _, layer := range l.layers {
			settle(layer, up, down)
		}
	}
	for range 2 {
		for k := range l.nets {
			l.straighten(&l.nets[k])
		}
	}
}

// straighten puts a line that passes several layers in one column, or in as few as the others let it.
func (l *layout) straighten(n *net) {
	first := l.items[n.top].rank + 1
	last := first + len(n.lines)
	for r := first; r < last; {
		lo, hi, sum, end := math.MinInt/2, math.MaxInt/2, 0, r
		for ; end < last; end++ {
			it := l.items[n.lines[end]]
			a, b := lo, hi
			layer := l.layers[end]
			if it.pos > 0 {
				prev := l.items[layer[it.pos-1]]
				a = max(a, prev.x+prev.w+l.gap(layer[it.pos-1], n.lines[end]))
			}
			if it.pos+1 < len(layer) {
				b = min(b, l.items[layer[it.pos+1]].x-l.gap(n.lines[end], layer[it.pos+1])-1)
			}
			if a > b {
				break
			}
			lo, hi = a, b
			sum += it.x
		}
		x := clamp(sum/(end-r), lo, hi)
		meet := func(i int) { // below or above the box that it is joined with, if it can be
			if a, b := l.span(i); max(a, lo) <= min(b, hi) {
				x = clamp(x, max(a, lo), min(b, hi))
			}
		}
		if r == first {
			meet(n.top)
		}
		if end == last {
			for _, e := range n.edges {
				if b := l.bottom(n, e); l.items[b].rank == last {
					meet(b)
				}
			}
		}
		for ; r < end; r++ {
			l.items[n.lines[r]].x = x
		}
	}
}

// spread moves places as little as can be from where they are wanted, so that each is at least
// as far after the one before as their offsets say.
func spread(want, weight []float64, off []int) []int {
	type block struct {
		sum, weight float64
		n           int
	}
	var blocks []block
	for i := range want {
		blocks = append(blocks, block{weight[i] * (want[i] - float64(off[i])), weight[i], 1})
		for k := len(blocks) - 1; k > 0 && blocks[k-1].sum/blocks[k-1].weight >= blocks[k].sum/blocks[k].weight; k-- {
			blocks[k-1].sum += blocks[k].sum
			blocks[k-1].weight += blocks[k].weight
			blocks[k-1].n += blocks[k].n
			blocks = blocks[:k]
		}
	}
	var out []int
	for _, b := range blocks {
		at := int(math.Round(b.sum / b.weight))
		for range b.n {
			out = append(out, at+off[len(out)])
		}
	}
	return out
}

// span are the columns in which a line can meet an item.
func (l *layout) span(i int) (lo, hi int) {
	it := l.items[i]
	if it.box < 0 {
		return it.x, it.x
	}
	return it.x + 1, it.x + it.w - 2
}

func clamp(v, lo, hi int) int { return max(lo, min(v, hi)) }

// route chooses where the lines leave and arrive, and the rows in which they go aside. Where that
// cannot be done without a line over another, it returns the item to move aside, or else -1.
func (l *layout) route() int {
	for r := range l.links {
		links := l.links[r]
		l.leave(links)
		l.arrive(links)
		if at := l.tracks(links); at >= 0 {
			return at
		}
	}
	return -1
}

// leave chooses the columns in which the links leave their boxes.
func (l *layout) leave(links []link) {
	byBox := make(map[int][]*link)
	var order []int
	for k := range links {
		ln := &links[k]
		lo, hi := l.span(ln.from)
		ln.port = (lo + hi) / 2
		if len(ln.to) == 1 { // straight down, if there is something to meet there
			tlo, thi := l.span(ln.to[0].item)
			if a, b := max(lo, tlo), min(hi, thi); a <= b {
				ln.port = clamp((ln.port+(tlo+thi)/2)/2, a, b)
			}
		} else { // straight down to one of them
			mid, near := ln.port, math.MaxInt
			for _, to := range ln.to {
				tlo, thi := l.span(to.item)
				if a, b := max(lo, tlo), min(hi, thi); a <= b {
					if x := clamp(mid, a, b); max(x-mid, mid-x) < near {
						ln.port, near = x, max(x-mid, mid-x)
					}
				}
			}
		}
		if byBox[ln.from] == nil {
			order = append(order, ln.from)
		}
		byBox[ln.from] = append(byBox[ln.from], ln)
	}
	for _, from := range order {
		same := byBox[from]
		if len(same) < 2 {
			continue
		}
		where := func(ln *link) int { // where it goes
			lo, hi := l.span(ln.to[0].item)
			return lo + hi
		}
		slices.SortStableFunc(same, func(a, b *link) int { return cmp.Compare(where(a), where(b)) })
		lo, hi := l.span(from)
		for i, ln := range same {
			ln.port = lo + (hi-lo)*(i+1)/(len(same)+1)
		}
	}
}

// arrive chooses the columns in which the links meet what is below.
func (l *layout) arrive(links []link) {
	type arrival struct {
		e    *end
		want int
	}
	byItem := make(map[int][]arrival)
	var order []int
	for k := range links {
		for j := range links[k].to {
			e := &links[k].to[j]
			if byItem[e.item] == nil {
				order = append(order, e.item)
			}
			byItem[e.item] = append(byItem[e.item], arrival{e, links[k].port})
		}
	}
	for _, i := range order {
		lo, hi := l.span(i)
		all := byItem[i]
		if l.items[i].box < 0 {
			all[0].e.port = lo
			continue
		}
		if len(all) == 1 {
			e := all[0].e
			e.port = clamp(all[0].want, lo, hi)
			size := len([]rune(l.edges[e.edge].Label)) + 2
			if right, left := hi+1-size, lo-1+size; e.port > right && e.port < left { // no room for the label on either side
				if e.port-right <= left-e.port {
					e.port = right
				} else {
					e.port = left
				}
				e.port = clamp(e.port, lo, hi)
			}
			continue
		}
		slices.SortStableFunc(all, func(a, b arrival) int { return cmp.Compare(a.want, b.want) })
		want, weight, off := make([]float64, len(all)), make([]float64, len(all)), make([]int, len(all))
		for k, a := range all {
			want[k], weight[k] = float64(a.want), 1
			if k > 0 {
				off[k] = off[k-1] + labelRoom(l.edges[all[k-1].e.edge])
			}
		}
		last := off[len(off)-1]
		for k, x := range spread(want, weight, off) {
			all[k].e.port = clamp(x-off[k], lo, hi+3-labelRoom(l.edges[all[len(all)-1].e.edge])-last) + off[k]
		}
	}
}

// tracks gives each link that goes aside a row, with no other in it where it goes. A line that comes
// down in a column must turn aside above the row from which another goes down in the same column.
func (l *layout) tracks(links []link) int {
	lo, hi := make([]int, len(links)), make([]int, len(links))
	arrives := make(map[int]int) // column -> link
	open := 0
	for k := range links {
		ln := &links[k]
		lo[k], hi[k], ln.track = ln.port, ln.port, -1
		for _, e := range ln.to {
			lo[k], hi[k] = min(lo[k], e.port), max(hi[k], e.port)
			arrives[e.port] = k
		}
		if lo[k] < hi[k] {
			open++
		}
	}
	waits := make([][]int, len(links)) // for those that must be above
	for k := range links {
		if d, ok := arrives[links[k].port]; ok && d != k && lo[k] < hi[k] && lo[d] < hi[d] {
			waits[d] = append(waits[d], k)
		}
	}
	byLeft := make([]int, len(links))
	for k := range byLeft {
		byLeft[k] = k
	}
	slices.SortStableFunc(byLeft, func(a, b int) int { return cmp.Compare(lo[a], lo[b]) })
	for track := 0; open > 0; track++ {
		var now []int
		end := math.MinInt / 2
		for _, k := range byLeft {
			if lo[k] == hi[k] || links[k].track >= 0 || lo[k] <= end+1 ||
				slices.ContainsFunc(waits[k], func(w int) bool { return links[w].track < 0 || slices.Contains(now, w) }) {
				continue
			}
			links[k].track = track
			now = append(now, k)
			end = hi[k]
			open--
		}
		if len(now) == 0 {
			for _, k := range byLeft {
				if lo[k] < hi[k] && links[k].track < 0 {
					return links[k].from
				}
			}
		}
	}
	return -1
}

// draw turns the layers into cells.
func (l *layout) draw() *Drawing {
	d := &Drawing{Boxes: make([]Rect, len(l.boxes)), Routes: make([]Route, len(l.edges))}
	left := math.MaxInt
	for _, it := range l.items {
		left = min(left, it.x)
	}
	for i := range l.items {
		l.items[i].x -= left
		d.W = max(d.W, l.items[i].x+l.items[i].w)
	}
	ways := make([][]Point, len(l.items)) // how the line to an item came there
	y := 0
	for r, layer := range l.layers {
		tall := 0
		for _, i := range layer {
			if b := l.items[i].box; b >= 0 {
				d.Boxes[b] = Rect{l.items[i].x, y, l.items[i].w, l.boxes[b].H}
				tall = max(tall, l.boxes[b].H)
			}
		}
		y += tall
		d.H = y
		if len(l.links[r]) == 0 {
			continue
		}
		first, rows := y, 0
		for _, ln := range l.links[r] {
			rows = max(rows, ln.track+1)
			if l.nets[ln.net].up && l.items[ln.from].box >= 0 {
				first = y + 1 // a row for the heads of the arrows that go up
			}
		}
		arrive := first + rows
		for _, ln := range l.links[r] {
			var way []Point
			port := ln.port - left
			if b := l.items[ln.from].box; b >= 0 {
				way = []Point{{port, d.Boxes[b].Y + d.Boxes[b].H}}
			} else {
				way = ways[ln.from]
			}
			for _, to := range ln.to {
				on, at := slices.Clone(way), to.port-left
				if at != port {
					on = append(on, Point{port, first + ln.track}, Point{at, first + ln.track})
				}
				if to.edge < 0 {
					ways[to.item] = on
					continue
				}
				on = append(on, Point{at, arrive})
				label := Point{at + 2, arrive}
				size := len([]rune(l.edges[to.edge].Label))
				if it := l.items[to.item]; at+2+size > it.x+it.w && at-1-size >= it.x {
					label.X = at - 1 - size
				}
				d.Routes[to.edge] = Route{Points: on, Up: l.nets[ln.net].up, Label: label}
			}
		}
		y = arrive + 1
	}
	for i, rt := range d.Routes {
		if len(rt.Points) > 0 {
			d.W = max(d.W, rt.Label.X+len([]rune(l.edges[i].Label)))
		}
	}
	d.trace(l)
	return d
}

// The sides of a cell that a line goes out of.
const (
	upward = 1 << iota
	downward
	leftward
	rightward
)

var lineRunes = [16]rune{
	upward: '│', downward: '│', upward | downward: '│', leftward: '─', rightward: '─', leftward | rightward: '─',
	downward | rightward: '╭', downward | leftward: '╮', upward | rightward: '╰', upward | leftward: '╯',
	upward | downward | rightward: '├', upward | downward | leftward: '┤',
	downward | leftward | rightward: '┬', upward | leftward | rightward: '┴',
	upward | downward | leftward | rightward: '┼',
}

// trace draws the lines. Where two cross, the one that goes down is drawn over the other.
func (d *Drawing) trace(l *layout) {
	type piece struct {
		net, sides, edge int
		solid            bool
	}
	pieces := make(map[Point][]piece)
	add := func(p Point, net, sides, edge int) {
		e := l.edges[edge]
		for i := range pieces[p] {
			if c := &pieces[p][i]; c.net == net {
				c.sides |= sides
				c.solid = c.solid || !e.Dashed
				if e.Weight > l.edges[c.edge].Weight {
					c.edge = edge
				}
				return
			}
		}
		pieces[p] = append(pieces[p], piece{net, sides, edge, !e.Dashed})
	}
	for k, n := range l.nets {
		for _, e := range n.edges {
			pts := d.Routes[e].Points
			add(pts[0], k, upward, e)
			add(pts[len(pts)-1], k, downward, e)
			for i := 1; i < len(pts); i++ {
				a, b := pts[i-1], pts[i]
				dx, dy := cmp.Compare(b.X, a.X), cmp.Compare(b.Y, a.Y)
				out, in := downward, upward
				switch {
				case dx > 0:
					out, in = rightward, leftward
				case dx < 0:
					out, in = leftward, rightward
				}
				for a != b {
					add(a, k, out, e)
					a = Point{a.X + dx, a.Y + dy}
					add(a, k, in, e)
				}
			}
		}
	}
	d.Lines = make([][]Cell, d.H)
	cells := make([]Cell, d.H*d.W)
	for y := range d.Lines {
		d.Lines[y] = cells[y*d.W : (y+1)*d.W]
	}
	for p, all := range pieces {
		c := all[0]
		if len(all) > 1 && c.sides&(upward|downward) == 0 {
			c = all[1]
		}
		r := lineRunes[c.sides]
		if !c.solid {
			switch r {
			case '│':
				r = '┆'
			case '─':
				r = '┄'
			}
		}
		d.Lines[p.Y][p.X] = Cell{r, c.edge}
	}
	for i, rt := range d.Routes {
		if len(rt.Points) > 0 {
			head := '▼'
			if rt.Up {
				head = '▲'
			}
			tip := rt.Tip()
			d.Lines[tip.Y][tip.X] = Cell{head, i}
		}
	}
}
