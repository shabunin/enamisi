package debugger

import (
	"strings"
	"testing"
)

// checkChildren tells whether the parts read of a value are each a piece of it: reading a value
// may cut it up, never make up text that is not in it.
func checkChildren(t *testing.T, v DebugVariable, depth int) {
	t.Helper()
	if depth > 200 {
		return
	}
	for _, ch := range ParseCompoundChildren(v) {
		if !strings.Contains(v.Value, ch.Value) {
			t.Fatalf("the part %q of %q is not in it", ch.Value, v.Value)
		}
		if ch.Scope != "elem" && !strings.Contains(v.Value, ch.Name) {
			t.Fatalf("the name %q of a part of %q is not in it", ch.Name, v.Value)
		}
		checkChildren(t, ch, depth+1)
	}
}

// What gdb and lldb print is read by hand, with indexes into it. Whatever they print, and they
// print what the program holds, which may be anything, is read without a panic.
func FuzzDebuggerOutput(f *testing.F) {
	for _, seed := range []string{
		"(int) x = 5\n(Point) p = (x = 1, y = 2)\n(char *) s = 0x0000000100003f90 \"hi\\\"there\"",
		"(node *) n = 0x00007fffffffd390\n(struct big) b = {\n  at = (x = 5, y = 6)\n  next = 0x00007fffffffd390\n}",
		"* thread #1: tid = 1, 0x0000 a.out`main at a.c:3:5, stop reason = breakpoint 1.1",
		"  frame #0:\t0x0000000100003f60\ta.out`main\tat a.c:3:5", "frame #x:\t", "* frame #12:",
		"Breakpoint 1: where = a.out`main + 4 at a.c:3:5, address = 0x0000000100003f64",
		"Breakpoint 2: no locations (pending).", "error: no such thing",
		`^done,bkpt={number="1",type="breakpoint",line="3",file="a.c"},locations=[{number="1.1"}]`,
		`*stopped,reason="end-stepping-range",frame={addr="0x1",func="main",args=[],file="a\"b.c",line="7"}`,
		`{name: "a", list: [1, 2, {x: 3}], m: map[string]int ["k": 1, "j": 2], s: "a,b}"}`,
		`main.T {A: 1, B: []int len: 2, cap: 2, [3,4], C: *main.T nil}`, `{1, {2, {3, {4}}}}`, `["a", 'b', "\"]"]`,
		`(struct P) {x = 1, y = {z = 2}}`, "[[[[[[[[[[]]]]]]]]]]", "{:}", "{=}", "{a: }", "[, , ]", "{\"",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, out string) {
		lines := strings.Split(out, "\n")
		lldbError(lines)
		lldbBreakpoint(lines)
		for _, ln := range lines {
			for _, what := range []string{"frame", "thread"} {
				lldbFields(ln, what)
			}
			lldbType(ln)
			parseMIFields(ln)
			unescapeMI(ln)
		}
		lldbValue(lines...)
		vars := lldbVariables(lines, "local")
		vars = append(vars, DebugVariable{Name: "v", Value: out}, DebugVariable{Name: "w", Value: strings.TrimSpace(out)})
		for _, v := range vars {
			checkChildren(t, v, 0)
			v.Children = ParseCompoundChildren(v)
			FormatVarFullTree(v)
		}
	})
}
