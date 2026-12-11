package debugger

import (
	"os"
	"testing"

	"charm-ide/internal/platform"
)

func TestMain(m *testing.M) {
	code := m.Run()
	platform.CleanupTemp()
	os.Exit(code)
}
