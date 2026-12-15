package fs

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNative(t *testing.T) {
	for p, want := range map[string]string{
		"":                   "",
		`c:/a//b/../c.c`:     `C:\a\c.c`,
		`C:\a\b.c`:           `C:\a\b.c`,
		`c:\a/b\c.h`:         `C:\a\b\c.h`,
		`//server/share/a.c`: `\\server\share\a.c`,
		`a/b.c`:              `a\b.c`,
	} {
		if got := Native(p); got != want {
			t.Errorf("Native(%q) = %q, want %q", p, got, want)
		}
	}
}

// Windows finds a file by names in small and capital letters. The editor knows it by one.
func TestNamesInOtherLetters(t *testing.T) {
	if rest, ok := Inside(`C:\Work\App`, `c:\work\APP\Main.go`); !ok || rest != "Main.go" {
		t.Errorf("a file of the project in other letters: %q, %v", rest, ok)
	}
	dir := onDisk(nativeName(t.TempDir()))
	if err := os.Mkdir(filepath.Join(dir, "Sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Sub", "Main.go"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for target, want := range map[string]string{
		`sub/MAIN.GO`:                  `Sub\Main.go`,
		`SUB\new file.go`:              `Sub\new file.go`, // one that is to be made
		`sub\new\a.go`:                 `Sub\new\a.go`,
		`SUB`:                          `Sub`,
		filepath.Join(dir, "sub", "."): `Sub`,
		dir[2:] + `\sub\main.go`:       `Sub\Main.go`, // from the root of this drive
		`.\sub\..\SUB\main.go`:         `Sub\Main.go`,
	} {
		if got := NewOSFS().ResolvePath(dir, target); got != filepath.Join(dir, want) {
			t.Errorf("ResolvePath(%q) = %s, want %s", target, got, filepath.Join(dir, want))
		}
	}
}
