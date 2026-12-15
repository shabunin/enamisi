package ui_test

import (
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/ui"
)

func TestUIComponentLibraryPrimitives(t *testing.T) {
	// 1. ANSI measurement & fitting
	styled := ui.Badge("RUN", ui.VariantSuccess)
	if got := ui.VisibleWidth(styled); got != 5 {
		t.Fatalf("expected badge visible width 5, got %d", got)
	}
	fitted := ui.FitANSI(styled, 10)
	if got := ui.VisibleWidth(fitted); got != 10 {
		t.Fatalf("expected fitted width 10, got %d", got)
	}

	// 2. Box borders & dividers
	top := ui.BoxTopWithRight(" TITLE ", "[⤢]", 30, "\x1b[38;5;141m")
	row := ui.BoxRow(" hello", 30, "\x1b[38;5;141m")
	div := ui.BoxDivider(" SECTION ", "3", 30, "\x1b[38;5;141m")
	bot := ui.BoxBottom(" footer ", 30, "\x1b[38;5;141m")
	for name, line := range map[string]string{"top": top, "row": row, "div": div, "bot": bot} {
		if w := ui.VisibleWidth(line); w != 30 {
			t.Fatalf("expected %s exact width 30, got %d (%q)", name, w, ui.StripANSI(line))
		}
	}

	// 3. Stacked Accordion Section Header + inline action buttons + hitbox registration
	var hitboxes []ui.Hitbox
	sink := func(row, colStart, colEnd int, kind, payload string, line int) {
		hitboxes = append(hitboxes, ui.Hitbox{
			Row: row, ColStart: colStart, ColEnd: colEnd,
			Kind: kind, Payload: payload, Line: line,
		})
	}
	r := ui.Rect{X: 0, Y: 1, W: 36, H: 20}
	hdr := ui.RenderSectionHeader(r, 1, "\x1b[38;5;141m", ui.SectionHeaderSpec{
		Title:     "CHANGES",
		Count:     3,
		ShowCount: true,
		Expanded:  true,
		Focused:   true,
		Kind:      "git-tab",
		Payload:   "0",
		Line:      0,
		Actions: []ui.ButtonSpec{
			{Label: "+All", ShortLabel: "+A", Kind: "git-act", Payload: "stage-all", Variant: ui.VariantEmerald, Pad: true},
			{Label: "✓Commit", ShortLabel: "✓Cmt", Kind: "git-act", Payload: "commit", Variant: ui.VariantSuccess, Pad: true},
		},
	}, sink)
	if w := ui.VisibleWidth(hdr); w != 36 {
		t.Fatalf("expected section header exact width 36, got %d", w)
	}
	if !strings.Contains(ui.StripANSI(hdr), "▾ CHANGES (3)") {
		t.Fatalf("expected expanded accordion indicator `▾ CHANGES (3)`, got %q", ui.StripANSI(hdr))
	}
	if len(hitboxes) < 3 {
		t.Fatalf("expected hitboxes for section header and inline buttons, got %d", len(hitboxes))
	}

	// 4. Progress bar & responsive StatusBar truncation
	bar := ui.ProgressBar(50, 8, "", "")
	if ui.VisibleWidth(bar) != 8 || !strings.Contains(ui.StripANSI(bar), "████░░░░") {
		t.Fatalf("expected 50%% 8-cell progress bar, got %q", ui.StripANSI(bar))
	}
	sb := ui.StatusBar(50, "\x1b[48;5;235m", " NORMAL ", "Very long status message that would overflow", " 50% ████░░░░ ")
	if ui.VisibleWidth(sb) != 50 || !strings.Contains(ui.StripANSI(sb), "50% ████░░░░") {
		t.Fatalf("expected StatusBar to preserve right-side progress bar at 50 cols, got %q", ui.StripANSI(sb))
	}
}

func TestInteractiveModalAndFormControls(t *testing.T) {
	var hitboxes []ui.Hitbox
	sink := func(row, colStart, colEnd int, kind, payload string, line int) {
		hitboxes = append(hitboxes, ui.Hitbox{
			Row: row, ColStart: colStart, ColEnd: colEnd,
			Kind: kind, Payload: payload, Line: line,
		})
	}

	var out strings.Builder
	modalRect := ui.Rect{X: 10, Y: 4, W: 70, H: 12}
	ui.RenderInteractiveModal(&out, ui.ModalSpec{
		ID:       "settings",
		Rect:     modalRect,
		Title:    " Settings ",
		Closable: true,
	}, sink, func(body ui.Rect, s ui.HitboxSink) []string {
		return []string{
			ui.RenderFilterBar(body, 0, "", false, 10, "flt-focus", "flt-done", "flt-clear", s),
			ui.RenderSettingRow(body, 1, ui.SettingRowSpec{
				Index:        0,
				Key:          "theme",
				Label:        "Color Theme",
				Selected:     true,
				Control:      ui.SettingControlStepper,
				DisplayValue: "charm",
				SelectKind:   "row",
				PrevKind:     "prev",
				NextKind:     "next",
			}, s),
			ui.RenderSettingRow(body, 2, ui.SettingRowSpec{
				Index:      1,
				Key:        "expand_tabs",
				Label:      "Expand Tabs",
				Control:    ui.SettingControlToggle,
				BoolValue:  true,
				SelectKind: "row",
				ToggleKind: "toggle",
			}, s),
		}
	})

	rendered := ui.StripANSI(out.String())
	if !strings.Contains(rendered, "Settings") || !strings.Contains(rendered, "✕") {
		t.Fatalf("expected modal title and close badge in rendered output")
	}
	if !strings.Contains(rendered, "◀") || !strings.Contains(rendered, "▶") || !strings.Contains(rendered, "● ON") {
		t.Fatalf("expected stepper arrows and toggle switch in rendered modal")
	}

	// Verify hitbox z-order: modal-body registered first, then modal-close, then inner form controls
	findIdx := func(kind string) int {
		for i, hb := range hitboxes {
			if hb.Kind == kind {
				return i
			}
		}
		return -1
	}
	bodyIdx := findIdx("modal-body")
	closeIdx := findIdx("modal-close")
	prevIdx := findIdx("prev")
	nextIdx := findIdx("next")
	toggleIdx := findIdx("toggle")
	if bodyIdx < 0 || closeIdx <= bodyIdx || prevIdx <= bodyIdx || nextIdx <= bodyIdx || toggleIdx <= bodyIdx {
		t.Fatalf("expected modal-body (%d) before modal-close (%d) and form controls (%d, %d, %d)",
			bodyIdx, closeIdx, prevIdx, nextIdx, toggleIdx)
	}
}

func TestRenderTabBarOverflowKeepsActiveTabVisible(t *testing.T) {
	tabs := []ui.TabItem{
		{ID: "/w/go/main.go", Label: "1:main.go", Kind: "tab", Active: false},
		{ID: "/w/go/calculator.go", Label: "2:calculator.go", Kind: "tab", Active: false},
		{ID: "/w/go/calculator_test.go", Label: "3:calculator_test.go", Kind: "tab", Active: true},
	}

	var hitboxes []ui.Hitbox
	sink := func(row, colStart, colEnd int, kind, payload string, line int) {
		hitboxes = append(hitboxes, ui.Hitbox{
			Row: row, ColStart: colStart, ColEnd: colEnd,
			Kind: kind, Payload: payload, Line: line,
		})
	}

	// Width 46 cannot fit all 3 tabs (52 cols), so RenderTabBar must slide to keep 3:calculator_test.go visible.
	rendered, endCol := ui.RenderTabBar(0, 12, 57, tabs, " ", sink)
	plain := ui.StripANSI(rendered)
	if !strings.Contains(plain, "3:calculator_test.go") {
		t.Fatalf("expected active tab 3:calculator_test.go to stay visible on overflow, got %q", plain)
	}
	if !strings.Contains(plain, "‹1") {
		t.Fatalf("expected left overflow indicator ‹1 when tab 1 is hidden, got %q", plain)
	}
	if endCol > 58 {
		t.Fatalf("expected rendered tab bar to stay within maxEndCol+1=58, got %d", endCol)
	}
	// Verify clickable overflow badge targets the hidden tab (/w/go/main.go) and active tab hitbox is registered.
	foundHiddenTarget := false
	foundActiveTarget := false
	for _, hb := range hitboxes {
		if hb.Kind == "tab" && hb.Payload == "/w/go/main.go" {
			foundHiddenTarget = true
		}
		if hb.Kind == "tab" && hb.Payload == "/w/go/calculator_test.go" {
			foundActiveTarget = true
		}
	}
	if !foundHiddenTarget || !foundActiveTarget {
		t.Fatalf("expected hitboxes for hidden left overflow tab and active tab, got %+v", hitboxes)
	}

	// Ultra-narrow fallback: even when width is smaller than active tab alone, active tab still renders truncated.
	narrow, narrowEnd := ui.RenderTabBar(0, 12, 26, tabs, " ", nil)
	narrowPlain := ui.StripANSI(narrow)
	if !strings.Contains(narrowPlain, "3:calc") || narrowEnd > 27 {
		t.Fatalf("expected truncated active tab in narrow width, got %q (endCol=%d)", narrowPlain, narrowEnd)
	}
}

func TestWrapText(t *testing.T) {
	lines := ui.WrapText("Inspect compiled machine instructions with objdump", 22)
	if len(lines) < 3 {
		t.Fatalf("expected word wrap into >=3 lines, got %q", lines)
	}
	for _, ln := range lines {
		if w := ui.VisibleWidth(ln); w > 22 {
			t.Fatalf("wrapped line exceeds maxCols=22 (got %d): %q", w, ln)
		}
	}
	rejoined := strings.Join(lines, " ")
	if rejoined != "Inspect compiled machine instructions with objdump" {
		t.Fatalf("expected lossless word wrap, got %q", rejoined)
	}

	// Single token longer than maxCols splits cleanly
	longLines := ui.WrapText("supercalifragilistic", 8)
	if len(longLines) != 3 {
		t.Fatalf("expected 3 chunks for 20-char word at width 8, got %q", longLines)
	}
	if strings.Join(longLines, "") != "supercalifragilistic" {
		t.Fatalf("expected lossless hard wrap, got %q", longLines)
	}
}

func BenchmarkCanvasBlitAndRender(b *testing.B) {
	rowSample := "\x1b[38;5;240m│\x1b[0m \x1b[1;38;5;81m  42\x1b[0m \x1b[38;5;176mfunc\x1b[0m \x1b[38;5;117mComputeFib\x1b[0m(n \x1b[38;5;81mint\x1b[0m) \x1b[38;5;81mint\x1b[0m { \x1b[38;5;244m// iterative fibonacci\x1b[0m \x1b[38;5;176mreturn\x1b[0m a + b } \x1b[38;5;240m│\x1b[0m"
	lines := make([]string, 38)
	for i := range lines {
		lines[i] = rowSample
	}
	rect := ui.Rect{X: 0, Y: 0, W: 130, H: 38}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		c := ui.NewCanvas(130, 38)
		c.Blit(rect, lines, "")
		_ = c.RenderANSI()
	}
}

func BenchmarkFitANSI(b *testing.B) {
	s := "\x1b[38;5;176mfunc\x1b[0m \x1b[38;5;117mNewCalculator\x1b[0m() *\x1b[38;5;81mCalculator\x1b[0m { \x1b[38;5;176mreturn\x1b[0m &\x1b[38;5;81mCalculator\x1b[0m{} }"
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = ui.FitANSI(s, 80)
	}
}

func BenchmarkWrapText(b *testing.B) {
	s := "Inspect compiled machine instructions with objdump -d -S and verify register allocation across frames"
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = ui.WrapText(s, 48)
	}
}

func TestCanvasDiffAndZeroPointerSGR(t *testing.T) {
	c1 := ui.NewCanvas(24, 5)
	c2 := ui.NewCanvas(24, 5)

	lines1 := []string{
		"\x1b[1;3;38;2;120;200;255mRGBHello\x1b[0m",
		"\x1b[4;38;5;214;48;5;236mStatus\x1b[0m 日本",
		"RowThree",
	}
	r := ui.Rect{X: 0, Y: 0, W: 24, H: 5}
	c1.Blit(r, lines1, "")
	c2.Blit(r, lines1, "")

	if diff := c2.RenderDiffANSI(c1); diff != "" {
		t.Fatalf("expected empty diff for identical canvases, got %q", diff)
	}

	// Mutate only row 1 and verify diff emits row 2 (;1H) and includes updated RGB/text, without repainting row 1 or 3.
	c2.Reset(24, 5)
	lines2 := []string{
		lines1[0],
		"\x1b[4;38;5;214;48;5;236mUpdated\x1b[0m 日本",
		lines1[2],
	}
	c2.Blit(r, lines2, "")
	diff := c2.RenderDiffANSI(c1)
	if !strings.Contains(diff, "\x1b[2;1H") {
		t.Fatalf("expected row 2 cursor escape in diff, got %q", diff)
	}
	if strings.Contains(diff, "\x1b[1;1H") || strings.Contains(diff, "\x1b[3;1H") {
		t.Fatalf("expected unchanged rows 1 & 3 to be skipped in diff, got %q", diff)
	}
	if !strings.Contains(ui.StripANSI(diff), "Updated 日本") {
		t.Fatalf("expected updated text in diff, got %q", ui.StripANSI(diff))
	}
	full := c1.RenderANSI()
	if !strings.Contains(full, "38;2;120;200;255") || !strings.Contains(full, "38;5;214") {
		t.Fatalf("expected RGB and 256-color SGR codes preserved in RenderANSI, got %q", full)
	}
}

func TestSliceANSIHorizontalScroll(t *testing.T) {
	styled := "\x1b[38;5;176mfunc\x1b[0m \x1b[38;5;117mVeryLongIdentifierName\x1b[0m(x int)"
	sliced := ui.SliceANSI(styled, 5, 10)
	if got := ui.StripANSI(sliced); got != "VeryLongId" {
		t.Fatalf("expected 'VeryLongId' after skipping 5 cols and taking 10, got %q", got)
	}
	if !strings.Contains(sliced, "\x1b[38;5;117m") {
		t.Fatalf("expected active SGR color preserved in SliceANSI, got %q", sliced)
	}
}

// An accent that is a character of its own is drawn over the letter before it, and takes no cell.
func TestCanvasKeepsCombiningMarks(t *testing.T) {
	c := ui.NewCanvas(12, 2)
	c.Blit(ui.Rect{X: 0, Y: 0, W: 12, H: 2}, []string{"café \x1b[1me\x1b[0ḿ|", "́x"}, "")
	if got := strings.TrimRight(ui.StripANSI(c.RenderRow(0, 12)), " "); got != "café é|" {
		t.Errorf("row with accents: %q", got)
	}
	if got := strings.TrimRight(ui.StripANSI(c.RenderRow(1, 12)), " "); got != "x" {
		t.Errorf("a mark with no letter before it is left out: %q", got)
	}
	// The same row written again without the accent must not keep it.
	c.Blit(ui.Rect{X: 0, Y: 0, W: 12, H: 1}, []string{"cafe"}, "")
	if got := strings.TrimRight(ui.StripANSI(c.RenderRow(0, 12)), " "); got != "cafe" {
		t.Errorf("row written anew: %q", got)
	}
}

// The keys of the settings stand in one column, whatever the width of the control of a row.
func TestSettingRowKeysStandInOneColumn(t *testing.T) {
	for _, width := range []int{108, 70, 56} {
		body := ui.Rect{X: 1, Y: 1, W: width, H: 1}
		col := -1
		for _, spec := range []ui.SettingRowSpec{
			{Key: "theme", Label: "Color Theme", Control: ui.SettingControlStepper, DisplayValue: "charm"},
			{Key: "line_numbers", Label: "Line Numbers", Control: ui.SettingControlStepper, DisplayValue: "absolute"},
			{Key: "tab_width", Label: "Tab Width", Control: ui.SettingControlStepper, DisplayValue: "4", Selected: true},
			{Key: "show_code_lenses", Label: "Code Lenses", Control: ui.SettingControlToggle, BoolValue: true},
			{Key: "expand_tabs", Label: "Expand Tabs", Control: ui.SettingControlToggle},
		} {
			row := ui.StripANSI(ui.RenderSettingRow(body, 0, spec, nil))
			i := strings.Index(row, " "+spec.Key+" ")
			if width < 60 {
				// Too narrow for the keys: no row shows its own.
				if i >= 0 {
					t.Errorf("width %d: the row of %s shows its key, the others cannot: %q", width, spec.Key, row)
				}
				continue
			}
			if i < 0 {
				t.Fatalf("width %d: the row of %s does not show its key: %q", width, spec.Key, row)
			}
			if at := len([]rune(row[:i])); col >= 0 && at != col {
				t.Errorf("width %d: the key %s is in column %d, the ones before it in %d: %q", width, spec.Key, at, col, row)
			} else {
				col = at
			}
			if w := ui.VisibleWidth(row); w != width {
				t.Errorf("width %d: the row of %s is %d wide: %q", width, spec.Key, w, row)
			}
		}
	}
}
