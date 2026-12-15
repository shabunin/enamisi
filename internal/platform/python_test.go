package platform

import (
	"context"
	"strings"
	"testing"
)

// A script may be longer than the command lines of Windows. It finds its input and its arguments
// where it would as a program of its own, and what is written in no ASCII as it was.
func TestPythonCommand(t *testing.T) {
	python := ResolveTool("python3")
	if python == "" {
		t.Skip("python3 is not installed")
	}
	script := "import sys\n" + strings.Repeat("# a line that says nothing\n", 4000) +
		"def told():\n    return sys.argv[1] + ':' + sys.stdin.read()\nprint(ascii(told()))\n"
	out, err := PythonCommand(context.Background(), python, script, []byte("два\nтри"), "один").CombinedOutput()
	if want := `'\u043e\u0434\u0438\u043d:\u0434\u0432\u0430\n\u0442\u0440\u0438'`; err != nil || strings.TrimSpace(string(out)) != want {
		t.Errorf("%v\n%s\nwant %s", err, out, want)
	}
}
