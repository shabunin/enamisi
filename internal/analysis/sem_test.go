package analysis

import (
	"path/filepath"
	"testing"

	"github.com/shabunin/enamisi/internal/fs"
)

func TestAddGoImport(t *testing.T) {
	cases := []struct{ name, src, path, want string }{
		{"no imports", "package p\n\nfunc f() {}\n", "os", "package p\n\nimport \"os\"\n\nfunc f() {}\n"},
		{"single", "package p\n\nimport \"fmt\"\n\nfunc f() {\n", "os", "package p\n\nimport (\n\t\"fmt\"\n\t\"os\"\n)\n\nfunc f() {\n"},
		{"block sorted", "package p\n\nimport (\n\t\"fmt\"\n\t\"strings\"\n)\n", "os", "package p\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\t\"strings\"\n)\n"},
		{"block last", "package p\n\nimport (\n\t\"fmt\"\n)\n\nfunc f() { x. }\n", "strings", "package p\n\nimport (\n\t\"fmt\"\n\t\"strings\"\n)\n\nfunc f() { x. }\n"},
		{"third party group", "package p\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/b\"\n)\n", "example.com/a", "package p\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/a\"\n\t\"example.com/b\"\n)\n"},
		{"new third party group", "package p\n\nimport (\n\t\"fmt\"\n)\n", "example.com/a", "package p\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/a\"\n)\n"},
		{"std before third party", "package p\n\nimport (\n\t\"example.com/a\"\n)\n", "fmt", "package p\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/a\"\n)\n"},
	}
	for _, c := range cases {
		got, added := AddGoImport(c.src, c.path)
		if !added || got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, c.want)
		}
	}
	if _, added := AddGoImport("package p\n\nimport \"os\"\n", "os"); added {
		t.Error("added an import that is there")
	}
}

func TestWorkspaceScanIsIncremental(t *testing.T) {
	root := t.TempDir()
	fsys := fs.NewOSFS()
	write := func(name, content string) string {
		p := filepath.Join(root, name)
		if err := fsys.WriteFile(p, content); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a := write("a.go", "package p\n\nfunc Alpha() {}\n")
	b := write("b.go", "package p\n\nfunc Beta() { Alpha() }\n")
	write("notes.txt", "Alpha is mentioned here too\n")
	files, _ := fsys.WalkFiles(root)

	ws := WorkspaceFor(root)
	res := ws.Scan(fsys, files, nil, false)
	if res.Parsed != 2 || len(res.Index.ByName["Alpha"]) != 1 || len(res.Index.ByName["Beta"]) != 1 {
		t.Fatalf("first scan: parsed %d, index %v", res.Parsed, res.Index.ByName)
	}
	if res = ws.Scan(fsys, files, nil, false); res.Parsed != 0 || len(res.Index.Symbols) != 2 {
		t.Fatalf("scan of an unchanged project: parsed %d, %d symbols", res.Parsed, len(res.Index.Symbols))
	}

	// Unsaved content is indexed in place of the file, and the file again once it is gone.
	res = ws.Scan(fsys, files, map[string]string{b: "package p\n\nfunc Gamma() {}\n"}, false)
	if res.Parsed != 1 || len(res.Index.ByName["Gamma"]) != 1 || len(res.Index.ByName["Beta"]) != 0 {
		t.Fatalf("scan with an unsaved buffer: parsed %d, index %v", res.Parsed, res.Index.ByName)
	}
	if res = ws.Scan(fsys, files, nil, false); res.Parsed != 1 || len(res.Index.ByName["Beta"]) != 1 {
		t.Fatalf("scan after the buffer was dropped: parsed %d, index %v", res.Parsed, res.Index.ByName)
	}

	// The word index answers without reading, and only for files it has seen as they are.
	if has, known := ws.HasWord(fsys, b, "Alpha"); !has || !known {
		t.Errorf("b.go mentions Alpha: has %v, known %v", has, known)
	}
	if has, known := ws.HasWord(fsys, a, "Beta"); has || !known {
		t.Errorf("a.go does not mention Beta: has %v, known %v", has, known)
	}
	if got := ws.FilesWithWord("Alpha"); len(got) != 2 || got[0] != a || got[1] != b {
		t.Errorf("files with Alpha: %v", got)
	}
	write("a.go", "package p\n\nfunc Alpha() { Beta() }\n\n// longer now\n")
	if _, known := ws.HasWord(fsys, a, "Beta"); known {
		t.Error("the index claims to know a file that changed since the scan")
	}
	if refs := FindReferences(fsys, root, "Beta"); len(refs) != 2 {
		t.Errorf("references to Beta after the change: %+v", refs)
	}

	// Stored on disk, the facts spare the next start the parsing.
	if res = ws.Scan(fsys, files, nil, false); res.Parsed != 1 {
		t.Fatalf("scan after one file changed: parsed %d", res.Parsed)
	}
	if err := ws.Save(fsys); err != nil {
		t.Fatal(err)
	}
	fresh := &Workspace{root: ws.root, facts: make(map[string]*fileFacts)}
	if res = fresh.Scan(fsys, files, nil, false); res.Parsed != 0 || len(res.Index.ByName["Alpha"]) != 1 {
		t.Fatalf("scan from the cache on disk: parsed %d, index %v", res.Parsed, res.Index.ByName)
	}

	// A file that is gone leaves the index.
	if err := fsys.Remove(b); err != nil {
		t.Fatal(err)
	}
	files, _ = fsys.WalkFiles(root)
	if res = ws.Scan(fsys, files, nil, false); len(res.Index.ByName["Beta"]) != 0 || len(ws.FilesWithWord("Beta")) != 1 {
		t.Errorf("after removing b.go: index %v, files with Beta %v", res.Index.ByName, ws.FilesWithWord("Beta"))
	}
}
