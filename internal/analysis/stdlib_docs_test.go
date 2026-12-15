package analysis_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shabunin/enamisi/internal/analysis"
	"github.com/shabunin/enamisi/internal/fs"
)

func TestStdlibDocsScanCacheAndAutoRescanOnVersionUpdate(t *testing.T) {
	tmpRoot := t.TempDir()
	cachePath := filepath.Join(t.TempDir(), "stdlib-docs.gob")
	analysis.SetStdlibCachePathForTest(cachePath)
	t.Cleanup(func() {
		analysis.SetStdlibCachePathForTest("")
	})

	// Create a real Go-structured GOROOT/src tree on disk
	srcDir := filepath.Join(tmpRoot, "src")
	fmtDir := filepath.Join(srcDir, "fmt")
	builtinDir := filepath.Join(srcDir, "builtin")
	if err := os.MkdirAll(fmtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(builtinDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpRoot, "VERSION"), []byte("go1.26.1\ntime 2026-01-01\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fmtDir, "doc.go"), []byte("// Package fmt implements formatted I/O from real source v1.\npackage fmt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fmtDir, "print.go"), []byte(`package fmt

// Println formats using the default formats (v1 real source).
func Println(a ...any) (n int, err error) { return 0, nil }
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(builtinDir, "builtin.go"), []byte(`package builtin

// The len built-in function returns the length of v.
func len(v any) int
`), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("GOROOT", tmpRoot)
	osfs := fs.NewOSFS()

	// 1. First load scans real GOROOT/src and persists cache to disk.
	idx1, st1 := analysis.LoadStdlibDocs(osfs, false)
	if st1.Err != nil {
		t.Fatalf("first LoadStdlibDocs failed: %v", st1.Err)
	}
	if st1.FromCache {
		t.Fatalf("expected first load to scan sources (FromCache=false)")
	}
	if st1.GoVersion != "go1.26.1" {
		t.Fatalf("expected GoVersion go1.26.1, got %q", st1.GoVersion)
	}
	sym := idx1.LookupSymbol("fmt.Println")
	if sym == nil || !strings.Contains(sym.Doc, "v1 real source") || sym.Line != 4 {
		t.Fatalf("expected fmt.Println doc from real print.go:4, got %+v", sym)
	}
	lenSym := idx1.LookupSymbol("len")
	if lenSym == nil || !strings.Contains(lenSym.Doc, "len built-in") {
		t.Fatalf("expected builtin len doc from real builtin.go, got %+v", lenSym)
	}
	pkgSym := idx1.LookupSymbol("fmt")
	if pkgSym == nil || !strings.Contains(pkgSym.Doc, "real source v1") {
		t.Fatalf("expected package fmt doc from real doc.go, got %+v", pkgSym)
	}

	// 2. Clear memory and reload: MUST hit on-disk gob cache without rescanning!
	analysis.ResetStdlibDocMemory()
	idx2, st2 := analysis.LoadStdlibDocs(osfs, false)
	if st2.Err != nil || !st2.FromCache {
		t.Fatalf("expected second load to hit persistent disk cache, got fromCache=%v err=%v", st2.FromCache, st2.Err)
	}
	if idx2.LookupSymbol("fmt.Println") == nil {
		t.Fatalf("expected fmt.Println present in loaded gob cache")
	}

	// 3. Simulate a Go version upgrade (new VERSION + updated print.go) -> MUST auto-rescan!
	time.Sleep(15 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(tmpRoot, "VERSION"), []byte("go1.26.2\ntime 2026-02-01\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fmtDir, "print.go"), []byte(`package fmt

// Println formats using the default formats (v2 upgraded Go stdlib).
func Println(a ...any) (n int, err error) { return 0, nil }
`), 0o644); err != nil {
		t.Fatal(err)
	}

	idx3, st3 := analysis.LoadStdlibDocs(osfs, false)
	if st3.Err != nil {
		t.Fatalf("auto-rescan after Go upgrade failed: %v", st3.Err)
	}
	if st3.FromCache {
		t.Fatalf("expected auto-rescan (FromCache=false) after GOROOT VERSION/source update")
	}
	if st3.GoVersion != "go1.26.2" {
		t.Fatalf("expected updated GoVersion go1.26.2, got %q", st3.GoVersion)
	}
	sym3 := idx3.LookupSymbol("fmt.Println")
	if sym3 == nil || !strings.Contains(sym3.Doc, "v2 upgraded Go stdlib") {
		t.Fatalf("expected refreshed doc from upgraded Go stdlib, got %+v", sym3)
	}

	// 4. Manual forced rescan (:rescan-docs) always bypasses cache.
	_, st4 := analysis.RescanStdlibDocs(osfs)
	if st4.Err != nil || st4.FromCache {
		t.Fatalf("expected RescanStdlibDocs to force a real scan (FromCache=false), got fromCache=%v err=%v", st4.FromCache, st4.Err)
	}
}

func TestRealInstalledGoStdlibDocs(t *testing.T) {
	osfs := fs.NewOSFS()
	stdRoot := analysis.GoRootSrcDir(osfs)
	if !osfs.IsDir(stdRoot) {
		t.Skip("installed GOROOT/src not present on host")
	}
	cachePath := filepath.Join(t.TempDir(), "real-stdlib-docs.gob")
	analysis.SetStdlibCachePathForTest(cachePath)
	t.Cleanup(func() {
		analysis.SetStdlibCachePathForTest("")
	})

	idx, st := analysis.LoadStdlibDocs(osfs, false)
	if st.Err != nil {
		t.Fatalf("scanning real %s failed: %v", stdRoot, st.Err)
	}
	if st.PackageCount < 100 || st.SymbolCount < 3000 {
		t.Fatalf("expected real Go stdlib to have >=100 packages & >=3000 symbols, got %d pkgs / %d syms", st.PackageCount, st.SymbolCount)
	}
	for _, check := range []string{"fmt.Println", "strings.Split", "http.ListenAndServe", "json.Marshal", "append", "make"} {
		sym := idx.LookupSymbol(check)
		if sym == nil || sym.Doc == "" || sym.FilePath == "" {
			t.Fatalf("expected real stdlib doc+filepath for %q, got %+v", check, sym)
		}
	}
}
