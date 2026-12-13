package ui

import (
	"strings"
	"testing"
)

func TestRuneWidthAndVisibleWidthEmoji(t *testing.T) {
	if got := RuneWidth('⚡'); got != 2 {
		t.Fatalf("expected RuneWidth('⚡') == 2, got %d", got)
	}
	if got := VisibleWidth(" ⚡ Tasks "); got != 10 {
		t.Fatalf("expected VisibleWidth(\" ⚡ Tasks \") == 10, got %d", got)
	}
	if got := VisibleWidth("\x1b[1;38;5;214m◆ Tasks\x1b[0m"); got != 7 {
		t.Fatalf("expected VisibleWidth for 1-cell glyph == 7, got %d", got)
	}
	trunc := TruncateANSI("A⚡B", 3)
	if VisibleWidth(trunc) > 3 {
		t.Fatalf("expected TruncateANSI to respect wide glyph cell width <= 3, got %d (%q)", VisibleWidth(trunc), trunc)
	}
}

// A byte order mark takes no cell in a terminal: counted as one, it would push the frame of the
// first line of such a file one cell to the right.
func TestMarksThatTakeNoPlace(t *testing.T) {
	for _, r := range []rune{0xFEFF, 0x200B, 0x200E, 0x2060} {
		if got := RuneWidth(r); got != 0 {
			t.Errorf("RuneWidth(%U) = %d, want 0", r, got)
		}
	}
	if got := VisibleWidth("\uFEFFbom first"); got != 9 {
		t.Errorf("a line that begins with a byte order mark is %d cells wide, want 9", got)
	}
}

func TestCanvasBlitClippingAndFloatingOverlay(t *testing.T) {
	c := NewCanvas(20, 6)
	c.Blit(Rect{X: 0, Y: 0, W: 10, H: 6}, []string{"LEFT-00000EXTRA", "LEFT-11111"}, "")
	c.Blit(Rect{X: 10, Y: 0, W: 10, H: 6}, []string{"RIGHT-0000", "RIGHT-1111"}, "")
	row0 := StripANSI(c.RenderRow(0, 20))
	if row0 != "LEFT-00000RIGHT-0000" {
		t.Fatalf("expected strict rect clipping between adjacent panes, got %q", row0)
	}

	// Opaque floating blit covers middle cells cleanly
	c.Blit(Rect{X: 5, Y: 0, W: 10, H: 1}, []string{"[FLOAT]"}, "\x1b[48;5;234m")
	row0After := StripANSI(c.RenderRow(0, 20))
	if !strings.HasPrefix(row0After, "LEFT-[FLOAT]   -0000") {
		t.Fatalf("expected floating pane to overwrite exact span cleanly, got %q", row0After)
	}
}

func TestWMTreeSplitTabbedStackedMoveFloatFullscreen(t *testing.T) {
	area := Rect{X: 0, Y: 1, W: 120, H: 34}
	tree := NewWMTree(area)

	top := tree.NewContainer(tree.Root, WMLayoutSplitH, 0.65)
	sidebar := tree.AddLeafDirect(top, WMPane{ID: "sidebar", Kind: "sidebar", Title: "Explorer"}, 0.25)
	editor1 := tree.AddLeafDirect(top, WMPane{ID: "editor:1", Kind: "editor", Title: "main.go"}, 0.75)
	bottom := tree.AddLeafDirect(tree.Root, WMPane{ID: "bottom", Kind: "bottom", Title: "Terminal"}, 0.35)
	tree.Focus(editor1)

	tree.Layout(area)
	if sidebar.WinRect.W+editor1.WinRect.W != area.W {
		t.Fatalf("expected top row widths to sum to %d, got %d + %d", area.W, sidebar.WinRect.W, editor1.WinRect.W)
	}
	if top.Rect.H+bottom.WinRect.H != area.H {
		t.Fatalf("expected vertical heights to sum to %d, got %d + %d", area.H, top.Rect.H, bottom.WinRect.H)
	}

	// Open Tasks split next to bottom
	tasks := tree.OpenSplit(bottom, WMLayoutSplitH, WMPane{ID: "tasks", Kind: "tasks", Title: "Tasks", Closable: true}, 0.40)
	tree.Layout(area)
	if len(tree.Shown()) != 4 {
		t.Fatalf("expected 4 visible tiled panes, got %d", len(tree.Shown()))
	}
	if tasks.WinRect.X != bottom.WinRect.X+bottom.WinRect.W {
		t.Fatalf("expected tasks tiled directly right of bottom, got bottom=%+v tasks=%+v", bottom.WinRect, tasks.WinRect)
	}

	// i3 FocusDir: left from tasks lands on bottom, up lands on sidebar/editor
	if got := tree.FocusDir(WMLeft); got != bottom {
		t.Fatalf("expected FocusDir(Left) from tasks -> bottom, got %v", got.Pane)
	}
	if got := tree.FocusDir(WMUp); got != editor1 && got != sidebar {
		t.Fatalf("expected FocusDir(Up) from bottom -> top pane, got %v", got.Pane)
	}

	// i3 Tabbed container layout hides inactive sibling and produces clickable DecoRect
	tree.Focus(tasks)
	tree.SetLayout(tasks, WMLayoutTabbed)
	tree.Layout(area)
	if len(tree.DecoratedContainers()) != 1 {
		t.Fatalf("expected 1 tabbed container with deco header, got %d", len(tree.DecoratedContainers()))
	}
	if tasks.DecoRect.H != 1 || bottom.DecoRect.H != 1 {
		t.Fatalf("expected 1-row tab headers for both children, got tasks=%+v bottom=%+v", tasks.DecoRect, bottom.DecoRect)
	}
	if bottom.Visible {
		t.Fatalf("expected inactive tabbed sibling not to be visible")
	}

	// Switch to Stacked layout -> 2 header rows
	tree.SetLayout(tasks, WMLayoutStacked)
	tree.Layout(area)
	if tasks.DecoRect.Y == bottom.DecoRect.Y {
		t.Fatalf("expected stacked title bars on distinct rows, got bottom.Y=%d tasks.Y=%d", bottom.DecoRect.Y, tasks.DecoRect.Y)
	}

	// Toggle back to SplitH, then test Floating and Fullscreen
	tree.ToggleLayout(tasks, "split")
	tree.Layout(area)
	if !bottom.Visible || !tasks.Visible {
		t.Fatalf("expected both panes visible after returning to split layout")
	}

	tree.ToggleFloating(tasks)
	tree.Layout(area)
	if !tree.IsFloating(tasks) {
		t.Fatalf("expected tasks to be floating")
	}
	shown := tree.Shown()
	if shown[len(shown)-1] != tasks {
		t.Fatalf("expected floating pane last in paint order")
	}

	tree.ToggleFloating(tasks)
	tree.ToggleFullscreen(tasks)
	tree.Layout(area)
	if len(tree.Shown()) != 1 || tree.Shown()[0] != tasks || tasks.WinRect != area {
		t.Fatalf("expected fullscreen tasks to occupy full area %+v, got %+v", area, tasks.WinRect)
	}

	// Remove tasks -> tidies and restores focus cleanly
	tree.Remove(tasks)
	tree.Layout(area)
	if tree.FindByPaneID("tasks") != nil {
		t.Fatalf("expected tasks removed from tree")
	}
	if len(tree.Shown()) != 3 {
		t.Fatalf("expected 3 remaining tiled panes, got %d", len(tree.Shown()))
	}
}

func TestWMTreeMouseResizeAndDivider(t *testing.T) {
	area := Rect{X: 0, Y: 1, W: 120, H: 34}
	tree := NewWMTree(area)
	top := tree.NewContainer(tree.Root, WMLayoutSplitH, 0.65)
	sb := tree.AddLeafDirect(top, WMPane{ID: "sidebar", Kind: "sidebar", Title: "Explorer", Closable: true}, 0.25)
	ed := tree.AddLeafDirect(top, WMPane{ID: "editor:1", Kind: "editor", Title: "main.go", Closable: true}, 0.75)
	bot := tree.AddLeafDirect(tree.Root, WMPane{ID: "bottom", Kind: "bottom", Title: "TERMINAL", Closable: true}, 0.35)
	tree.Layout(area)

	// 1. Find vertical divider between sidebar and editor and resize it right by 10 cols
	divX := ed.WinRect.X
	con, idx, horiz, ok := tree.FindSplitDividerAt(divX, ed.WinRect.Y+4)
	if !ok || !horiz || con != top || idx != 0 {
		t.Fatalf("expected horizontal split divider at x=%d, got ok=%v horiz=%v idx=%d", divX, ok, horiz, idx)
	}
	origSbW := sb.WinRect.W
	if !tree.ResizeSplitDivider(con, idx, 10) {
		t.Fatalf("expected ResizeSplitDivider(+10) to succeed")
	}
	tree.Layout(area)
	if sb.WinRect.W <= origSbW+5 {
		t.Fatalf("expected sidebar width to grow after divider drag (was %d, now %d)", origSbW, sb.WinRect.W)
	}

	// 2. Find horizontal divider between top row and bottom pane and drag it up
	divY := bot.WinRect.Y
	conV, idxV, horizV, okV := tree.FindSplitDividerAt(40, divY)
	if !okV || horizV || conV != tree.Root || idxV != 0 {
		t.Fatalf("expected vertical split divider at y=%d, got ok=%v horiz=%v idx=%d", divY, okV, horizV, idxV)
	}
	origBotH := bot.WinRect.H
	if !tree.ResizeSplitDivider(conV, idxV, -4) {
		t.Fatalf("expected vertical ResizeSplitDivider(-4) to succeed")
	}
	tree.Layout(area)
	if bot.WinRect.H <= origBotH {
		t.Fatalf("expected bottom height to grow when dragging divider up (was %d, now %d)", origBotH, bot.WinRect.H)
	}

	// 3. Float bottom pane and resize it with ResizeFloating
	tree.ToggleFloating(bot)
	tree.Layout(area)
	origW, origH := bot.WinRect.W, bot.WinRect.H
	if !tree.ResizeFloating(bot, 6, 3) {
		t.Fatalf("expected ResizeFloating(+6,+3) to succeed")
	}
	tree.Layout(area)
	if bot.WinRect.W != origW+6 || bot.WinRect.H != origH+3 {
		t.Fatalf("expected floating size (%d,%d), got (%d,%d)", origW+6, origH+3, bot.WinRect.W, bot.WinRect.H)
	}
}
