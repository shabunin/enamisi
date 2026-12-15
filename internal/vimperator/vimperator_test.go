package vimperator

import (
	"reflect"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/ui"
)

// Labels are typed one key after another, and the first that is whole is taken: none may begin
// another, none may come twice, and there is one for each target as long as there are any left.
func TestLabelsAreDistinctAndNoneBeginsAnother(t *testing.T) {
	const most = 400 // twenty keys, two of them at the most
	for count := -1; count <= most+50; count++ {
		labels := GenerateLabels(count)
		if want := min(max(count, 0), most); len(labels) != want {
			t.Fatalf("%d targets got %d labels, want %d", count, len(labels), want)
		}
		seen := map[string]bool{}
		for _, l := range labels {
			if l == "" || len(l) > 2 || strings.Trim(l, string(hintAlphabet)) != "" {
				t.Fatalf("%d targets: the label %q is not one or two keys of the alphabet", count, l)
			}
			if seen[l] {
				t.Fatalf("%d targets: the label %q comes twice", count, l)
			}
			seen[l] = true
		}
		for _, l := range labels {
			if len(l) == 2 && seen[l[:1]] {
				t.Fatalf("%d targets: the label %q begins %q", count, l[:1], l)
			}
		}
	}
	// The keys under the fingers come first, and one key is enough while there are few targets.
	if got := GenerateLabels(5); !reflect.DeepEqual(got, []string{"a", "s", "d", "f", "g"}) {
		t.Fatalf("five labels: %v", got)
	}
	if got := GenerateLabels(len(hintAlphabet)); len(got[len(got)-1]) != 1 {
		t.Fatalf("as many targets as keys take two keys: %v", got)
	}
}

// Lines keep the numbers they were given, everything else gets letters, and what there are no
// letters left for is not a target: it would have a label that cannot be typed.
func TestAssignLabels(t *testing.T) {
	targets := []HintTarget{
		{Symbol: "a", IsCode: true},
		{Label: "1", IsLine: true, Line: 0},
		{Action: ActionClickTab, Payload: "tab"},
		{Label: "2", IsLine: true, Line: 1},
		{IsLine: true, Line: 2}, // a line without a number is lettered
	}
	got := AssignLabels(targets)
	var labels []string
	for _, g := range got {
		labels = append(labels, g.Label)
	}
	if want := []string{"a", "1", "s", "2", "d"}; !reflect.DeepEqual(labels, want) {
		t.Fatalf("labels %v, want %v", labels, want)
	}
	if got[0].Symbol != "a" || got[2].Payload != "tab" || got[4].Line != 2 || targets[0].Label != "" {
		t.Fatalf("the targets are not the ones given, or the ones given were changed: %+v", got)
	}

	many := make([]HintTarget, 450)
	for i := range many {
		many[i].Line = i
	}
	many = append(many, HintTarget{Label: "7", IsLine: true})
	got = AssignLabels(many)
	if len(got) != 401 || got[400].Label != "7" || got[399].Line != 399 {
		t.Fatalf("450 targets and a line: %d are left, the last %+v", len(got), got[len(got)-1])
	}
}

func TestFilterByPrefix(t *testing.T) {
	targets := []HintTarget{{Label: "a"}, {Label: "sa"}, {Label: "sd"}, {Label: "12", IsLine: true}, {Label: "1", IsLine: true}}
	labels := func(ts []HintTarget) string {
		var out []string
		for _, x := range ts {
			out = append(out, x.Label)
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct{ prefix, matches, exact string }{
		{"", "a sa sd 12 1", ""},
		{"a", "a", "a"},
		{"s", "sa sd", ""},
		{"sd", "sd", "sd"},
		{"1", "12 1", "1"}, // a line number that begins another: both are shown, and Enter takes it
		{"12", "12", "12"},
		{"x", "", ""},
		{"sax", "", ""},
	} {
		matches, exact := FilterByPrefix(targets, c.prefix)
		got := ""
		if exact != nil {
			got = exact.Label
		}
		if labels(matches) != c.matches || got != c.exact {
			t.Errorf("prefix %q: matches %q and exact %q, want %q and %q", c.prefix, labels(matches), got, c.matches, c.exact)
		}
	}
	// What is found is a copy: changing it does not change the targets.
	if _, exact := FilterByPrefix(targets, "a"); exact != nil {
		exact.Label = "changed"
	}
	if targets[0].Label != "a" {
		t.Fatal("the target found is the one in the list, not a copy of it")
	}
}

func tokens(line string) string {
	var out []string
	for _, tok := range ExtractVisibleCodeTokens(line) {
		out = append(out, tok.Symbol)
	}
	return strings.Join(out, " ")
}

// A hint is put on each name of a line that can be jumped to: not on keywords, not on what is
// in a string, a character or a comment, and not on a name so close to the one before it that
// their labels would lie over each other.
func TestCodeTokens(t *testing.T) {
	for _, c := range []struct{ line, want string }{
		{"", ""},
		{"func main() {", "main"},
		{"\treturn nil, fmt.Errorf(\"no %s here\", name)", "fmt Errorf name"},
		{"if err != nil { // err is checked", "err"},
		{"x := `raw \" text` + after", "x after"},
		{"x := `raw text that does not end", "x"},
		{"s := \"a string that does not end", "s"},
		{"c := '\\'' + rest", "c rest"},
		{"path := \"a\\\\\" + tail", "path tail"},
		{"for _, item := range items {", "item items"},
		{"a.b.c.d", "a c"}, // b and d begin within three cells of the name before
		{"aaa.bbb.ccc", "aaa bbb ccc"},
		{"x1 := y_2 + _z", "x1 y_2 _z"},
		{"3 + 4*x", "x"},
		{"// only a comment", ""},
		{"url := \"http://host\" // and a comment", "url"},
	} {
		if got := tokens(c.line); got != c.want {
			t.Errorf("%q: names %q, want %q", c.line, got, c.want)
		}
	}
}

// The column of a hint is the cell the editor draws the name in: a tab is as wide as tabs are
// set to be, and a character as wide as the terminal draws it, whatever bytes it is made of.
func TestCodeTokenColumns(t *testing.T) {
	was := ui.CurrentTabWidth()
	t.Cleanup(func() { ui.SetRenderSettings("charm", was) })
	type at struct {
		sym       string
		raw, cell int
	}
	for _, c := range []struct {
		tab  int
		line string
		want []at
	}{
		{4, "\tfmt.Println(x)", []at{{"fmt", 1, 4}, {"Println", 5, 8}, {"x", 13, 16}}},
		{8, "\t\tcall(x)", []at{{"call", 2, 16}, {"x", 7, 21}}},
		{2, "\tif a {\tb()", []at{{"a", 4, 5}, {"b", 8, 10}}},
		// Cyrillic takes two bytes a letter and one cell.
		{4, "\tfmt.Println(\"привет, мир\", name)", []at{{"fmt", 1, 4}, {"Println", 5, 8}, {"name", 37, 31}}},
		{4, "\tимя := значение", []at{{"имя", 1, 4}, {"значение", 11, 11}}},
		// A CJK character takes three bytes and two cells.
		{4, "x := \"日本\" + width", []at{{"x", 0, 0}, {"width", 16, 14}}},
		{4, "c := '世' + after", []at{{"c", 0, 0}, {"after", 13, 12}}},
	} {
		ui.SetRenderSettings("charm", c.tab)
		var got []at
		for _, tok := range ExtractVisibleCodeTokens(c.line) {
			got = append(got, at{tok.Symbol, tok.RawCol, tok.DisplayCol})
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("tabs of %d, %q:\n got %+v\nwant %+v", c.tab, c.line, got, c.want)
		}
	}
}
