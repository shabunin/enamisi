package fuzzy_test

import (
	"testing"

	"github.com/shabunin/enamisi/internal/fuzzy"
)

func TestZenOutranksResizeAndNoImportsNoise(t *testing.T) {
	zen := fuzzy.ScoreFields("ze", "zen", "Toggle distraction-free Zen Mode (Space Z)", "View")
	resize := fuzzy.ScoreFields("ze", "resize <+N|-N|reset>", "Resize focused panel width/height", "Panel")
	imports := fuzzy.ScoreFields("ze", "imports", "Organize Go imports with AST goimports (gi)", "Go")
	maxPanel := fuzzy.ScoreFields("ze", "max [panel]", "Maximize/restore active or named panel (Space m)", "Panel")
	fontPx := fuzzy.ScoreFields("ze", "font <px>", "Set terminal font size 9-32px (e.g. :font 16)", "View")

	if !zen.Matched {
		t.Fatalf("expected 'ze' to match 'zen'")
	}
	if !resize.Matched {
		t.Fatalf("expected 'ze' to match 'resize'")
	}
	if zen.Score <= resize.Score {
		t.Fatalf("expected 'zen' (%d) to rank strictly above 'resize' (%d)", zen.Score, resize.Score)
	}
	if imports.Matched {
		t.Fatalf("expected 'ze' NOT to match 'imports' via mid-word 'Organize' in description, got score=%d", imports.Score)
	}
	if maxPanel.Matched {
		t.Fatalf("expected 'ze' NOT to match 'max' via mid-word 'Maximize' in description, got score=%d", maxPanel.Score)
	}
	if fontPx.Matched {
		t.Fatalf("expected 'ze' NOT to match 'font' via mid-word 'size' in description, got score=%d", fontPx.Score)
	}
}

func TestWordPrefixInDescriptionStillWorks(t *testing.T) {
	// "org" IS a word prefix of "Organize Go imports", so searching ":org" finds ":imports"!
	imports := fuzzy.ScoreFields("org", "imports", "Organize Go imports with AST goimports (gi)", "Go")
	if !imports.Matched {
		t.Fatalf("expected 'org' to match ':imports' via word-prefix 'Organize'")
	}
	// "size" is a word prefix in "Set terminal font size", while ":resize" matches in primary command name!
	fontPx := fuzzy.ScoreFields("size", "font <px>", "Set terminal font size 9-32px", "View")
	resize := fuzzy.ScoreFields("size", "resize <+N|-N|reset>", "Resize focused panel width/height", "Panel")
	if !fontPx.Matched || !resize.Matched {
		t.Fatalf("expected 'size' to match both resize and font <px>")
	}
	if resize.Score <= fontPx.Score {
		t.Fatalf("expected primary match ':resize' (%d) to rank above description match ':font <px>' (%d)", resize.Score, fontPx.Score)
	}
}

func TestCamelCaseAndPathBasenameRanking(t *testing.T) {
	nc := fuzzy.Match("nc", "NewCalculator")
	other := fuzzy.Match("nc", "run_once_func")
	if !nc.Matched || !other.Matched {
		t.Fatalf("expected both CamelCase and scattered match to succeed")
	}
	if nc.Score <= other.Score {
		t.Fatalf("expected CamelCase 'NewCalculator' (%d) to outrank 'run_once_func' (%d)", nc.Score, other.Score)
	}

	// Path basename match must beat parent directory match
	baseHit := fuzzy.MatchPath("calc", "internal/math/calculator.go")
	dirHit := fuzzy.MatchPath("calc", "calc_pkg/readme.md")
	if !baseHit.Matched || !dirHit.Matched {
		t.Fatalf("expected both path matches to succeed")
	}
	if baseHit.Score <= dirHit.Score {
		t.Fatalf("expected basename match (%d) to beat parent-dir match (%d)", baseHit.Score, dirHit.Score)
	}
}

func TestMultiWordAndCommandHeadRanking(t *testing.T) {
	// Multi-word query across category + command
	res := fuzzy.ScoreFields("view zen", "zen", "Toggle distraction-free Zen Mode", "View")
	if !res.Matched {
		t.Fatalf("expected multi-word 'view zen' to match View/:zen")
	}
	// Exact command verb "font" should beat "font+" and "font-"
	fontExact := fuzzy.ScoreFields("font", "font <px>", "Set terminal font size", "View")
	fontPlus := fuzzy.ScoreFields("font", "font+", "Increase terminal font size", "View")
	if !fontExact.Matched || !fontPlus.Matched {
		t.Fatalf("expected 'font' to match both font <px> and font+")
	}
	if fontExact.Score <= fontPlus.Score {
		t.Fatalf("expected exact verb 'font <px>' (%d) to beat 'font+' (%d)", fontExact.Score, fontPlus.Score)
	}
}

func BenchmarkFuzzyMatchPath500(b *testing.B) {
	paths := make([]string, 500)
	dirs := []string{"internal/tui/", "internal/ui/", "internal/analysis/", "internal/editor/", "cmd/enamisi/"}
	names := []string{"calculator.go", "calculator_test.go", "windows.go", "canvas.go", "code_actions.go", "settings.go", "main.go", "vim.go", "git_panel.go", "doc_scan.go"}
	for i := range paths {
		paths[i] = dirs[i%len(dirs)] + names[i%len(names)]
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		hits := 0
		for _, p := range paths {
			if fuzzy.MatchPath("calctst", p).Matched {
				hits++
			}
		}
		if hits == 0 {
			b.Fatal("expected matches")
		}
	}
}

func BenchmarkFuzzyScoreFields80(b *testing.B) {
	type item struct{ cmd, desc, cat string }
	items := make([]item, 80)
	for i := range items {
		items[i] = item{cmd: "vsplit [file]", desc: "Vertical split window in workspace", cat: "Window"}
	}
	items[3] = item{cmd: "zen", desc: "Toggle Zen mode (Space Z)", cat: "View"}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for _, it := range items {
			_ = fuzzy.ScoreFields("ze", it.cmd, it.desc, it.cat)
		}
	}
}
