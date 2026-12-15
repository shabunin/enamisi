package platform

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// AddPython puts the folder of Python on the PATH that lldb is started with, and returns the PATH as it
// was. On Windows lldb has no Python of its own, and ends at once where it does not find one there.
func AddPython(cmd *exec.Cmd) (path string, changed bool) {
	if runtime.GOOS != "windows" {
		return "", false
	}
	python := ResolveTool("python3")
	if python == "" {
		return "", false
	}
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	for _, kv := range cmd.Env { // the last one counts
		if name, value, _ := strings.Cut(kv, "="); strings.EqualFold(name, "PATH") {
			path = value
		}
	}
	cmd.Env = append(cmd.Env, "PATH="+filepath.Dir(python)+string(os.PathListSeparator)+path)
	return path, true
}

// PythonCommand returns the command that has a Python run a script of ours, with nothing of what the
// user has set Python up with, and text in UTF-8. The script is given before its input, and not in
// the arguments: Windows takes a command line of 32767 characters at the most.
func PythonCommand(ctx context.Context, python, script string, input []byte, args ...string) *exec.Cmd {
	load := fmt.Sprintf("import sys; exec(sys.stdin.buffer.read(%d))", len(script))
	cmd := Background(ctx, python, append([]string{"-I", "-X", "utf8", "-c", load}, args...)...)
	cmd.Stdin = io.MultiReader(strings.NewReader(script), bytes.NewReader(input))
	return cmd
}
