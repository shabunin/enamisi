package diagram

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
)

// text is a drawing with a letter in each box.
func (d *Drawing) text(edges []Edge) string {
	rows := make([][]rune, d.H)
	for y := range rows {
		rows[y] = []rune(strings.Repeat(" ", d.W))
		for x, c := range d.Lines[y] {
			if c.Rune != 0 {
				rows[y][x] = c.Rune
			}
		}
	}
	for i, b := range d.Boxes {
		for y := b.Y; y < b.Y+b.H; y++ {
			for x := b.X; x < b.X+b.W; x++ {
				rows[y][x] = rune('A' + i%26)
			}
		}
	}
	for i, r := range d.Routes {
		if len(r.Points) > 0 {
			copy(rows[r.Label.Y][r.Label.X:], []rune(edges[i].Label))
		}
	}
	var out strings.Builder
	for _, r := range rows {
		out.WriteString(strings.TrimRight(string(r), " ") + "\n")
	}
	return out.String()
}

// check reports what is wrong with a drawing: whatever the graph, it has to tell the truth.
func check(boxes []Box, edges []Edge, d *Drawing) error {
	const isBox, isLabel = -1, -2
	taken := make(map[Point]int)
	for i, b := range d.Boxes {
		if b.X < 0 || b.Y < 0 || b.X+b.W > d.W || b.Y+b.H > d.H || b.W < boxes[i].W || b.H != boxes[i].H {
			return fmt.Errorf("box %d is at %+v of %dx%d", i, b, d.W, d.H)
		}
		for y := b.Y; y < b.Y+b.H; y++ {
			for x := b.X; x < b.X+b.W; x++ {
				if _, ok := taken[Point{x, y}]; ok {
					return fmt.Errorf("box %d is over another", i)
				}
				taken[Point{x, y}] = isBox
			}
		}
	}
	// Lines that go the same way in a cell belong to the same box.
	type way struct {
		p      Point
		across bool
	}
	owner := make(map[way]string)
	turns := make(map[Point]string)
	for i, e := range edges {
		r := d.Routes[i]
		if e.From == e.To {
			if len(r.Points) > 0 {
				return fmt.Errorf("an arrow from box %d to itself", e.From)
			}
			continue
		}
		top, bottom, who := d.Boxes[e.From], d.Boxes[e.To], fmt.Sprint("from ", e.From)
		if r.Up {
			top, bottom, who = bottom, top, fmt.Sprint("edge ", i)
		}
		a, b := r.Points[0], r.Points[len(r.Points)-1]
		if a.Y != top.Y+top.H || a.X <= top.X || a.X >= top.X+top.W-1 || b.Y != bottom.Y-1 || b.X <= bottom.X || b.X >= bottom.X+bottom.W-1 {
			return fmt.Errorf("edge %d goes from %v to %v, the boxes are %+v and %+v", i, a, b, top, bottom)
		}
		if got := d.Lines[r.Tip().Y][r.Tip().X]; got.Edge != i || got.Rune != '▼' && got.Rune != '▲' {
			return fmt.Errorf("edge %d has no head: %q", i, got.Rune)
		}
		for k := 1; k < len(r.Points); k++ {
			p, q := r.Points[k-1], r.Points[k]
			if p.X != q.X && p.Y != q.Y || q.Y < p.Y {
				return fmt.Errorf("edge %d goes from %v to %v", i, p, q)
			}
			if k > 1 {
				if o, ok := turns[p]; ok && o != who {
					return fmt.Errorf("edge %d turns where another does, at %v", i, p)
				}
				turns[p] = who
			}
			for {
				if taken[p] == isBox {
					return fmt.Errorf("edge %d goes through a box at %v", i, p)
				}
				w := way{p, p.Y == q.Y && r.Points[k-1].X != q.X}
				if o, ok := owner[w]; ok && o != who {
					return fmt.Errorf("edge %d goes over the line %s at %v", i, o, p)
				}
				owner[w] = who
				if p == q {
					break
				}
				p = Point{p.X + sign(q.X-p.X), p.Y + sign(q.Y-p.Y)}
			}
		}
	}
	for i, e := range edges {
		r := d.Routes[i]
		for x := range len([]rune(e.Label)) {
			p := Point{r.Label.X + x, r.Label.Y}
			if len(r.Points) == 0 {
				break
			}
			if p.X < 0 || p.X >= d.W || taken[p] != 0 || d.Lines[p.Y][p.X].Rune != 0 {
				return fmt.Errorf("the label of edge %d is over something at %v", i, p)
			}
			taken[p] = isLabel
		}
	}
	return nil
}

func sign(v int) int { return max(-1, min(v, 1)) }

func TestLayout(t *testing.T) {
	boxes := []Box{{20, 2}, {16, 2}, {18, 2}, {12, 2}, {14, 2}}
	edges := []Edge{
		{From: 0, To: 1, Label: "50ms", Weight: 50}, {From: 0, To: 2, Label: "40ms", Weight: 40},
		{From: 1, To: 3, Label: "30ms", Weight: 30, Dashed: true}, {From: 2, To: 3, Label: "20ms", Weight: 20},
		{From: 0, To: 4, Label: "10ms", Weight: 10}, {From: 3, To: 4, Label: "9ms", Weight: 9},
		{From: 4, To: 1, Label: "5ms", Weight: 5}, {From: 2, To: 2, Label: "itself"},
	}
	d := Layout(boxes, edges)
	t.Logf("\n%s", d.text(edges))
	if err := check(boxes, edges, d); err != nil {
		t.Error(err)
	}
	if !d.Routes[6].Up || d.Routes[0].Up {
		t.Error("the arrow that closes the circle is the one that goes up")
	}
}

// A chain is a straight line, and a box alone has no lines.
func TestLayoutOfAChain(t *testing.T) {
	boxes := []Box{{30, 2}, {10, 2}, {25, 2}, {40, 2}}
	edges := []Edge{{From: 0, To: 1, Label: "1s"}, {From: 1, To: 2, Label: "1s"}}
	d := Layout(boxes, edges)
	if err := check(boxes, edges, d); err != nil {
		t.Error(err)
	}
	for i, r := range d.Routes {
		if len(r.Points) != 2 && r.Points[0] != r.Points[len(r.Points)-1] {
			t.Errorf("edge %d has corners:\n%s", i, d.text(edges))
		}
	}
	if d := Layout(nil, nil); d.H != 0 || len(d.Boxes) != 0 {
		t.Error("no boxes")
	}
}

func randomGraph(rng *rand.Rand, n, extra int) ([]Box, []Edge) {
	var boxes []Box
	var edges []Edge
	for range n {
		boxes = append(boxes, Box{8 + rng.IntN(35), 2})
	}
	seen := make(map[[2]int]bool)
	add := func(a, b int) {
		if !seen[[2]int{a, b}] {
			seen[[2]int{a, b}] = true
			w := rng.IntN(1000)
			edges = append(edges, Edge{From: a, To: b, Label: fmt.Sprintf("%dms", w), Weight: float64(w), Dashed: w%3 == 0})
		}
	}
	for i := 1; i < n; i++ {
		if rng.IntN(10) > 0 {
			add(rng.IntN(i), i)
		}
	}
	for range extra {
		add(rng.IntN(n), rng.IntN(n))
	}
	return boxes, edges
}

// Whatever the graph: no line over a box, over a label, or along another line.
func TestLayoutOfAnyGraph(t *testing.T) {
	for seed := range uint64(1500) {
		rng := rand.New(rand.NewPCG(seed, 1))
		n := 1 + rng.IntN(40)
		boxes, edges := randomGraph(rng, n, rng.IntN(n+1))
		d := Layout(boxes, edges)
		if err := check(boxes, edges, d); err != nil {
			t.Fatalf("seed %d: %v\n%s", seed, err, d.text(edges))
		}
	}
}

func TestLayoutIsFast(t *testing.T) {
	boxes, edges := randomGraph(rand.New(rand.NewPCG(7, 7)), 80, 70)
	start := time.Now()
	d := Layout(boxes, edges)
	if took := time.Since(start); took > time.Second {
		t.Errorf("80 boxes and %d arrows took %v", len(edges), took)
	} else {
		t.Logf("%dx%d in %v", d.W, d.H, took)
	}
}
