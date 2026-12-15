package debugger

import (
	"os"
	"testing"

	"github.com/shabunin/enamisi/internal/platform"
)

func TestMain(m *testing.M) {
	code := m.Run()
	platform.CleanupTemp()
	os.Exit(code)
}
