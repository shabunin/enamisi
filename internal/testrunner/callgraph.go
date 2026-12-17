package testrunner

import (
	"cmp"
	"math"
	"slices"
)

// GraphOptions say how much of a profile its graph of calls shows.
type GraphOptions struct {
	Nodes        int     // at most so many functions
	NodeFraction float64 // none that takes less than this part of the total
	EdgeFraction float64 // no call that takes less than this part
}

// CallGraph is a profile with every function in it once, and who calls whom. Which functions and
// calls are worth showing is decided as `go tool pprof -dot` does it.
type CallGraph struct {
	Nodes []*GraphNode // the most telling first
	Edges []*GraphEdge
	Left  int // functions that are left out
}

// GraphNode is a function.
type GraphNode struct {
	Node    *FlameNode // the node of the function that takes the most
	Flat    float64
	Cum     float64
	In, Out []*GraphEdge // the most expensive first

	score int64
}

// GraphEdge is a call.
type GraphEdge struct {
	From, To *GraphNode
	Weight   float64
	Residual bool // there are functions between the two that are left out
	Inline   bool // compiled into the caller
}

// Graph makes the graph of calls of a profile.
func (p *FlameProfile) Graph(o GraphOptions) *CallGraph {
	if p.Root == nil {
		return &CallGraph{}
	}
	kept := make(map[string]bool)
	for _, r := range p.TopRows {
		if r.CumVal >= o.NodeFraction*p.TotalVal {
			kept[r.Node.fn] = true
		}
	}
	g := p.graphOf(kept)
	if o.Nodes > 0 && len(g.Nodes) > o.Nodes {
		g.sort()
		clear(kept)
		for _, n := range g.Nodes[:o.Nodes] {
			kept[n.Node.fn] = true
		}
		g = p.graphOf(kept)
	}
	g.sort()
	g.dropEdges(func(e *GraphEdge) bool { return e.Weight < o.EdgeFraction*p.TotalVal })
	g.dropRedundant()
	g.Left = len(p.TopRows) - len(g.Nodes)
	return g
}

// graphOf is the graph of the functions that are kept. A call by way of others is a residual edge.
func (p *FlameProfile) graphOf(kept map[string]bool) *CallGraph {
	g := &CallGraph{}
	byFunc := make(map[string]*GraphNode)
	for _, r := range p.TopRows {
		if kept[r.Node.fn] {
			n := &GraphNode{Node: r.Node, Flat: r.FlatVal, Cum: r.CumVal}
			byFunc[r.Node.fn] = n
			g.Nodes = append(g.Nodes, n)
		}
	}
	type pair struct{ from, to *GraphNode }
	edges := make(map[pair]*GraphEdge)
	onPath := make(map[pair]int)
	var walk func(n *FlameNode, caller *GraphNode, residual bool)
	walk = func(n *FlameNode, caller *GraphNode, residual bool) {
		cur := byFunc[n.fn]
		var on pair
		if cur == nil {
			residual = true
		} else {
			if caller != nil && caller != cur {
				on = pair{caller, cur}
				if onPath[on] == 0 { // recursion counts once
					e := edges[on]
					if e == nil {
						e = &GraphEdge{From: caller, To: cur, Inline: true}
						edges[on] = e
						g.Edges = append(g.Edges, e)
					}
					e.Weight += n.CumVal
					e.Residual = e.Residual || residual
					e.Inline = e.Inline && n.Inline
				}
				onPath[on]++
			}
			caller, residual = cur, false
		}
		for _, c := range n.Children {
			walk(c, caller, residual)
		}
		if on.to != nil {
			onPath[on]--
		}
	}
	for _, c := range p.Root.Children {
		walk(c, nil, false)
	}
	g.link()
	return g
}

// link gives the functions their calls.
func (g *CallGraph) link() {
	slices.SortFunc(g.Edges, func(a, b *GraphEdge) int {
		return cmp.Or(cmp.Compare(b.Weight, a.Weight), cmp.Compare(a.From.Node.fn, b.From.Node.fn), cmp.Compare(a.To.Node.fn, b.To.Node.fn))
	})
	for _, n := range g.Nodes {
		n.In, n.Out = nil, nil
	}
	for _, e := range g.Edges {
		e.From.Out = append(e.From.Out, e)
		e.To.In = append(e.To.In, e)
	}
}

func (g *CallGraph) dropEdges(drop func(*GraphEdge) bool) {
	g.Edges = slices.DeleteFunc(g.Edges, drop)
	g.link()
}

// sort puts the functions first that tell the most. One with a single caller that calls a single
// function and takes no time itself tells nothing.
func (g *CallGraph) sort() {
	for _, n := range g.Nodes {
		score := 0.0
		if len(n.In) == 0 {
			score++
		} else {
			score += entropy(n.In, 0)
		}
		if len(n.Out) == 0 {
			score++
		} else {
			score += entropy(n.Out, n.Flat)
		}
		n.score = int64(1e6 * (score*n.Cum + n.Flat)) // whole: rounding makes no order among equals
	}
	slices.SortStableFunc(g.Nodes, func(a, b *GraphNode) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(a.Node.fn, b.Node.fn))
	})
}

// entropy is how much the way the calls divide says.
func entropy(edges []*GraphEdge, self float64) float64 {
	total := self
	for _, e := range edges {
		total += e.Weight
	}
	score := 0.0
	add := func(v float64) {
		if v > 0 {
			score -= v / total * math.Log2(v/total)
		}
	}
	add(self)
	for _, e := range edges {
		add(e.Weight)
	}
	return score
}

// dropRedundant removes the residual edges between functions that other edges join already.
func (g *CallGraph) dropRedundant() {
	gone := make(map[*GraphEdge]bool)
	for i := len(g.Nodes) - 1; i >= 0; i-- {
		in := g.Nodes[i].In
		for j := len(in) - 1; j >= 0 && in[j].Residual; j-- { // none that is heavier than a direct one
			gone[in[j]] = true
			if !reaches(in[j].From, in[j].To, gone) {
				delete(gone, in[j])
			}
		}
	}
	g.dropEdges(func(e *GraphEdge) bool { return gone[e] })
}

// reaches reports whether calls lead from a function to another, without the edges that are gone.
func reaches(from, to *GraphNode, gone map[*GraphEdge]bool) bool {
	seen := map[*GraphNode]bool{to: true}
	queue := []*GraphNode{to}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		for _, e := range n.In {
			if gone[e] || seen[e.From] {
				continue
			}
			if e.From == from {
				return true
			}
			seen[e.From] = true
			queue = append(queue, e.From)
		}
	}
	return false
}
