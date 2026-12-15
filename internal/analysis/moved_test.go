package analysis

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/fs"
)

// movedProject writes files, moves one or a folder as :mv does, and returns the lines that
// name the old place, as "file:line was => now", and the files as they would be.
func movedProject(t *testing.T, files map[string]string, from, to string, open map[string]string) ([]string, map[string]string, MovedNames) {
	t.Helper()
	root := t.TempDir()
	for _, home := range []string{"HOME", "USERPROFILE"} {
		t.Setenv(home, t.TempDir()) // no compile_commands.json is looked for above the project
	}
	at := func(name string) string { return filepath.Join(root, filepath.FromSlash(name)) }
	for name, text := range files {
		if name == "compile_commands.json" {
			text = strings.ReplaceAll(text, "$ROOT", filepath.ToSlash(root)) // as CMake writes it
		}
		if err := os.MkdirAll(filepath.Dir(at(name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at(name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(at(to)), 0o755); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(at(from))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(at(from), at(to)); err != nil {
		t.Fatal(err)
	}
	fsys := fs.NewOSFS()
	all, err := fsys.WalkFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	var moved, dirs []Move
	if info.IsDir() {
		dirs = []Move{{at(from), at(to)}}
		for _, fp := range all {
			if rest, ok := strings.CutPrefix(fp, at(to)+string(filepath.Separator)); ok {
				moved = append(moved, Move{filepath.Join(at(from), rest), fp})
			}
		}
	} else {
		moved = []Move{{at(from), at(to)}}
	}
	found := NamesOfMoved(fsys, root, all, moved, dirs, func(fp string) (string, bool) {
		rel, _ := filepath.Rel(root, fp)
		src, ok := open[filepath.ToSlash(rel)]
		return src, ok
	})
	var lines []string
	for _, ln := range found.Lines {
		rel, _ := filepath.Rel(root, ln.File)
		lines = append(lines, filepath.ToSlash(rel)+":"+itoa(ln.Line)+" "+ln.Was+" => "+ln.Now)
	}
	texts := map[string]string{}
	for fp, text := range found.Files {
		rel, _ := filepath.Rel(root, fp)
		texts[filepath.ToSlash(rel)] = text
	}
	return lines, texts, found
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func wantLines(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("the lines that name the old place:\n%s\nwanted:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

var cMoved = map[string]string{
	"src/main.c":            "#include <stdio.h>\n#include \"util.h\"\n  # include \"inc/api.h\" // the api\n#include \"proj/pub.h\"\n#include <proj/pub.h>\n#include \"nowhere/util.h\"\nint main(void) { return 0; }\n",
	"src/util.h":            "#include \"inc/api.h\"\n",
	"src/inc/api.h":         "#include \"types.h\"\n#include \"../util.h\"\n",
	"src/inc/types.h":       "typedef int T;\n",
	"include/proj/pub.h":    "#define PUB 1\n",
	"other/x.c":             "#include \"util.h\"\n", // of no file here: another util.h is meant
	"compile_commands.json": `[{"directory": "$ROOT", "file": "$ROOT/src/main.c", "command": "cc -I$ROOT/include -c src/main.c"}]`,
}

func TestIncludesOfAMovedHeader(t *testing.T) {
	// A header beside the file that includes it, moved into a folder.
	got, texts, _ := movedProject(t, cMoved, "src/util.h", "src/lib/util.h", nil)
	wantLines(t, got,
		`src/inc/api.h:2 #include "../util.h" => #include "../lib/util.h"`,
		`src/lib/util.h:1 #include "inc/api.h" => #include "../inc/api.h"`,
		`src/main.c:2 #include "util.h" => #include "lib/util.h"`,
	)
	if !strings.Contains(texts["src/main.c"], "#include <stdio.h>\n#include \"lib/util.h\"\n  # include \"inc/api.h\" // the api\n") {
		t.Errorf("the rest of the file is not as it was:\n%s", texts["src/main.c"])
	}
	if _, ok := texts["other/x.c"]; ok {
		t.Error("a file that includes another header of that name is rewritten")
	}

	// A header that is found in a folder given with -I stays named from there, in the
	// brackets it had.
	got, _, _ = movedProject(t, cMoved, "include/proj/pub.h", "include/proj/v2/pub.h", nil)
	wantLines(t, got,
		`src/main.c:4 #include "proj/pub.h" => #include "proj/v2/pub.h"`,
		`src/main.c:5 #include <proj/pub.h> => #include <proj/v2/pub.h>`,
	)

	// Out of that folder, it is named from the file.
	got, _, _ = movedProject(t, cMoved, "include/proj/pub.h", "src/pub.h", nil)
	wantLines(t, got,
		`src/main.c:4 #include "proj/pub.h" => #include "pub.h"`,
		`src/main.c:5 #include <proj/pub.h> => #include "pub.h"`,
	)
}

func TestIncludesOfAMovedSourceAndFolder(t *testing.T) {
	// The file that includes is moved: what it names beside itself is named from where it
	// is now, and what is found with -I as it was.
	got, _, _ := movedProject(t, cMoved, "src/main.c", "app/cli/main.c", nil)
	wantLines(t, got,
		`app/cli/main.c:2 #include "util.h" => #include "../../src/util.h"`,
		`app/cli/main.c:3 # include "inc/api.h" // the api => # include "../../src/inc/api.h" // the api`,
	)

	// A folder: what its files name of one another stays, what others name of it does not.
	got, _, _ = movedProject(t, cMoved, "src/inc", "src/headers", nil)
	wantLines(t, got,
		`src/main.c:3 # include "inc/api.h" // the api => # include "headers/api.h" // the api`,
		`src/util.h:1 #include "inc/api.h" => #include "headers/api.h"`,
	)
	got, _, _ = movedProject(t, cMoved, "src/inc", "deep/down/inc", nil)
	wantLines(t, got,
		`deep/down/inc/api.h:2 #include "../util.h" => #include "../../../src/util.h"`,
		`src/main.c:3 # include "inc/api.h" // the api => # include "../deep/down/inc/api.h" // the api`,
		`src/util.h:1 #include "inc/api.h" => #include "../deep/down/inc/api.h"`,
	)

	// The text of a file that is open is what is read, and what the result is of.
	open := map[string]string{"src/main.c": "// typed\n#include \"util.h\"\n"}
	got, texts, found := movedProject(t, cMoved, "src/util.h", "src/u.h", open)
	if len(got) != 2 || texts["src/main.c"] != "// typed\n#include \"u.h\"\n" {
		t.Errorf("an open file: %v\n%s", got, texts["src/main.c"])
	}
	for fp, base := range found.Base {
		if strings.HasSuffix(fp, "main.c") && base != open["src/main.c"] {
			t.Errorf("what was read of the open file: %q", base)
		}
	}
}

var pyMoved = map[string]string{
	"main.py":             "import os\nimport pkg.util\nimport pkg.util as u, json\nfrom pkg.util import helper  # the helper\nfrom pkg import util\nfrom pkg import util, other\nfrom pkg import (util as ut, other)\nfrom pkg.sub import deep\nimport pkg.sub.deep\nfrom pkg import sub\n\n# pkg.util is told of here\nx = pkg.util.helper(pkg.util.N)\ny = mypkg.util.helper()\nz = pkg.utility\n",
	"pkg/__init__.py":     "",
	"pkg/util.py":         "from . import other\nfrom .other import thing\nfrom .sub import deep\nN = 1\n",
	"pkg/other.py":        "from . import util\nfrom .util import helper\nfrom .sub import deep\nimport util\n",
	"pkg/sub/__init__.py": "",
	"pkg/sub/deep.py":     "from .. import util\nfrom ..util import helper\nfrom . import near\n",
	"pkg/sub/near.py":     "",
	"long.py":             "from pkg import (\n    util,  # one\n    other,\n)\nfrom pkg.util import (\n    helper,\n)\n",
	"util.py":             "# another module of that name, at the top\n",
}

func TestImportsOfARenamedPythonModule(t *testing.T) {
	got, texts, found := movedProject(t, pyMoved, "pkg/util.py", "pkg/tools.py", nil)
	wantLines(t, got,
		`long.py:5 from pkg.util import ( => from pkg.tools import (`,
		`main.py:2 import pkg.util => import pkg.tools`,
		`main.py:3 import pkg.util as u, json => import pkg.tools as u, json`,
		`main.py:4 from pkg.util import helper  # the helper => from pkg.tools import helper  # the helper`,
		`main.py:5 from pkg import util => from pkg import tools as util`,
		`main.py:6 from pkg import util, other => from pkg import other ⏎ from pkg import tools as util`,
		`main.py:7 from pkg import (util as ut, other) => from pkg import other ⏎ from pkg import tools as ut`,
		`main.py:13 x = pkg.util.helper(pkg.util.N) => x = pkg.tools.helper(pkg.tools.N)`,
		`pkg/other.py:1 from . import util => from . import tools as util`,
		`pkg/other.py:2 from .util import helper => from .tools import helper`,
		`pkg/sub/deep.py:1 from .. import util => from .. import tools as util`,
		`pkg/sub/deep.py:2 from ..util import helper => from ..tools import helper`,
	)
	if want := "import os\nimport pkg.tools\nimport pkg.tools as u, json\nfrom pkg.tools import helper  # the helper\nfrom pkg import tools as util\nfrom pkg import other\nfrom pkg import tools as util\nfrom pkg import other\nfrom pkg import tools as ut\nfrom pkg.sub import deep\nimport pkg.sub.deep\nfrom pkg import sub\n\n# pkg.util is told of here\nx = pkg.tools.helper(pkg.tools.N)\ny = mypkg.util.helper()\nz = pkg.utility\n"; texts["main.py"] != want {
		t.Errorf("main.py:\n%s", texts["main.py"])
	}
	// Names that go on over lines are not taken apart: the line is told.
	if len(found.Left) != 1 || found.Left[0] != "long.py:1" {
		t.Errorf("left: %v", found.Left)
	}
}

func TestImportsOfAMovedPythonModuleAndPackage(t *testing.T) {
	// Into another package: who names it, and what it names itself from where it was.
	got, _, _ := movedProject(t, pyMoved, "pkg/util.py", "pkg/sub/util.py", nil)
	wantLines(t, got,
		`long.py:5 from pkg.util import ( => from pkg.sub.util import (`,
		`main.py:2 import pkg.util => import pkg.sub.util`,
		`main.py:3 import pkg.util as u, json => import pkg.sub.util as u, json`,
		`main.py:4 from pkg.util import helper  # the helper => from pkg.sub.util import helper  # the helper`,
		`main.py:5 from pkg import util => from pkg.sub import util`,
		`main.py:6 from pkg import util, other => from pkg import other ⏎ from pkg.sub import util`,
		`main.py:7 from pkg import (util as ut, other) => from pkg import other ⏎ from pkg.sub import util as ut`,
		`main.py:13 x = pkg.util.helper(pkg.util.N) => x = pkg.sub.util.helper(pkg.sub.util.N)`,
		`pkg/other.py:1 from . import util => from .sub import util`,
		`pkg/other.py:2 from .util import helper => from .sub.util import helper`,
		`pkg/sub/deep.py:1 from .. import util => from . import util`,
		`pkg/sub/deep.py:2 from ..util import helper => from .util import helper`,
		`pkg/sub/util.py:1 from . import other => from .. import other`,
		`pkg/sub/util.py:2 from .other import thing => from ..other import thing`,
		`pkg/sub/util.py:3 from .sub import deep => from . import deep`,
	)

	// A package: its modules go with it, and name one another as they did.
	got, _, _ = movedProject(t, pyMoved, "pkg/sub", "pkg/core", nil)
	wantLines(t, got,
		`main.py:8 from pkg.sub import deep => from pkg.core import deep`,
		`main.py:9 import pkg.sub.deep => import pkg.core.deep`,
		`main.py:10 from pkg import sub => from pkg import core as sub`,
		`pkg/other.py:3 from .sub import deep => from .core import deep`,
		`pkg/util.py:3 from .sub import deep => from .core import deep`,
	)

	// Back to the name by which it is called: no other name is needed for it.
	got, _, _ = movedProject(t, map[string]string{"a.py": "from pkg import tools as helpers\n", "pkg/tools.py": ""}, "pkg/tools.py", "pkg/helpers.py", nil)
	wantLines(t, got, `a.py:1 from pkg import tools as helpers => from pkg import helpers`)

	// With \r\n at the ends of the lines, and names that start in src/.
	got, texts, _ := movedProject(t, map[string]string{
		"src/app/__init__.py": "", "src/app/db.py": "", "src/app/web.py": "from app import db, x\r\nimport app.db\r\nfrom . import db\r\n",
	}, "src/app/db.py", "src/app/store/db.py", nil)
	wantLines(t, got,
		`src/app/web.py:1 from app import db, x => from app import x ⏎ from app.store import db`,
		`src/app/web.py:2 import app.db => import app.store.db`,
		`src/app/web.py:3 from . import db => from .store import db`,
	)
	if want := "from app import x\r\nfrom app.store import db\r\nimport app.store.db\r\nfrom .store import db\r\n"; texts["src/app/web.py"] != want {
		t.Errorf("with \\r\\n: %q", texts["src/app/web.py"])
	}

	// What a line named was not there before the move: it is not made to name it from the
	// new place.
	got, _, _ = movedProject(t, map[string]string{"pkg/in/a.py": "from . import gone\nfrom . import b\n", "pkg/in/b.py": "", "pkg/gone.py": ""}, "pkg/in/a.py", "pkg/a.py", nil)
	wantLines(t, got, `pkg/a.py:2 from . import b => from .in import b`)

	// Out of its package, to the top.
	got, _, _ = movedProject(t, pyMoved, "pkg/sub", "lib", nil)
	wantLines(t, got,
		`lib/deep.py:1 from .. import util => from pkg import util`,
		`lib/deep.py:2 from ..util import helper => from pkg.util import helper`,
		`main.py:8 from pkg.sub import deep => from lib import deep`,
		`main.py:9 import pkg.sub.deep => import lib.deep`,
		`main.py:10 from pkg import sub => import lib as sub`,
		`pkg/other.py:3 from .sub import deep => from lib import deep`,
		`pkg/util.py:3 from .sub import deep => from lib import deep`,
	)
}

func TestImportsOfAMovedGoPackage(t *testing.T) {
	files := map[string]string{
		"go.mod":                    "module example.com/app\n\ngo 1.22\n",
		"main.go":                   "package main\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/app/internal/util\"\n\tsub \"example.com/app/internal/util/sub\"\n\t\"example.com/app/internal/utility\"\n)\n\n// \"example.com/app/internal/util\" in a comment\nfunc main() { fmt.Println(util.X, sub.Y, utility.Z) }\n",
		"internal/util/util.go":     "package util\n\nimport \"example.com/app/internal/util/sub\"\n\nvar X = sub.Y\n",
		"internal/util/sub/sub.go":  "package sub\n\nvar Y = 1\n",
		"internal/utility/z.go":     "package utility\n\nvar Z = 1\n",
		"internal/util/notes.txt":   "example.com/app/internal/util\n",
		"other/go.mod":              "module example.com/other\n",
		"other/x.go":                "package other\n\nimport _ \"example.com/app/internal/util\"\n",
		"internal/broken/broken.go": "package broken\n\nimport \"example.com/app/internal/util\"\n\nfunc (\n",
	}
	got, _, _ := movedProject(t, files, "internal/util", "internal/tools", nil)
	wantLines(t, got,
		`internal/broken/broken.go:3 import "example.com/app/internal/util" => import "example.com/app/internal/tools"`,
		`internal/tools/util.go:3 import "example.com/app/internal/util/sub" => import "example.com/app/internal/tools/sub"`,
		`main.go:6 "example.com/app/internal/util" => "example.com/app/internal/tools"`,
		`main.go:7 sub "example.com/app/internal/util/sub" => sub "example.com/app/internal/tools/sub"`,
		`other/x.go:3 import _ "example.com/app/internal/util" => import _ "example.com/app/internal/tools"`,
	)
	// A file of Go that is moved alone stays in its package: nothing names it.
	got, _, _ = movedProject(t, files, "internal/utility/z.go", "internal/utility/zed.go", nil)
	wantLines(t, got)
}

func TestPythonMoveIntoSameNamedSubpackage(t *testing.T) {
	files := map[string]string{
		"foo.py":  "def run(): return 1\n",
		"main.py": "import foo\nx = foo.run() + foo.run()\ny = foo+foo\n",
	}
	got, _, _ := movedProject(t, files, "foo.py", "foo/bar.py", nil)
	wantLines(t, got,
		`main.py:1 import foo => import foo.bar`,
		`main.py:2 x = foo.run() + foo.run() => x = foo.bar.run() + foo.bar.run()`,
		`main.py:3 y = foo+foo => y = foo.bar+foo.bar`,
	)
}
