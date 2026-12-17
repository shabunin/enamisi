package tui

import (
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/editor"
	"github.com/shabunin/enamisi/internal/testrunner"
	"github.com/shabunin/enamisi/internal/ui"
)

// What the Profiler measures (testrunner.ProfileMode) and how it is shown are chosen apart: one
// measurement can be looked at in every view, and the function that is selected stays selected.

// ProfileView is a way to show a profile.
type ProfileView string

const (
	ViewTop   ProfileView = "top"   // a table of the functions
	ViewGraph ProfileView = "graph" // each function once, with arrows to what it calls
	ViewFlame ProfileView = "flame" // callers above what they call, as wide as their share
	ViewTree  ProfileView = "tree"  // who calls whom, to fold and unfold
)

type profileViewInfo struct {
	view         ProfileView
	label, about string
}

var profileViews = []profileViewInfo{
	{ViewTop, "Top", "The functions that take the most."},
	{ViewGraph, "Graph", "Each function once, with arrows to what it calls."},
	{ViewFlame, "Flame", "Each function below its caller, as wide as its share."},
	{ViewTree, "Tree", "Who calls whom, to fold and unfold."},
}

var profileModes = []testrunner.ProfileMode{
	testrunner.ProfCPU, testrunner.ProfHeap, testrunner.ProfMutex, testrunner.ProfGoroutine,
}

// profileState is how one measurement is looked at.
type profileState struct {
	prof   *testrunner.FlameProfile
	sel    *testrunner.FlameNode // what is selected, in every view
	scroll map[ProfileView]int
	follow bool // the next frame shows what is selected
	height int  // rows of the body, when it was drawn last

	open     map[*testrunner.FlameNode]bool // unfolded in the tree
	treeRows []profileRow                   // nil: to be made again

	zoom       *testrunner.FlameNode // what the flame graph starts from; nil: where the calls branch out
	flame      [][]flameSpan
	flameWidth int
	flameAt    map[*testrunner.FlameNode][2]int // the row of a function in it, and its index there

	graph *profileGraph

	byTotal bool // the table is sorted by the total, not by what the functions take themselves
	topRows []testrunner.TopRow
	byFunc  map[string]testrunner.TopRow
}

// profileRow is a row of the tree.
type profileRow struct {
	node  *testrunner.FlameNode
	depth int
}

// flameSpan is a function in the flame graph: the columns from col to end.
type flameSpan struct {
	node     *testrunner.FlameNode
	col, end int
}

func newProfileState(p *testrunner.FlameProfile) *profileState {
	s := &profileState{
		prof: p, scroll: make(map[ProfileView]int), open: make(map[*testrunner.FlameNode]bool),
		topRows: slices.Clone(p.TopRows), byFunc: make(map[string]testrunner.TopRow),
	}
	for _, r := range p.TopRows {
		s.byFunc[r.Node.Func()] = r
	}
	// The tree is unfolded along the calls that take the most, to where the time goes several ways.
	for n := p.Root; n != nil && len(n.Children) > 0; n = n.Children[0] {
		s.open[n] = true
		if n.Children[0].CumVal < n.CumVal/2 {
			break
		}
	}
	return s
}

// profile is the measurement to show, or nil.
func (a *App) profile() *testrunner.FlameProfile { return a.FlameProfiles[a.ProfileMode] }

// profileState is the state of the measurement that is shown, or nil where there is nothing to select.
func (a *App) profileState() *profileState {
	p := a.profile()
	if p == nil || p.Root == nil {
		return nil
	}
	s := a.profileStates[a.ProfileMode]
	if s == nil || s.prof != p {
		s = newProfileState(p)
		if a.profileStates == nil {
			a.profileStates = make(map[testrunner.ProfileMode]*profileState)
		}
		a.profileStates[a.ProfileMode] = s
	}
	return s
}

func profileModeLabel(mode testrunner.ProfileMode) string {
	switch mode {
	case testrunner.ProfHeap:
		return "Heap"
	case testrunner.ProfMutex:
		return "Mutex"
	case testrunner.ProfGoroutine:
		return "Blocking"
	default:
		return "CPU"
	}
}

func profileModeDesc(mode testrunner.ProfileMode) string {
	switch mode {
	case testrunner.ProfHeap:
		return "Who allocates memory."
	case testrunner.ProfMutex:
		return "Where time is lost waiting for locks."
	case testrunner.ProfGoroutine:
		return "Where goroutines wait for channels and each other."
	default:
		return "Where time goes."
	}
}

// SelectProfileMode shows what was measured of a kind, and measures nothing.
func (a *App) SelectProfileMode(mode testrunner.ProfileMode) {
	a.ProfileMode = mode
	a.profileTyping = false
	a.focusProfiler()
	a.StatusMsg = "Profiler: " + profileModeLabel(mode)
}

// SelectProfileView shows the same measurement in another way.
func (a *App) SelectProfileView(view ProfileView) {
	a.ProfileView = view
	a.profileTyping = false
	a.focusProfiler()
	if s := a.profileState(); s != nil {
		s.reveal(view)
	}
	for _, v := range profileViews {
		if v.view == view {
			a.StatusMsg = fmt.Sprintf("Profiler: %s — %s", v.label, v.about)
		}
	}
}

func (a *App) focusProfiler() {
	a.BottomVisible = true
	a.BottomTab = "profiler"
	a.Focus = "bottom"
}

// cycleProfileView goes to the next view, or the one before.
func (a *App) cycleProfileView(delta int) {
	for i, v := range profileViews {
		if v.view == a.ProfileView {
			a.SelectProfileView(profileViews[(i+delta+len(profileViews))%len(profileViews)].view)
			return
		}
	}
}

// profileCommand is :flame: what to measure, how to show it, or both. A view alone shows what was
// measured already.
func (a *App) profileCommand(arg string) {
	mode, measure, parts := testrunner.ProfCPU, true, 0
	view := ProfileView("")
	var measureThis func() // what it names to measure, if it names that
	length := defaultServiceTime
	viewOnly := true // it names nothing to measure
	for _, given := range strings.Fields(arg) {
		word := strings.ToLower(given)
		switch word {
		case "cpu":
			mode, viewOnly = testrunner.ProfCPU, false
		case "heap", "alloc":
			mode, viewOnly = testrunner.ProfHeap, false
		case "mutex", "block":
			mode, viewOnly = testrunner.ProfMutex, false
		case "goroutine", "goroutines", "blocking":
			mode, viewOnly = testrunner.ProfGoroutine, false
		case "run", "program":
			measureThis = a.ProfileProgram
		case "test", "tests", "bench":
			measureThis = func() { a.ShowFlameProfile(mode) }
		case "now":
			a.profileSoFar()
			return
		default:
			if d, err := time.ParseDuration(word); err == nil && d > 0 {
				length = d
				continue
			}
			if strings.Contains(word, ":") {
				measureThis = func() { a.profileService(given, length) }
				continue
			}
			i := slices.IndexFunc(profileViews, func(v profileViewInfo) bool { return string(v.view) == word })
			if i < 0 && view == ViewGraph && a.graphOption(word, &parts) {
				continue
			}
			if i < 0 {
				a.StatusMsg = fmt.Sprintf("Not something to profile or a way to show it: %s", word)
				return
			}
			view = profileViews[i].view
		}
	}
	if viewOnly && (view != "" || measureThis != nil) {
		mode = a.ProfileMode
	}
	if view != "" {
		measure = !viewOnly || a.profileState() == nil
		a.SelectProfileView(view)
	}
	switch {
	case measureThis != nil:
		a.ProfileMode = mode
		measureThis()
	case measure:
		a.ProfileMode = mode
		a.profileWhatThereIs(mode)
	}
}

// reveal makes sure that what is selected can be seen in a view.
func (s *profileState) reveal(view ProfileView) {
	s.follow = true
	if s.sel == nil {
		return
	}
	switch view {
	case ViewTree:
		for n := s.sel.Parent; n != nil; n = n.Parent {
			s.open[n] = true
		}
		s.treeRows = nil
	case ViewFlame:
		if s.zoom != nil && !within(s.sel, s.zoom) {
			s.setZoom(nil)
		}
	}
}

// within reports whether n is root or is called from it.
func within(n, root *testrunner.FlameNode) bool {
	for ; n != nil; n = n.Parent {
		if n == root {
			return true
		}
	}
	return false
}

// rows are the rows of the tree that are not folded away.
func (s *profileState) rows() []profileRow {
	if s.treeRows == nil {
		var add func(n *testrunner.FlameNode, depth int)
		add = func(n *testrunner.FlameNode, depth int) {
			for _, c := range n.Children {
				s.treeRows = append(s.treeRows, profileRow{c, depth})
				if s.open[c] {
					add(c, depth+1)
				}
			}
		}
		add(s.prof.Root, 0)
	}
	return s.treeRows
}

func (s *profileState) setZoom(n *testrunner.FlameNode) {
	s.zoom, s.flame = n, nil
	s.scroll[ViewFlame] = 0
}

// flameRoot is the function that has the whole width.
func (s *profileState) flameRoot() *testrunner.FlameNode {
	if s.zoom != nil {
		return s.zoom
	}
	// The frames every sample goes through say nothing: start where the calls branch out.
	root := s.prof.Root
	for len(root.Children) == 1 && root.Children[0].CumVal > 0.995*s.prof.TotalVal && len(root.Children[0].Children) > 0 {
		root = root.Children[0]
	}
	return root
}

// maxFlameRows bounds what a deep recursion takes.
const maxFlameRows = 2000

// flameRows lays the flame graph out. What is narrower than a column is left out.
func (s *profileState) flameRows(width int) [][]flameSpan {
	if s.flame != nil && s.flameWidth == width {
		return s.flame
	}
	s.flame, s.flameWidth = nil, width
	s.flameAt = make(map[*testrunner.FlameNode][2]int)
	row := []flameSpan{{s.flameRoot(), 0, width}}
	for len(row) > 0 && len(s.flame) < maxFlameRows {
		var next []flameSpan
		for i, sp := range row {
			s.flameAt[sp.node] = [2]int{len(s.flame), i}
			col := float64(sp.col)
			for _, c := range sp.node.Children {
				share := float64(sp.end-sp.col) * c.CumVal / sp.node.CumVal
				from, to := int(col+0.5), int(col+share+0.5)
				col += share
				if to > from {
					next = append(next, flameSpan{c, from, to})
				}
			}
		}
		s.flame = append(s.flame, row)
		row = next
	}
	return s.flame
}

// flamePlace is where the selected function is in the flame graph, or the nearest caller of it
// that is wide enough to be drawn.
func (s *profileState) flamePlace() (row, i int) {
	for n := s.sel; n != nil; n = n.Parent {
		if at, ok := s.flameAt[n]; ok {
			return at[0], at[1]
		}
	}
	return 0, 0
}

// sortTop sorts the table the other way.
func (s *profileState) sortTop() {
	s.byTotal = !s.byTotal
	s.topRows = slices.Clone(s.prof.TopRows)
	if s.byTotal {
		sort.SliceStable(s.topRows, func(i, j int) bool { return s.topRows[i].CumVal > s.topRows[j].CumVal })
	}
	s.follow = true
}

// list is what a view has, in the order of its rows, and the index of what is selected in it. The
// table has a function once, and it is selected with any node of it.
func (s *profileState) list(view ProfileView) (nodes []*testrunner.FlameNode, at int) {
	at = -1
	add := func(n *testrunner.FlameNode, selected bool) {
		if selected && at < 0 {
			at = len(nodes)
		}
		nodes = append(nodes, n)
	}
	switch view {
	case ViewTop:
		for _, r := range s.topRows {
			add(r.Node, s.sel != nil && r.Node.Func() == s.sel.Func())
		}
	case ViewTree:
		for _, r := range s.rows() {
			add(r.node, r.node == s.sel)
		}
	case ViewGraph:
		if s.graph != nil {
			cur := s.graph.box(s.sel)
			for _, i := range s.graph.inOrder() {
				add(s.graph.calls.Nodes[i].Node, i == cur)
			}
		}
	case ViewFlame:
		row, i := s.flamePlace()
		for r, spans := range s.flame {
			for j, sp := range spans {
				add(sp.node, r == row && i == j)
			}
		}
	}
	return nodes, at
}

// place is the row of what is selected in the body of a view, and how many rows there are.
func (s *profileState) place(view ProfileView) (row, rows int) {
	switch view {
	case ViewFlame:
		row, _ = s.flamePlace()
		return row, len(s.flame)
	case ViewTree:
		row = slices.IndexFunc(s.rows(), func(r profileRow) bool { return r.node == s.sel })
		return max(row, 0), len(s.rows())
	}
	if s.sel != nil {
		row = slices.IndexFunc(s.topRows, func(r testrunner.TopRow) bool { return r.Node.Func() == s.sel.Func() })
	}
	return max(row, 0), len(s.topRows)
}

// profiling reports whether something is measured now, or is built to be.
func (a *App) profiling() bool {
	return a.activeBgJob("flame") != nil || a.activeBgJob("flame-build") != nil
}

// stopProfiling ends what is measured. Of a program that ran for it, the profile is shown.
func (a *App) stopProfiling() {
	a.cancelBgJobKind("flame-build")
	if a.cancelBgJobKind("flame") && a.profiled != nil {
		a.StatusMsg = "Stopped " + a.profiled.program.Name + ", reading its profile…"
	}
}

// handleProfilerKey handles a key in the Profiler and reports whether it had a meaning there.
func (a *App) handleProfilerKey(raw string) bool {
	if a.profileTyping {
		a.profileSearchKey(raw)
		return true
	}
	switch raw {
	case "v":
		a.cycleProfileView(1)
		return true
	case "V":
		a.cycleProfileView(-1)
		return true
	case "R":
		if !a.profiling() {
			a.ProfileProgram()
		}
		return true
	case "x":
		if a.profiling() {
			a.stopProfiling()
		}
		return true
	}
	s := a.profileState()
	if s == nil {
		return false
	}
	if a.PanelPendingG {
		if raw != "g" {
			return false
		}
		a.PanelPendingG = false
		a.moveInProfile(s, -1<<30)
		return true
	}
	half := max(1, s.height/2)
	switch raw {
	case "/":
		a.profileTyping, a.profileQuery = true, ""
	case "n":
		a.findInProfile(s, 1, false)
	case "N":
		a.findInProfile(s, -1, false)
	case "G", "\x1b[F", "\x1b[4~", "\x1bOF":
		a.moveInProfile(s, 1<<30)
	case "\x1b[H", "\x1b[1~", "\x1bOH":
		a.moveInProfile(s, -1<<30)
	case "d":
		a.moveInProfile(s, half)
	case "u":
		a.moveInProfile(s, -half)
	case "\r", "\n":
		if s.sel == nil {
			a.StatusMsg = "Nothing is selected: j/k select, r measures again"
			return true
		}
		a.openProfiled(s.sel, false)
	case "o":
		if s.sel != nil {
			a.openProfiled(s.sel, true)
		}
	default:
		switch a.ProfileView {
		case ViewGraph:
			return a.graphKey(s, raw)
		case ViewFlame:
			return a.flameKey(s, raw)
		case ViewTree:
			return a.profileTreeKey(s, raw)
		}
		switch raw {
		case "j", "\x1b[B":
			a.moveInProfile(s, 1)
		case "k", "\x1b[A":
			a.moveInProfile(s, -1)
		case "h", "l", "\x1b[C", "\x1b[D": // they move in the other views, and go to no other tab here
		case "s":
			s.sortTop()
			a.StatusMsg = "Sorted by what the functions take themselves"
			if s.byTotal {
				a.StatusMsg = "Sorted by what the functions take with all they call"
			}
		default:
			return false
		}
	}
	return true
}

// moveInProfile selects what is delta rows further on.
func (a *App) moveInProfile(s *profileState, delta int) {
	if a.ProfileView == ViewGraph {
		a.panProfile(s, 0, delta)
		return
	}
	s.follow = true
	if a.ProfileView == ViewFlame {
		if len(s.flame) == 0 {
			return
		}
		row, i := s.flamePlace()
		col := s.flame[row][i].col
		row = clampInt(row+delta, 0, len(s.flame)-1)
		best := s.flame[row][0]
		for _, sp := range s.flame[row] { // the one below or above, or the nearest on the left
			if sp.col <= col {
				best = sp
			}
		}
		s.sel = best.node
		return
	}
	nodes, at := s.list(a.ProfileView)
	if len(nodes) == 0 {
		return
	}
	s.sel = nodes[clampInt(at+delta, 0, len(nodes)-1)]
}

func (a *App) flameKey(s *profileState, raw string) bool {
	if len(s.flame) == 0 {
		return false
	}
	row, i := s.flamePlace()
	cur := s.flame[row][i].node
	if s.sel != cur && s.sel != nil && raw != "z" { // too narrow to be seen: go on from its caller
		s.sel = cur
	}
	s.follow = true
	switch raw {
	case "j", "\x1b[B": // the widest of those it calls
		if s.sel == nil {
			s.sel = cur
		} else if len(cur.Children) > 0 && row+1 < len(s.flame) &&
			slices.ContainsFunc(s.flame[row+1], func(sp flameSpan) bool { return sp.node == cur.Children[0] }) {
			s.sel = cur.Children[0]
		}
	case "k", "\x1b[A":
		if cur.Parent != nil {
			if row == 0 {
				s.setZoom(cur.Parent)
			}
			s.sel = cur.Parent
		}
	case "l", "\x1b[C":
		s.sel = s.flame[row][min(i+1, len(s.flame[row])-1)].node
	case "h", "\x1b[D":
		s.sel = s.flame[row][max(i-1, 0)].node
	case "z":
		a.zoomProfile(s)
	case "Z", "\x7f", "\b":
		s.setZoom(nil)
		a.StatusMsg = "The whole profile"
	default:
		return false
	}
	return true
}

// zoomProfile gives what is selected the whole width, or ends it.
func (a *App) zoomProfile(s *profileState) {
	if s.sel == nil || s.sel == s.flameRoot() {
		s.setZoom(nil)
		a.StatusMsg = "The whole profile"
		return
	}
	s.setZoom(s.sel)
	a.StatusMsg = fmt.Sprintf("Only %s — k goes out, Z shows the whole profile", testrunner.ShortName(s.sel.Name))
}

func (a *App) profileTreeKey(s *profileState, raw string) bool {
	switch raw {
	case "j", "\x1b[B":
		a.moveInProfile(s, 1)
	case "k", "\x1b[A":
		a.moveInProfile(s, -1)
	case "l", "\x1b[C":
		switch {
		case s.sel == nil:
			a.moveInProfile(s, 1)
		case len(s.sel.Children) > 0 && s.open[s.sel]:
			s.sel = s.sel.Children[0]
		case len(s.sel.Children) > 0:
			s.fold(s.sel, false)
		}
		s.follow = true
	case "h", "\x1b[D":
		switch {
		case s.sel == nil:
		case s.open[s.sel] && len(s.sel.Children) > 0:
			s.fold(s.sel, true)
		case s.sel.Parent != nil && s.sel.Parent != s.prof.Root:
			s.sel = s.sel.Parent
		}
		s.follow = true
	case "e":
		n := s.sel
		if n == nil {
			n = s.prof.Root
		}
		s.unfoldAll(n)
		s.follow = true
	case "c":
		clear(s.open)
		s.treeRows = nil
		for s.sel != nil && s.sel.Parent != nil && s.sel.Parent != s.prof.Root {
			s.sel = s.sel.Parent
		}
		s.follow = true
	default:
		return false
	}
	return true
}

func (s *profileState) fold(n *testrunner.FlameNode, folded bool) {
	if folded {
		delete(s.open, n)
	} else {
		s.open[n] = true
	}
	s.treeRows = nil
}

func (s *profileState) unfoldAll(n *testrunner.FlameNode) {
	s.open[n] = true
	s.treeRows = nil
	for _, c := range n.Children {
		if len(c.Children) > 0 {
			s.unfoldAll(c)
		}
	}
}

// profileSearchKey handles a key while the name to look for is typed.
func (a *App) profileSearchKey(raw string) {
	switch raw {
	case "\x1b", "\x03":
		a.profileTyping, a.profileQuery = false, ""
		return
	case "\r", "\n":
		a.profileTyping = false
		return
	case "\x7f", "\b":
		a.profileQuery = dropLastRune(a.profileQuery)
	case "\x15":
		a.profileQuery = ""
	default:
		if !isTypedText(raw) {
			return
		}
		a.profileQuery += raw
	}
	if s := a.profileState(); s != nil {
		a.findInProfile(s, 1, true)
	}
}

func (a *App) profileMatches(name string) bool {
	return a.profileQuery != "" && strings.Contains(strings.ToLower(testrunner.ShortName(name)), strings.ToLower(a.profileQuery))
}

// findInProfile selects the next function with the name that is looked for, or the one before.
// While the name is typed, the one that is selected will do.
func (a *App) findInProfile(s *profileState, delta int, here bool) {
	if a.profileQuery == "" {
		return
	}
	nodes, at := s.list(a.ProfileView)
	if a.ProfileView == ViewTree { // what is folded away counts too
		nodes, at = nil, -1
		var walk func(n *testrunner.FlameNode)
		walk = func(n *testrunner.FlameNode) {
			for _, c := range n.Children {
				if c == s.sel {
					at = len(nodes)
				}
				nodes = append(nodes, c)
				walk(c)
			}
		}
		walk(s.prof.Root)
	}
	found, number := -1, 0
	for i := range nodes {
		k := (at + delta*(i+1)) % len(nodes)
		if here {
			k = (max(at, 0) + i) % len(nodes)
		}
		if k = (k + len(nodes)) % len(nodes); a.profileMatches(nodes[k].Name) {
			if found < 0 {
				found = k
			}
			number++
		}
	}
	if found < 0 {
		a.StatusMsg = fmt.Sprintf("No function with %q here", a.profileQuery)
		return
	}
	s.sel = nodes[found]
	s.reveal(a.ProfileView)
	a.StatusMsg = fmt.Sprintf("%d with %q  [n/N Next, Previous]", number, a.profileQuery)
}

// openProfiled goes to the source of a function: to the line that took the most, if it is known.
func (a *App) openProfiled(n *testrunner.FlameNode, keepFocus bool) {
	file, line := n.File, n.Line
	if file == "" && a.Index != nil { // C: the profile knows names only
		name, _, _ := strings.Cut(n.Name, ".") // the compiler adds .part.0 or .constprop.0
		for i := range a.Index.Symbols {
			if sym := &a.Index.Symbols[i]; sym.Name == name && sym.Kind == analysis.SymFunc && sym.FilePath != "" && !sym.Stdlib {
				file, line = sym.FilePath, sym.Line
				break
			}
		}
	}
	if !filepath.IsAbs(file) || !a.FS.Exists(file) {
		a.StatusMsg = "There is no source of " + testrunner.ShortName(n.Name) + " to go to"
		return
	}
	if a.MaximizedPanel == "bottom" && !keepFocus {
		a.MaximizedPanel = ""
	}
	if buf := a.ActiveBuffer(); buf != nil {
		a.rememberPlace(buf)
	}
	a.OpenFile(file)
	if buf := a.ActiveBuffer(); buf != nil {
		buf.Cursor = editor.Pos{Line: max(0, line-1)}
		buf.Clamp()
		buf.Cursor.Col = firstNonWhitespaceCol(buf.Lines[buf.Cursor.Line])
		buf.EnsureVisible(a.editorViewportHeight())
		a.syncActiveWindowFromBuffer()
	}
	if keepFocus {
		a.focusProfiler()
	}
	a.StatusMsg = fmt.Sprintf("%s (%s:%d)  [gb Back]", testrunner.ShortName(n.Name), filepath.Base(file), line)
}

// scrollProfile moves the view and leaves the selection where it is.
func (a *App) scrollProfile(delta int) {
	if s := a.profileState(); s != nil {
		s.scroll[a.ProfileView] = max(0, s.scroll[a.ProfileView]+delta)
		s.follow = false
	}
}

// clickProfile selects the function at a place of the screen. A click on what is selected already
// folds or unfolds it in the tree, and gives it the whole width in the flame graph.
func (a *App) clickProfile(col, row int) {
	s := a.profileState()
	a.profileTyping = false
	if s == nil || !a.profileBody.Contains(col, row) {
		return
	}
	col, row = col-a.profileBody.X, row-a.profileBody.Y+s.scroll[a.ProfileView]
	if a.ProfileView == ViewGraph {
		a.clickGraph(s, col, row)
		return
	}
	if a.ProfileView == ViewFlame {
		if row >= len(s.flame) {
			return
		}
		for _, sp := range s.flame[row] {
			if col >= sp.col && col < sp.end {
				if sp.node == s.sel {
					a.zoomProfile(s)
				}
				s.sel = sp.node
			}
		}
		return
	}
	nodes, at := s.list(a.ProfileView)
	if row >= len(nodes) {
		return
	}
	if n := nodes[row]; a.ProfileView == ViewTree && len(n.Children) > 0 && (row == at || col < profileIndent(s.rows()[row].depth, a.profileBody.W)+2) {
		s.fold(n, s.open[n])
	}
	s.sel = nodes[row]
}

// profileIndent is where the name of a function begins in the tree. Deep calls keep some room.
func profileIndent(depth, width int) int { return min(depth+1, max(1, width/3)) }

// renderProfilerBody draws the Profiler, and what is selected for the line below it.
func (a *App) renderProfilerBody(startRow, startCol, width, height int) (out []string, footer string) {
	if height <= 0 {
		return nil, ""
	}
	a.profileBody = Rect{}
	out = a.profilerToolbar(startRow, startCol, width)
	p, job := a.profile(), a.activeBgJob("flame")
	if job == nil {
		job = a.activeBgJob("flame-build")
	}
	if job != nil {
		out = append(out, a.renderBgJobPanelBanner(job))
	}
	switch {
	case p == nil && job == nil:
		out = append(out, fmt.Sprintf(" \x1b[1;38;5;214m%s\x1b[0m \x1b[38;5;245m— %s\x1b[0m", profileModeLabel(a.ProfileMode), profileModeDesc(a.ProfileMode)))
	case p != nil && p.Root == nil:
		lines := []string{" \x1b[38;5;214m" + p.Title + "\x1b[0m"}
		for _, ln := range p.Output {
			lines = append(lines, "  \x1b[38;5;250m"+ln+"\x1b[0m")
		}
		off := clampInt(a.bottomScrollOffset("profiler"), 0, max(0, len(lines)-(height-len(out))))
		a.setBottomScrollOffset("profiler", off)
		out = append(out, lines[off:]...)
	case p != nil:
		s := a.profileState()
		head := fmt.Sprintf(" \x1b[1;38;5;214m%s\x1b[0m  \x1b[38;5;245m%s", p.Title, profileValue(p.TotalVal, p.Unit))
		if p.Note != "" {
			head += " · " + p.Note
		}
		if a.ProfileView == ViewFlame && s.zoom != nil {
			head += " · only " + testrunner.ShortName(s.zoom.Name)
		}
		if a.ProfileView == ViewGraph {
			head = a.graphHead(s, startRow+len(out), startCol) + head
		}
		out = append(out, head+"\x1b[0m")
		if a.ProfileView == ViewTop || a.ProfileView == ViewTree {
			out = append(out, profileColumns(width, a.ProfileView, s.byTotal))
		}
		a.profileBody = Rect{X: startCol, Y: startRow + len(out), W: width, H: max(0, height-len(out))}
		if a.ProfileView == ViewGraph {
			out = append(out, a.renderGraph(s, a.profileBody.W, a.profileBody.H)...)
		} else {
			out = append(out, a.renderProfile(s, a.profileBody.W, a.profileBody.H)...)
		}
		footer = a.profileFooter(s)
	}
	return out[:min(len(out), height)], footer
}

// profilerToolbar draws the buttons: what is measured, and how it is shown. Where they do not fit
// in a row, they take two.
func (a *App) profilerToolbar(startRow, startCol, width int) []string {
	var lines []string
	var tb strings.Builder
	row, col := startRow, startCol
	button := func(kind, payload, label, style, hintStyle string, hintColor int) {
		st := style + " " + label + " \x1b[0m"
		if hint, ok := a.uiHintFor(kind, payload); ok {
			if hintColor > 0 {
				st = a.formatColorBadge(hint, hintColor, "") + st
			} else {
				st = a.formatHintBadge(hint, false) + hintStyle + " " + label + " \x1b[0m"
			}
		}
		w := VisibleWidth(st)
		a.addHitbox(row, col, col+w-1, kind, payload, 0)
		tb.WriteString(st + " ")
		col += w + 1
	}
	const plain, hinted = "\x1b[48;5;236;38;5;250m", "\x1b[48;5;53;38;5;255m"
	for _, m := range profileModes {
		if m == a.ProfileMode {
			button("prof-mode", string(m), profileModeLabel(m), "\x1b[1;48;5;166;38;5;231m", "", 208)
		} else {
			button("prof-mode", string(m), profileModeLabel(m), plain, hinted, 0)
		}
	}
	// Choosing what to measure measures nothing: Run does.
	const run = "\x1b[1;48;5;28;38;5;231m"
	switch {
	case a.profiling():
		button("prof-stop", "", "■ Stop", "\x1b[1;48;5;124;38;5;231m", "", 196)
		if a.profiled != nil {
			button("prof-now", "", "● So Far", run, "", 40)
		}
	case analysis.DetectLang(a.ActiveFile) == analysis.LangGo:
		button("prof-program", "", "▶ Run", run, "", 40)
		button("prof-run", string(a.ProfileMode), "▶ Tests", run, "", 40)
	default:
		button("prof-run", string(a.ProfileMode), "▶ Run", run, "", 40)
	}
	views := 0
	for _, v := range profileViews {
		views += len(v.label) + 3
	}
	if col-startCol+2+views <= width {
		tb.WriteString("\x1b[38;5;240m│\x1b[0m ")
		col += 2
	} else {
		lines = append(lines, tb.String())
		tb.Reset()
		row, col = row+1, startCol
	}
	for _, v := range profileViews {
		if v.view == a.ProfileView {
			button("prof-view", string(v.view), v.label, "\x1b[1;48;5;25;38;5;231m", "", 39)
		} else {
			button("prof-view", string(v.view), v.label, plain, hinted, 0)
		}
	}
	return append(lines, tb.String())
}

// profileValue is a measurement, short: 0, 10ms, 1.5s.
func profileValue(v float64, unit string) string {
	if v == 0 {
		return "0"
	}
	out := testrunner.FormatValue(v, unit)
	if i := strings.Index(out, ".0"); i > 0 && (i+2 == len(out) || out[i+2] < '0' || out[i+2] > '9') {
		out = out[:i] + out[i+2:]
	}
	return out
}

// The numbers of a row of the table and of the tree: 37 columns, or the total only where it is narrow.
func profileNumbers(width int, self, selfPct, total, totalPct string) string {
	if width < 64 {
		return fmt.Sprintf(" %9s %6s ", total, totalPct)
	}
	return fmt.Sprintf(" %9s %6s  %9s %6s ", self, selfPct, total, totalPct)
}

func profileColumns(width int, view ProfileView, byTotal bool) string {
	self, total := "SELF", "TOTAL"
	if view == ViewTop {
		if byTotal {
			total = "▾ TOTAL"
		} else {
			self = "▾ SELF"
		}
	}
	nums := profileNumbers(width, self, "SELF%", total, "TOTAL%")
	return "\x1b[1;38;5;81m" + ui.FitANSI(" FUNCTION", max(0, width-VisibleWidth(nums))) + nums + "\x1b[0m"
}

// renderProfile draws the rows of a view that are to be seen.
func (a *App) renderProfile(s *profileState, width, height int) []string {
	view := a.ProfileView
	if view == ViewFlame {
		s.flameRows(width)
	}
	row, rows := s.place(view)
	s.height = height
	off := s.scroll[view]
	if s.follow {
		s.follow = false
		if row < off {
			off = row
		} else if row >= off+height {
			off = row - height + 1
		}
	}
	off = clampInt(off, 0, max(0, rows-height))
	s.scroll[view] = off

	var shown *testrunner.FlameNode // what is selected, or the caller of it that can be seen
	if view == ViewFlame && s.sel != nil {
		row, i := s.flamePlace()
		shown = s.flame[row][i].node
	}
	var out []string
	focused := a.Focus == "bottom" && a.BottomTab == "profiler"
	for r := off; r < min(rows, off+height); r++ {
		switch view {
		case ViewFlame:
			out = append(out, a.flameLine(s, r, shown))
		case ViewTree:
			t := s.rows()[r]
			mark := "  "
			if len(t.node.Children) > 0 {
				mark = "▸ "
				if s.open[t.node] {
					mark = "▾ "
				}
			}
			out = append(out, a.profileLine(s, width, strings.Repeat(" ", profileIndent(t.depth, width))+mark, t.node,
				t.node.SelfVal, t.node.CumVal, t.node == s.sel, focused))
		case ViewTop:
			t := s.topRows[r]
			out = append(out, a.profileLine(s, width, " ", t.Node, t.FlatVal, t.CumVal, s.sel != nil && r == row, focused))
		}
	}
	return out
}

// profileLine is a row of the table or the tree.
func (a *App) profileLine(s *profileState, width int, before string, n *testrunner.FlameNode, self, total float64, selected, focused bool) string {
	pct := func(v float64) string { return fmt.Sprintf("%.1f%%", 100*v/s.prof.TotalVal) }
	val := func(v float64) string { return profileValue(v, s.prof.Unit) }
	nums := profileNumbers(width, val(self), pct(self), val(total), pct(total))
	nameW := max(0, width-VisibleWidth(nums))
	name := testrunner.ShortName(n.Name)
	if n.Inline {
		name += " (inline)"
	}
	if room := nameW - VisibleWidth(before); VisibleWidth(name) > room {
		name = ui.TruncateANSI(name, max(0, room-1)) + "…"
	}
	if selected {
		return ui.ListRow("", ui.FitANSI(before+name, nameW)+nums, width, true, focused, false, "")
	}
	nameStyle := "\x1b[38;5;252m"
	if a.profileMatches(n.Name) {
		nameStyle = "\x1b[48;5;220;38;5;16m"
	}
	numStyle := []string{"\x1b[38;5;245m", "\x1b[38;5;250m", "\x1b[38;5;221m", "\x1b[38;5;214m", "\x1b[38;5;208m"}[clampInt(n.Hotness, 0, 4)]
	return ui.FitANSI("\x1b[38;5;245m"+before+"\x1b[0m"+nameStyle+name+"\x1b[0m", nameW) + numStyle + nums + "\x1b[0m"
}

// flameLine is a row of the flame graph.
func (a *App) flameLine(s *profileState, row int, shown *testrunner.FlameNode) string {
	palette := flamePalette(s.prof.Mode)
	var line strings.Builder
	at := 0
	for i, sp := range s.flame[row] {
		line.WriteString(strings.Repeat(" ", sp.col-at))
		at = sp.end
		w := sp.end - sp.col
		style := palette[clampInt(sp.node.Hotness, 0, 4)]
		gap := "\x1b[0m\x1b[38;5;236m│\x1b[0m"
		if ui.Ink() { // boxes of one gray that touch would be one box
			if (row+i)%2 == 1 {
				style = palette[5+clampInt(sp.node.Hotness, 0, 4)]
			}
			gap = "\x1b[0m "
		}
		switch {
		case sp.node == shown:
			style = "\x1b[1m" + profileSelected()
		case a.profileMatches(sp.node.Name):
			style = profileFound()
		}
		if w >= 4 {
			name := testrunner.ShortName(sp.node.Name)
			label := fmt.Sprintf(" %s %.0f%%", name, 100*sp.node.CumVal/s.prof.TotalVal)
			if VisibleWidth(label) > w-1 {
				label = " " + name
			}
			if VisibleWidth(label) > w-1 {
				label = ui.TruncateANSI(label, w-2) + "…"
			}
			line.WriteString(style + ui.FitANSI(label, w-1) + gap)
		} else if ui.Ink() && w > 1 {
			line.WriteString(style + strings.Repeat(" ", w-1) + gap)
		} else {
			line.WriteString(style + strings.Repeat(" ", w) + "\x1b[0m")
		}
	}
	return line.String()
}

// profileSelected is how the selected function is drawn, and profileFound those that were looked for.
func profileSelected() string {
	if ui.Ink() {
		return ui.InkFill(0) + ui.InkGray(255)
	}
	return "\x1b[48;5;231;38;5;16m"
}

func profileFound() string {
	if ui.Ink() {
		return "\x1b[1;4m" + ui.InkFill(255) + ui.InkGray(0)
	}
	return "\x1b[48;5;220;38;5;16m"
}

// flamePalette are the colors of a profile, by how much a function takes. On electronic ink each
// has a second one, a little darker.
func flamePalette(mode testrunner.ProfileMode) []string {
	if ui.Ink() {
		return inkFlame
	}
	bg, fg := [5]int{58, 94, 130, 166, 160}, 230
	switch mode {
	case testrunner.ProfHeap:
		bg, fg = [5]int{54, 91, 127, 163, 199}, 255
	case testrunner.ProfMutex:
		bg, fg = [5]int{52, 88, 124, 160, 196}, 255
	case testrunner.ProfGoroutine:
		bg, fg = [5]int{23, 29, 30, 31, 32}, 255
	}
	var out []string
	for _, c := range bg {
		out = append(out, fmt.Sprintf("\x1b[48;5;%d;38;5;%dm", c, fg))
	}
	return out
}

var inkFlame = func() (out []string) {
	for _, v := range []int{238, 212, 180, 110, 80, 222, 194, 162, 94, 62} {
		fg := 0
		if v < 130 {
			fg = 255
		}
		out = append(out, ui.InkFill(v)+ui.InkGray(fg))
	}
	return out
}()

// profileFooter tells all about what is selected, or takes the name that is looked for.
func (a *App) profileFooter(s *profileState) string {
	if a.profileTyping {
		return " \x1b[1;38;5;81m/\x1b[0m" + a.profileQuery + "\x1b[7m \x1b[0m "
	}
	n := s.sel
	if n == nil {
		return ""
	}
	self, total := n.SelfVal, n.CumVal
	whole := a.ProfileView == ViewTop || a.ProfileView == ViewGraph // of the function, not of one way to it
	if whole {
		if r, ok := s.byFunc[n.Func()]; ok {
			self, total = r.FlatVal, r.CumVal
		}
	}
	val := func(v float64) string {
		return fmt.Sprintf("%s %.1f%%", profileValue(v, s.prof.Unit), 100*v/s.prof.TotalVal)
	}
	out := fmt.Sprintf(" \x1b[1;38;5;252m%s\x1b[0m \x1b[38;5;214m%s\x1b[38;5;245m", testrunner.ShortName(n.Name), val(total))
	if !whole && n.Parent != nil {
		out += fmt.Sprintf(" · %.0f%% of its caller", 100*n.CumVal/n.Parent.CumVal)
	}
	out += " · itself " + val(self)
	if n.File != "" {
		out += fmt.Sprintf(" · %s:%d", filepath.Base(n.File), n.Line)
	}
	return out + "\x1b[0m "
}
