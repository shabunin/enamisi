package fs

import (
	"os"
	"path/filepath"
	"testing"
)

// named gives the name of a file on this system that is called p where names begin with a slash.
func named(p string) string {
	return filepath.VolumeName(os.TempDir()) + filepath.FromSlash(p)
}

func TestInside(t *testing.T) {
	for _, tc := range []struct {
		dir, p, rest string
		ok           bool
	}{
		{"/p/app", "/p/app/cmd/x.go", "cmd/x.go", true},
		{"/p/app", "/p/app", "", false},
		{"/p/app", "/p/application/x.go", "", false},
		{"/p/app", "/p/x.go", "", false},
		{"/", "/x.go", "x.go", true},
		{"/", "/", "", false},
	} {
		rest, ok := Inside(named(tc.dir), named(tc.p))
		if rest != filepath.FromSlash(tc.rest) || ok != tc.ok {
			t.Errorf("Inside(%s, %s) = %q, %v", tc.dir, tc.p, rest, ok)
		}
		want := tc.rest
		if !ok {
			want = named(tc.p)
		}
		if got := Rel(named(tc.dir), named(tc.p)); got != want {
			t.Errorf("Rel(%s, %s) = %q, want %q", tc.dir, tc.p, got, want)
		}
	}
	if rest, ok := Inside("", named("/x.go")); ok {
		t.Errorf("a file in no folder at all: %q", rest)
	}
}

func TestResolvePath(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "home")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.MkdirAll(filepath.Join(home, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	for target, want := range map[string]string{
		"":                           dir,
		".":                          dir,
		"a.go":                       filepath.Join(dir, "a.go"),
		"home/../a.go":               filepath.Join(dir, "a.go"),
		"~":                          home,
		"~/src/a.go":                 filepath.Join(home, "src", "a.go"),
		"~user":                      filepath.Join(dir, "~user"),
		filepath.Join(home, "./src"): filepath.Join(home, "src"),
	} {
		if got := NewOSFS().ResolvePath(dir, target); got != want {
			t.Errorf("ResolvePath(%q) = %s, want %s", target, got, want)
		}
	}
}

func TestSameFile(t *testing.T) {
	dir := t.TempDir()
	a, small, b := filepath.Join(dir, "Main.go"), filepath.Join(dir, "main.go"), filepath.Join(dir, "b.go")
	for _, p := range []string{a, b} {
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if SameFile(a, a) || SameFile(a, b) {
		t.Error("one name, or two files, are taken for two names of a file")
	}
	_, err := os.Stat(small) // whether the disk tells them apart
	if got := SameFile(a, small); got != (err == nil) {
		t.Errorf("Main.go and main.go are one file: %v, and the disk says %v", got, err)
	}
}
