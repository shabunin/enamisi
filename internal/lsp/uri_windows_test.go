package lsp

import "testing"

func TestURIsOfWindows(t *testing.T) {
	for path, uris := range map[string][]string{
		`C:\a b\c.c`:          {"file:///C:/a%20b/c.c", "file:///c%3A/a%20b/c.c", "file:///c:/a%20b/c.c"},
		`C:\`:                 {"file:///C:/"},
		`\\server\share\a.go`: {"file:////server/share/a.go", "file://server/share/a.go"},
	} {
		if got := toURI(path); got != uris[0] {
			t.Errorf("toURI(%s) = %s, want %s", path, got, uris[0])
		}
		for _, uri := range uris {
			if got := fromURI(uri); got != path {
				t.Errorf("fromURI(%s) = %s, want %s", uri, got, path)
			}
		}
	}
}
