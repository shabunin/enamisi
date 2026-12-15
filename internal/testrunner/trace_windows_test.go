//go:build windows && amd64

package testrunner

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/shabunin/enamisi/internal/debugger"
	"github.com/shabunin/enamisi/internal/platform"
)

// What a library of the system calls in the program may call the library from the same place: the
// program has come back from it only once it is as deep as it was. Nor does another thread that comes by
// there meanwhile count.
func TestTracerComesBackFromLibraries(t *testing.T) {
	cc, _ := platform.ResolveCCompiler()
	if !platform.ForMicrosoft(cc) {
		t.Skip("no clang for Microsoft's C library")
	}
	req := request(t, "a.c", map[string]string{"a.c": `#include <stdlib.h>
#include <windows.h>

static __thread int deep;
static volatile LONG over;
static void sort(void);
static int compare(const void *a, const void *b) {
	if (deep-- > 0)
		sort();
	return *(const int *)a - *(const int *)b;
}
static void sort(void) {
	int v[2] = {2, 1};
	qsort(v, 2, sizeof *v, compare);
}
static DWORD WINAPI other(void *p) {
	while (!over) {
		deep = 2;
		sort();
	}
	return p != 0;
}
__attribute__((noinline)) int counted(int n) {
	volatile int sum = 0;
	for (int i = 0; i < n; i++)
		sum += i;
	return sum;
}
int main(void) {
	HANDLE t[2];
	for (int i = 0; i < 2; i++)
		t[i] = CreateThread(0, 0, other, 0, 0, 0);
	for (int i = 0; i < 200; i++) {
		deep = 3;
		sort();
		counted(10);
	}
	over = 1;
	WaitForMultipleObjects(2, t, 1, INFINITE);
	return 7;
}
`})
	bin := filepath.Join(t.TempDir(), "a.exe")
	args := debugger.CBuildArgsWith([]string{cc}, req.File, bin, "-O1", "-fuse-ld=lld", "-fms-runtime-lib=dll", "-Wl,-debug:symtab,-nodefaultlib:libcmt", "-lmsvcrt")
	if out, err := run(context.Background(), req.Root, nil, args...); err != nil {
		t.Fatal(err, out)
	}
	symbols, err := readSymbols(bin)
	if err != nil {
		t.Fatal(err)
	}
	var first uint64
	for range 3 {
		counts, exit, err := countInstructions(context.Background(), bin, req.Root)
		if err != nil || exit != "exit status 7" {
			t.Fatal(exit, err)
		}
		var n uint64
		for at, times := range counts.at {
			if symbols.name(at-counts.slide(symbols)) == "counted" {
				n += times
			}
		}
		if n < 200*10*3 || n%200 != 0 || first != 0 && n != first {
			t.Errorf("%d instructions of a function that was called 200 times, and %d before", n, first)
		}
		first = n
	}
}
