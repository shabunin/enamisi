package platform

import (
	"testing"
	"time"
)

func TestBuildIsWrittenOnOneLine(t *testing.T) {
	b := Build{Version: "dev", Revision: "44e5ae3d0c1f", Time: time.Date(2026, 12, 15, 12, 0, 0, 0, time.Local), Modified: true, Go: "go1.26", Target: "linux/amd64"}
	if got := b.String(); got != "dev · 44e5ae3+ (2026-12-15) · go1.26 · linux/amd64" {
		t.Errorf("%q", got)
	}
	b = Build{Version: "1.2", Go: "go1.26", Target: "linux/amd64"}
	if got := b.String(); got != "1.2 · go1.26 · linux/amd64" {
		t.Errorf("%q", got)
	}
	if got := BuildInfo(); got.Version == "" || got.Go == "" {
		t.Errorf("BuildInfo: %+v", got)
	}
}
