package platform

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSysStatsParsingAndFormatting(t *testing.T) {
	dir := t.TempDir()
	upPath := filepath.Join(dir, "uptime")
	memPath := filepath.Join(dir, "meminfo")

	if err := os.WriteFile(upPath, []byte("3725.42 1234.56\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	up, ok := readProcUptime(upPath)
	if !ok || FormatUptime(up) != "1h02m" {
		t.Fatalf("expected 1h02m uptime, got ok=%v %q", ok, FormatUptime(up))
	}

	memContent := "MemTotal:       786432 kB\nMemFree:        400000 kB\nMemAvailable:   622592 kB\n"
	if err := os.WriteFile(memPath, []byte(memContent), 0o644); err != nil {
		t.Fatal(err)
	}
	used, total, ok := readProcMemInfo(memPath)
	if !ok {
		t.Fatal("expected readProcMemInfo to succeed")
	}
	if got := FormatMemUsage(used, total); got != "160M/768M" {
		t.Fatalf("expected 160M/768M, got %q", got)
	}

	if got := FormatUptime(42 * time.Second); got != "42s" {
		t.Fatalf("expected 42s, got %q", got)
	}
	if got := FormatUptime(26 * time.Hour); got != "1d02h" {
		t.Fatalf("expected 1d02h, got %q", got)
	}
}
