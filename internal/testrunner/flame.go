package testrunner

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// ProfileMode selects what the Profiler panel measures and shows.
type ProfileMode string

const (
	ProfCPU       ProfileMode = "flame-cpu"
	ProfHeap      ProfileMode = "flame-heap"
	ProfMutex     ProfileMode = "flame-mutex"
	ProfGoroutine ProfileMode = "flame-goroutine" // time goroutines spend blocked
	ProfTop       ProfileMode = "top"
)

// FlameNode is a function in the tree of calls.
type FlameNode struct {
	Name     string
	FileLine string
	SelfVal  float64
	CumVal   float64 // SelfVal and that of all children
	Hotness  int     // 0..4
	Children []*FlameNode

	index map[string]*FlameNode
}

// child returns the child called name, made if needed.
func (n *FlameNode) child(name, fileLine string) *FlameNode {
	key := name + "\x00" + fileLine
	if c := n.index[key]; c != nil {
		return c
	}
	if n.index == nil {
		n.index = make(map[string]*FlameNode)
	}
	c := &FlameNode{Name: name, FileLine: fileLine}
	n.index[key] = c
	n.Children = append(n.Children, c)
	return c
}

// TopRow is a function in the table of the most expensive ones.
type TopRow struct {
	FuncName string
	FileLine string
	FlatVal  float64
	FlatPct  float64
	CumVal   float64
	CumPct   float64
}

// FlameProfile is a finished measurement. Without samples, Root is nil and Note says why.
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

	type fn struct{ flat, cum float64 }
	funcs := make(map[[2]string]*fn)
	onPath := make(map[[2]string]int)
	var walk func(n *FlameNode)
	walk = func(n *FlameNode) {
		key := [2]string{n.Name, n.FileLine}
		f := funcs[key]
		if f == nil {
			f = &fn{}
			funcs[key] = f
		}
		f.flat += n.SelfVal
		if onPath[key] == 0 { // recursion counts once
			f.cum += n.CumVal
		}
		onPath[key]++
		for _, c := range n.Children {
			walk(c)
		}
		onPath[key]--
	}
	for _, c := range root.Children {
		walk(c)
	}
	var rows []TopRow
	for key, f := range funcs {
		rows = append(rows, TopRow{
			FuncName: key[0], FileLine: key[1],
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

func finishTree(n *FlameNode, total float64) {
	n.Hotness = 0
	for i, share := range []float64{0.05, 0.15, 0.30, 0.50} {
		if n.CumVal >= share*total {
			n.Hotness = i + 1
		}
	}
	sort.SliceStable(n.Children, func(i, j int) bool { return n.Children[i].CumVal > n.Children[j].CumVal })
	for _, c := range n.Children {
		finishTree(c, total)
	}
}

// RenderASCIIFlameDiagram draws a profile: callers above what they call, as wide as the share of the
// total they and their callees take.
func RenderASCIIFlameDiagram(p *FlameProfile, width, maxRows int) []string {
	if p == nil || width < 20 || maxRows < 2 {
		return nil
	}
	if p.Root == nil {
		out := []string{"\x1b[38;5;214m" + p.Title + "\x1b[0m"}
		for _, ln := range p.Output {
			out = append(out, "  \x1b[38;5;250m"+ln+"\x1b[0m")
		}
		return out
	}
	hdr := fmt.Sprintf("\x1b[1;38;5;214m%s\x1b[0m  \x1b[38;5;245m%s", p.Title, FormatValue(p.TotalVal, p.Unit))
	if p.Note != "" {
		hdr += " · " + p.Note
	}
	out := []string{hdr + "\x1b[0m"}
	if p.Mode == ProfTop {
		return append(out, topTable(p, maxRows)...)
	}

	// The frames every sample goes through say nothing: start where the calls branch out.
	root := p.Root
	for len(root.Children) == 1 && root.Children[0].CumVal > 0.995*p.TotalVal && len(root.Children[0].Children) > 0 {
		root = root.Children[0]
	}
	palette := flamePaletteForMode(p.Mode)
	type span struct {
		node     *FlameNode
		col, end int
	}
	level := []span{{root, 0, width}}
	for len(level) > 0 && len(out) < maxRows {
		var line strings.Builder
		var next []span
		at := 0
		for _, sp := range level {
			line.WriteString(strings.Repeat(" ", sp.col-at))
			at = sp.end
			w := sp.end - sp.col
			label := fmt.Sprintf(" %s %.0f%%", sp.node.Name, 100*sp.node.CumVal/p.TotalVal)
			if utf8.RuneCountInString(label) > w {
				label = " " + sp.node.Name
			}
			style := palette[min(max(sp.node.Hotness, 0), len(palette)-1)]
			if w >= 4 {
				line.WriteString(style + padOrClipRunes(label, w-1) + "\x1b[0m\x1b[38;5;236m│\x1b[0m")
			} else {
				line.WriteString(style + padOrClipRunes("", w) + "\x1b[0m")
			}
			col := float64(sp.col)
			for _, c := range sp.node.Children {
				share := float64(w) * c.CumVal / sp.node.CumVal
				from, to := int(col+0.5), int(col+share+0.5)
				col += share
				if to > from {
					next = append(next, span{c, from, to})
				}
			}
		}
		out = append(out, line.String())
		level = next
	}
	return out
}

func topTable(p *FlameProfile, maxRows int) []string {
	out := []string{fmt.Sprintf("\x1b[1;38;5;81m%-40s %10s %7s %10s %7s  %s\x1b[0m", "FUNCTION", "SELF", "SELF%", "TOTAL", "TOTAL%", "WHERE")}
	for _, r := range p.TopRows {
		if len(out) >= maxRows {
			break
		}
		out = append(out, fmt.Sprintf("\x1b[38;5;252m%s\x1b[0m \x1b[38;5;214m%10s\x1b[0m \x1b[38;5;221m%6.1f%%\x1b[0m \x1b[38;5;81m%10s\x1b[0m \x1b[38;5;114m%6.1f%%\x1b[0m  \x1b[38;5;245m%s\x1b[0m",
			padOrClipRunes(r.FuncName, 40), FormatValue(r.FlatVal, p.Unit), r.FlatPct, FormatValue(r.CumVal, p.Unit), r.CumPct, r.FileLine))
	}
	return out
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

func flamePaletteForMode(mode ProfileMode) []string {
	var bg [5]int
	fg := 255
	switch mode {
	case ProfHeap:
		bg = [5]int{54, 91, 127, 163, 199}
	case ProfMutex:
		bg = [5]int{52, 88, 124, 160, 196}
	case ProfGoroutine:
		bg = [5]int{23, 29, 30, 31, 32}
	default:
		bg, fg = [5]int{58, 94, 130, 166, 160}, 230
	}
	var out []string
	for _, c := range bg {
		out = append(out, fmt.Sprintf("\x1b[48;5;%d;38;5;%dm", c, fg))
	}
	return out
}

func padOrClipRunes(s string, width int) string {
	r := []rune(s)
	if len(r) > width {
		if width <= 1 {
			return string(r[:width])
		}
		return string(r[:width-1]) + "…"
	}
	return s + strings.Repeat(" ", width-len(r))
}
