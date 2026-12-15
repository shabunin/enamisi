package tui

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/platform"
)

func needTools(t *testing.T, tools ...string) {
	t.Helper()
	for _, tool := range tools {
		if platform.ResolveTool(tool) == "" {
			t.Skip(tool + " is not installed")
		}
	}
}

const (
	greetC = "#include <stdio.h>\n#include \"name.h\"\nint main(void) {\n\tchar b[40];\n\tprintf(\"%s? \", name());\n\tfflush(stdout);\n\tif (scanf(\"%39s\", b) == 1)\n\t\tprintf(\"Hello %s\\n\", b);\n\treturn 0;\n}\n"
	nameC  = "#include \"name.h\"\nconst char *name(void) {\n\treturn NAME;\n}\n"
)

func testCProject(t *testing.T, files map[string]string, target string) {
	files["src/greet.c"], files["lib/name.c"], files["lib/name.h"] = greetC, nameC, "const char *name(void);\n"
	files["src/two.c"] = "int main(void) {\n\treturn 0;\n}\n"
	app, root := terminalApp(t, files)
	lib := filepath.Join(root, "lib/name.c")
	app.OpenFile(lib)
	app.Render()

	// Run the program that contains the file.
	app.executeExCommand("run")
	until(t, app, "question", func() bool { return strings.Contains(frame(app), "Your name?") })
	app.FocusPanel("output")
	typeKeys(app, "Ann")
	press(app, "\r")
	until(t, app, "greeting", func() bool { return strings.Contains(strings.Join(app.OutputLines, "\n"), "Hello Ann") })

	// The file only means something with the flags it is built with.
	until(t, app, "flags", func() bool {
		for _, d := range analysis.AnalyzeCNative(lib, nameC) {
			if d.Severity == analysis.SevError {
				return false
			}
		}
		return true
	})

	// Debug it from there too.
	app.toggleBreakpoint(lib, 3)
	app.StartDebugger("")
	until(t, app, "session", func() bool { return app.Debug != nil })
	if app.Debug.Exited {
		t.Fatalf("%+v", app.Debug.CurrentStep())
	}
	app.handleDebugAction("continue")
	until(t, app, "breakpoint", func() bool { return !app.Debug.Running })
	if st := app.Debug.CurrentStep(); st.FilePath != lib || st.Line != 3 {
		t.Fatalf("stopped at %+v", st)
	}
	app.ExitDebugMode(true)

	// Choose another target.
	app.executeExCommand("target")
	until(t, app, "targets", func() bool { return app.Overlay == OverlayTargets })
	if !strings.Contains(frame(app), target) {
		t.Errorf("no target %s:\n%s", target, frame(app))
	}
	app.Overlay = OverlayNone
	app.executeExCommand("target " + target)
	until(t, app, "build of a target", func() bool { return app.runProgram == target && strings.Contains(app.StatusMsg, "exit status 0") })

	// A mistake becomes a problem, although make runs elsewhere.
	two := filepath.Join(root, "src/two.c")
	app.OpenFile(two)
	app.ActiveBuffer().ReplaceAll("int main(void) {\n\treturn oops;\n}\n")
	app.executeExCommand("make")
	until(t, app, "problem", func() bool { return len(app.CompilerDiagnostics[two]) > 0 })
	if d := app.CompilerDiagnostics[two][0]; d.Line != 2 || d.Severity != analysis.SevError {
		t.Errorf("%+v", d)
	}
}

func TestCMakeProject(t *testing.T) {
	needTools(t, "cmake", "cc", "gdb")
	testCProject(t, map[string]string{"CMakeLists.txt": `cmake_minimum_required(VERSION 3.20)
project(demo C)
add_library(name lib/name.c)
target_include_directories(name PUBLIC lib)
target_compile_definitions(name PRIVATE NAME="Your name")
add_executable(greet src/greet.c)
target_link_libraries(greet name)
add_executable(two src/two.c)
`}, "two")
}

func TestMakeProject(t *testing.T) {
	needTools(t, "make", "cc", "gdb")
	testCProject(t, map[string]string{"Makefile": `CFLAGS = -g -Ilib
all: out/greet two
out/greet: src/greet.o lib/name.o
	mkdir -p out
	$(CC) -o $@ $^
lib/name.o: CFLAGS += -DNAME='"Your name"'
two: src/two.o
	$(CC) -o $@ $^
`}, "two")
}

func TestCMakeMistake(t *testing.T) {
	needTools(t, "cmake", "cc")
	app, root := terminalApp(t, map[string]string{"CMakeLists.txt": "cmake_minimum_required(VERSION 3.20)\nproject(x C)\nadd_executable(x missing.c)\n"})
	list := filepath.Join(root, "CMakeLists.txt")
	app.OpenFile(list)
	app.Render()
	app.executeExCommand("cmake")
	until(t, app, "problem", func() bool { return len(app.CompilerDiagnostics[list]) > 0 })
	if d := app.CompilerDiagnostics[list][0]; d.Line != 3 || !strings.Contains(d.Message, "missing.c") {
		t.Errorf("%+v", d)
	}
}
