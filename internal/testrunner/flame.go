package testrunner

import (
	"fmt"
	"sort"
	"strings"
)

// ProfileMode selects what the Profiler panel measures.
type ProfileMode string

const (
	ProfCPU       ProfileMode = "flame-cpu"
	ProfHeap      ProfileMode = "flame-heap"
	ProfMutex     ProfileMode = "flame-mutex"
	ProfGoroutine ProfileMode = "flame-goroutine" // time goroutines spend blocked
)

// FlameNode is a function in the tree of calls.
type FlameNode struct {
	Name     string
	File     string // the source file, if the profiler knows it
	Line     int    // where the function is, or the line of it that took the most
	Inline   bool   // it was always compiled into its caller here
	SelfVal  float64
	CumVal   float64 // SelfVal and that of all children
	Hotness  int     // 0..4
	Parent   *FlameNode
	Children []*FlameNode // the most expensive first

	fn    string // the function: what nodes of one function have in common
	index map[string]*FlameNode
	lines map[int]float64 // what was measured at each line, where that is known
}

// Func identifies the function of a node, which may have many nodes in a tree.
func (n *FlameNode) Func() string { return n.fn }

// child returns the child for a function, made if needed.
func (n *FlameNode) child(name string) *FlameNode {
	if c := n.index[name]; c != nil {
		return c
	}
	if n.index == nil {
		n.index = make(map[string]*FlameNode)
	}
	c := &FlameNode{Name: name, fn: name}
	n.index[name] = c
	n.Children = append(n.Children, c)
	return c
}

// TopRow is a function in the table of the most expensive ones.
type TopRow struct {
	FuncName string
	FlatVal  float64
	FlatPct  float64
	CumVal   float64
	CumPct   float64
	Node     *FlameNode // the node of the function that takes the most
}

// FlameProfile is a finished measurement. Without samples, Root is nil and Title says why.
type FlameProfile struct {
	Mode     ProfileMode
	Title    string
	Note     string
	TotalVal float64
	Unit     string
	Root     *FlameNode
	TopRows  []TopRow
	Output   []string // what the program or its compiler printed, if something went wrong
}

func noProfile(title string, output []string) *FlameProfile {
	return &FlameProfile{Title: title, Output: output}
}

// newProfile finishes a tree whose nodes have only their SelfVal set.
func newProfile(title, unit, noteText string, root *FlameNode) *FlameProfile {
	total := sumTree(root)
	if total <= 0 {
		return noProfile(title+": nothing was measured", nil)
	}
	finishTree(root, total)

	type fn struct {
		flat, cum float64
		node      *FlameNode
	}
	funcs := make(map[string]*fn)
	onPath := make(map[string]int)
	var walk func(n *FlameNode)
	walk = func(n *FlameNode) {
		f := funcs[n.fn]
		if f == nil {
			f = &fn{}
			funcs[n.fn] = f
		}
		f.flat += n.SelfVal
		if onPath[n.fn] == 0 { // recursion counts once
			f.cum += n.CumVal
		}
		if f.node == nil || n.CumVal > f.node.CumVal {
			f.node = n
		}
		onPath[n.fn]++
		for _, c := range n.Children {
			walk(c)
		}
		onPath[n.fn]--
	}
	for _, c := range root.Children {
		walk(c)
	}
	var rows []TopRow
	for _, f := range funcs {
		rows = append(rows, TopRow{
			FuncName: f.node.Name, Node: f.node,
			FlatVal: f.flat, FlatPct: 100 * f.flat / total,
			CumVal: f.cum, CumPct: 100 * f.cum / total,
		})
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.FlatVal != b.FlatVal {
			return a.FlatVal > b.FlatVal
		}
		if a.CumVal != b.CumVal {
			return a.CumVal > b.CumVal
		}
		return a.FuncName < b.FuncName
	})
	return &FlameProfile{Title: title, Unit: unit, Note: noteText, TotalVal: total, Root: root, TopRows: rows}
}

func sumTree(n *FlameNode) float64 {
	n.CumVal = n.SelfVal
	for _, c := range n.Children {
		n.CumVal += sumTree(c)
	}
	return n.CumVal
}

// Hotness is how much a part of the total is, from 0 to 4.
func Hotness(v, total float64) (hot int) {
	for i, share := range []float64{0.05, 0.15, 0.30, 0.50} {
		if v >= share*total {
			hot = i + 1
		}
	}
	return hot
}

func finishTree(n *FlameNode, total float64) {
	n.Hotness = Hotness(n.CumVal, total)
	sort.SliceStable(n.Children, func(i, j int) bool { return n.Children[i].CumVal > n.Children[j].CumVal })
	n.index = nil
	most := 0.0
	for line, v := range n.lines {
		if v > most || v == most && line < n.Line {
			n.Line, most = line, v
		}
	}
	n.lines = nil
	for _, c := range n.Children {
		c.Parent = n
		finishTree(c, total)
	}
}

// ShortName is the name of a function without the path of its package: tui.(*App).Render.
func ShortName(name string) string {
	head := len(name)
	if i := strings.IndexAny(name, "([{< "); i >= 0 {
		head = i // a path further on belongs to a parameter of a type
	}
	return name[strings.LastIndexByte(name[:head], '/')+1:]
}

// FormatValue formats a measurement in a unit fit for its size.
func FormatValue(v float64, unit string) string {
	switch {
	case unit == "ms" && v >= 1000:
		v, unit = v/1000, "s"
	case unit == "ms" && v > 0 && v < 0.1:
		v, unit = v*1000, "µs"
	case unit == "KB" && v >= 1<<20:
		v, unit = v/(1<<20), "GB"
	case unit == "KB" && v >= 1<<10:
		v, unit = v/(1<<10), "MB"
	case unit == "instructions":
		return fmt.Sprintf("%.0f", v)
	}
	return fmt.Sprintf("%.1f%s", v, unit)
}
