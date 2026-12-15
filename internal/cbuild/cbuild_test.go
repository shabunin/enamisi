package cbuild

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/platform"
)

func write(t *testing.T, files map[string]string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for name, src := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func need(t *testing.T, tools ...string) {
	t.Helper()
	for _, name := range tools {
		if platform.ResolveTool(name) == "" {
			t.Skip(name + " is not installed")
		}
	}
}

func build(t *testing.T, p Project, targets ...string) {
	t.Helper()
	steps, err := p.BuildSteps(targets...)
	if err != nil {
		t.Fatal(err)
	}
	for _, argv := range steps {
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir = p.Dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %v\n%s", argv, err, out)
		}
	}
}

func program(t *testing.T, p Project, file, target, want string) {
	t.Helper()
	got, err := p.Program(context.Background(), file, target)
	if err != nil || got != want {
		t.Errorf("program of %s: %q, %v; want %q", file, got, err, want)
	}
	if _, err := os.Stat(want); err != nil {
		t.Error(err)
	}
}

const (
	mainC = "#include \"util.h\"\nint main(void) { return util(WIDTH) - WIDTH; }\n"
	utilC = "#include \"util.h\"\nint util(int x) { return x; }\n"
	utilH = "int util(int x);\n"
)

func TestCMake(t *testing.T) {
	need(t, "cmake", "cc")
	root := write(t, map[string]string{
		"proj/CMakeLists.txt": `cmake_minimum_required(VERSION 3.20)
project(demo C)
add_subdirectory(lib)
add_executable(app src/main.c)
target_compile_definitions(app PRIVATE WIDTH=3)
target_link_libraries(app util)
add_executable(other src/other.c)
add_custom_target(hello COMMAND echo hello)
`,
		"proj/lib/CMakeLists.txt": "add_library(util util.c)\ntarget_include_directories(util PUBLIC .)\n",
		"proj/lib/util.c":         utilC, "proj/lib/util.h": utilH, "proj/src/main.c": mainC,
		"proj/src/other.c": "int main(void) { return 0; }\n", "proj/src/unused.c": "int x;\n",
	})
	file := filepath.Join(root, "proj/src/main.c")
	lib := filepath.Join(root, "proj/lib/util.c")
	p, ok := Find(root, lib)
	if !ok || p.System != CMake || p.Dir != filepath.Join(root, "proj") || p.Configured() {
		t.Fatalf("%+v", p)
	}
	build(t, p)
	if p, _ = Find(root, file); !p.Configured() || p.BuildDir != filepath.Join(root, "proj/build") {
		t.Fatalf("%+v", p)
	}
	targets, err := p.Targets(context.Background())
	var names []string
	for _, tg := range targets {
		names = append(names, tg.Name+":"+tg.Kind)
	}
	if err != nil || !slices.Equal(names, []string{"app:executable", "hello:phony", "other:executable", "util:library"}) {
		t.Errorf("targets: %v, %v", names, err)
	}
	app := filepath.Join(p.BuildDir, "app"+platform.ExeSuffix())
	program(t, p, file, "", app)
	program(t, p, lib, "", app) // the library is in this one only
	program(t, p, lib, "other", filepath.Join(p.BuildDir, "other"+platform.ExeSuffix()))
	if !HasDebugInfo(app) {
		t.Error("no debug information")
	}
	for name, want := range map[string]bool{"src/main.c": true, "lib/util.h": true, "src/unused.c": false} {
		if got := p.Builds(context.Background(), filepath.Join(p.Dir, name)); got != want {
			t.Errorf("builds %s: %v", name, got)
		}
	}
	flags := strings.Join(Flags(file), " ")
	if !strings.Contains(flags, "-DWIDTH=3") || !strings.Contains(flags, "-I "+filepath.Join(p.Dir, "lib")) {
		t.Errorf("flags: %s", flags)
	}
	if Flags(filepath.Join(p.Dir, "lib/util.h")) == nil {
		t.Error("no flags for a header")
	}
}

func TestMake(t *testing.T) {
	need(t, "make", "cc")
	root := write(t, map[string]string{
		"Makefile": `CFLAGS = -g -Ilib -DWIDTH=3
OUT = bin
all: $(OUT)/app other
$(OUT)/app: src/main.o lib/util.o
	@mkdir -p $(OUT)
	$(CC) -o $@ $^
other: other.c
%.o: %.c
	$(CC) $(CFLAGS) -c -o $@ $<
test: all ; $(OUT)/app
clean:
	rm -f src/*.o lib/*.o $(OUT)/app other
.PHONY: all test clean
`,
		"lib/util.c": utilC, "lib/util.h": utilH, "src/main.c": mainC, "other.c": "int main(void) { return 0; }\n", "unused.c": "int x;\n",
	})
	file := filepath.Join(root, "src/main.c")
	p, ok := Find(root, file)
	if !ok || p.System != Make || p.Dir != root {
		t.Fatalf("%+v", p)
	}
	for name, want := range map[string]bool{"src/main.c": true, "lib/util.c": true, "unused.c": false} {
		if got := p.Builds(context.Background(), filepath.Join(root, name)); got != want {
			t.Errorf("builds %s: %v", name, got)
		}
	}
	targets, err := p.Targets(context.Background())
	var names []string
	for _, tg := range targets {
		names = append(names, tg.Name+":"+tg.Kind)
	}
	if err != nil || !slices.Equal(names, []string{"all:phony", "bin/app:file", "clean:phony", "other:file", "test:phony"}) {
		t.Errorf("targets: %v, %v", names, err)
	}
	build(t, p)
	program(t, p, file, "", filepath.Join(root, "bin/app"))
	program(t, p, filepath.Join(root, "lib/util.c"), "", filepath.Join(root, "bin/app"))
	program(t, p, filepath.Join(root, "other.c"), "", filepath.Join(root, "other"))
	if _, err := p.Program(context.Background(), filepath.Join(root, "unused.c"), ""); err == nil || !strings.Contains(err.Error(), ":target") {
		t.Errorf("a file of no program: %v", err)
	}
	p.LearnFlags(context.Background(), []string{file})
	if flags := strings.Join(Flags(file), " "); flags != "-I "+filepath.Join(root, "lib")+" -DWIDTH=3" {
		t.Errorf("flags: %s", flags)
	}
	build(t, p, "clean")
}

func TestNoProject(t *testing.T) {
	root := write(t, map[string]string{"a.c": "", "sub/Makefile": ""})
	if p, ok := Find(root, filepath.Join(root, "a.c")); ok {
		t.Errorf("%+v", p)
	}
	if p, ok := Find(root, "/elsewhere/a.c"); ok {
		t.Errorf("%+v", p)
	}
}

func TestCommandsThatMakePrints(t *testing.T) {
	out := `make: Entering directory '/w'
echo CC a.c; ccache gcc -O2 -I inc -DNAME=\"x\" -fplugin=evil.so -Wp,-x -Wall -c \
  a.c -o a.o
make[1]: Entering directory '/w/sub'
x86_64-linux-gnu-gcc-13 -std=c11 -c b.c
make[1]: Leaving directory '/w/sub'
cd lib && clang -I../inc -c c.c
`
	got := commandsIn(out, filepath.FromSlash("/w"))
	a, b, c, inc := filepath.FromSlash("/w/a.c"), filepath.FromSlash("/w/sub/b.c"), filepath.FromSlash("/w/lib/c.c"), filepath.FromSlash("/w/inc")
	want := []command{
		{a, []string{"-I", inc, `-DNAME="x"`, "-Wall"}},
		{b, []string{"-std=c11"}},
		{c, []string{"-I", inc}},
	}
	if !slices.EqualFunc(got, want, func(a, b command) bool { return a.File == b.File && slices.Equal(a.Flags, b.Flags) }) {
		t.Errorf("%q", got)
	}
}

func TestSplitWordsAndQuotedCommands(t *testing.T) {
	// Double quotes preserve backslashes before ordinary characters and treat \r as whitespace.
	if got, want := SplitWords(`"hello\nworld" "C:\foo\bar" "a\"b"`+"\r"), []string{`hello\nworld`, `C:\foo\bar`, `a"b`}; !slices.Equal(got, want) {
		t.Errorf("SplitWords = %q, want %q", got, want)
	}
	for _, c := range []struct {
		line          string
		posix, window []string
	}{
		{`C:\mingw64\bin\gcc.exe -IC:\proj\lib -o CMakeFiles\app.dir\main.c.obj`,
			[]string{`C:mingw64bingcc.exe`, `-IC:projlib`, `-o`, `CMakeFilesapp.dirmain.c.obj`},
			[]string{`C:\mingw64\bin\gcc.exe`, `-IC:\proj\lib`, `-o`, `CMakeFiles\app.dir\main.c.obj`}},
		{`"C:\Program Files\x.exe" -DNAME=\"x\" \\srv\share`,
			[]string{`C:\Program Files\x.exe`, `-DNAME="x"`, `\srvshare`},
			[]string{`C:\Program Files\x.exe`, `-DNAME="x"`, `\\srv\share`}},
		{`"C:\dir\\" 'two words' a\ b`,
			[]string{`C:\dir\`, `two words`, `a b`},
			[]string{`C:\dir\`, `two words`, `a\`, `b`}},
	} {
		if got := splitWords(c.line, false); !slices.Equal(got, c.posix) {
			t.Errorf("%s: %q, want %q", c.line, got, c.posix)
		}
		if got := splitWords(c.line, true); !slices.Equal(got, c.window) {
			t.Errorf("%s on Windows: %q, want %q", c.line, got, c.window)
		}
	}
	// commandsIn must not split on quoted or escaped semicolons / &&.
	out := "gcc -DMSG=\"a;b\" -DCOND=\"x&&y\" -Itmp/a\\;b main.c && gcc other.c\r\n"
	if runtime.GOOS == "windows" { // where a backslash is a part of a name
		out = strings.Replace(out, `a\;b`, `"a;b"`, 1)
	}
	cmds := commandsIn(out, filepath.FromSlash("/w"))
	if len(cmds) != 2 || cmds[0].File != filepath.FromSlash("/w/main.c") || cmds[1].File != filepath.FromSlash("/w/other.c") {
		t.Fatalf("commandsIn = %+v", cmds)
	}
	wantFlags := []string{"-DMSG=a;b", "-DCOND=x&&y", "-I", filepath.FromSlash("/w/tmp/a;b")}
	if !slices.Equal(cmds[0].Flags, wantFlags) {
		t.Errorf("flags = %q, want %q", cmds[0].Flags, wantFlags)
	}
}
