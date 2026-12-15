//go:build !windows

package fs

import (
	"os"
	"path/filepath"
	"testing"
)

func TestKnownAs(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real, link := filepath.Join(dir, "real"), filepath.Join(dir, "link")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	KnownAs(link)
	for _, rest := range []string{"", "/a/b.c"} {
		if got := Native(real + rest); got != link+rest {
			t.Errorf("Native: %s", got)
		}
		if got := Real(link + rest); got != real+rest {
			t.Errorf("Real: %s", got)
		}
	}
	if p := real + "ly/a.c"; Native(p) != p {
		t.Errorf("another folder was taken for the project: %s", Native(p))
	}
	KnownAs(real) // the project is opened by its own name
	if p := real + "/a.c"; Native(p) != p || Real(link+"/a.c") != link+"/a.c" {
		t.Errorf("the old name is still used: %s", Native(p))
	}
}
