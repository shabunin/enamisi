package analysis_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shabunin/enamisi/internal/analysis"
)

func TestCMakeAndMakeLibraryHeaderScanning(t *testing.T) {
	root := t.TempDir()
	extLibDir := filepath.Join(root, "deps", "fastmath", "include")
	makeLibDir := filepath.Join(root, "vendor", "netbuf")
	ccLibDir := filepath.Join(root, "third_party", "codec")
	for _, d := range []string{extLibDir, makeLibDir, ccLibDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Real library headers in CMake, Makefile, and compile_commands.json directories
	fastMathH := filepath.Join(extLibDir, "fastmath.h")
	_ = os.WriteFile(fastMathH, []byte(`#pragma once
#define FASTMATH_PI 3.14159265
typedef double fm_scalar_t;
struct FastVec2 { double x; double y; };
double fm_dot_product(const struct FastVec2 *a, const struct FastVec2 *b);
`), 0o644)

	netBufH := filepath.Join(makeLibDir, "netbuf.h")
	_ = os.WriteFile(netBufH, []byte(`#define NETBUF_MAX_LEN 4096
int netbuf_write_frame(void *buf, int len);
`), 0o644)

	codecH := filepath.Join(ccLibDir, "codec.h")
	_ = os.WriteFile(codecH, []byte(`int codec_decode_packet(const unsigned char *in, int size);
`), 0o644)

	// 2. Real CMakeLists.txt + Makefile + compile_commands.json
	_ = os.WriteFile(filepath.Join(root, "CMakeLists.txt"), []byte(`cmake_minimum_required(VERSION 3.20)
project(demo C)
add_executable(demo main.c)
target_include_directories(demo PRIVATE ${CMAKE_SOURCE_DIR}/deps/fastmath/include)
`), 0o644)

	_ = os.WriteFile(filepath.Join(root, "Makefile"), []byte(`CFLAGS += -O2 -I$(CURDIR)/vendor/netbuf
all:
	gcc $(CFLAGS) main.c -o demo
`), 0o644)

	_ = os.WriteFile(filepath.Join(root, "compile_commands.json"), []byte(`[
  {
    "directory": "`+filepath.ToSlash(root)+`",
    "command": "gcc -isystem third_party/codec -c main.c",
    "file": "main.c"
  }
]`), 0o644)

	mainC := filepath.Join(root, "main.c")
	mainSrc := `#include <fastmath.h>
#include "netbuf.h"
#include <codec.h>

int main(void) {
    fm_dot_product(0, 0);
    netbuf_write_frame(0, NETBUF_MAX_LEN);
    return codec_decode_packet(0, 0);
}
`
	_ = os.WriteFile(mainC, []byte(mainSrc), 0o644)

	// 3. Run real scanner with live progress callback
	var progEvents int
	idx, disc := analysis.ScanProjectLibraryHeadersWithProgress(root, func(p analysis.DocScanProgress) {
		progEvents++
	})
	if progEvents == 0 {
		t.Fatalf("expected live progress events while scanning CMake/Make library headers")
	}
	if len(disc.Dirs) < 3 {
		t.Fatalf("expected >= 3 discovered include dirs from CMake/Make/compile_commands, got %+v", disc)
	}
	for _, wantSym := range []string{"fm_dot_product", "FASTMATH_PI", "FastVec2", "netbuf_write_frame", "NETBUF_MAX_LEN", "codec_decode_packet"} {
		if _, ok := idx.ByName[wantSym]; !ok {
			t.Fatalf("expected symbol %q in scanned library header index, got keys=%v", wantSym, len(idx.ByName))
		}
	}

	// 4. Verify Go-to-Definition on `#include <fastmath.h>` jumps to real CMake include header!
	incSym := analysis.ResolveNativeDefinition(mainC, mainSrc, 0, 14)
	if incSym == nil || incSym.FilePath != fastMathH {
		t.Fatalf("expected gd on #include <fastmath.h> to jump to %s, got %+v", fastMathH, incSym)
	}

	// 5. Verify Hover / Go-to-Definition on library function `fm_dot_product`
	fnSym := analysis.ResolveNativeHover(mainC, mainSrc, 5, 8)
	if fnSym == nil || fnSym.FilePath != fastMathH || !strings.Contains(fnSym.Signature, "fm_dot_product") {
		t.Fatalf("expected hover/def on fm_dot_product to resolve to %s, got %+v", fastMathH, fnSym)
	}

	// 6. Verify Autocomplete suggests library symbols from CMake/Make headers
	comps := analysis.CompleteNative(mainC, "    netbuf_", 0, 11, nil)
	foundComp := false
	for _, c := range comps {
		if c.Label == "netbuf_write_frame" {
			foundComp = true
			break
		}
	}
	if !foundComp {
		t.Fatalf("expected CompleteNative to suggest netbuf_write_frame from Makefile -I header, got %+v", comps)
	}
}
