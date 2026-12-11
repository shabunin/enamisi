package shell

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestMaybeInjectColdGoVerbose(t *testing.T) {
	coldDir := t.TempDir()
	warmDir := t.TempDir()
	for i := 0; i < coldGoCacheThreshold+2; i++ {
		sub := filepath.Join(warmDir, fmt.Sprintf("%02x", i%16))
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sub, fmt.Sprintf("entry-%d", i)), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Cold cache injects -v on simple go run/build/test and preserves quoted args.
	got, notice := maybeInjectColdGoVerbose(`go run . "hello world"`, coldDir)
	if got != `go run -v . "hello world"` {
		t.Fatalf("cold go run = %q, want %q", got, `go run -v . "hello world"`)
	}
	if notice == "" {
		t.Fatalf("expected cold cache notice")
	}

	got, _ = maybeInjectColdGoVerbose("go test ./...", coldDir)
	if got != "go test -v ./..." {
		t.Fatalf("cold go test = %q, want %q", got, "go test -v ./...")
	}

	// Already verbose / json / piped commands are untouched.
	for _, cmd := range []string{
		"go run -v .",
		"go test -json ./...",
		"go run . | head -n 5",
		"go version",
		"ls -la",
	} {
		rewritten, n := maybeInjectColdGoVerbose(cmd, coldDir)
		if rewritten != cmd || n != "" {
			t.Fatalf("cmd %q should stay untouched, got (%q, %q)", cmd, rewritten, n)
		}
	}

	// Warm cache leaves command untouched.
	got, notice = maybeInjectColdGoVerbose("go run .", warmDir)
	if got != "go run ." || notice != "" {
		t.Fatalf("warm cache should not rewrite, got (%q, %q)", got, notice)
	}
}
