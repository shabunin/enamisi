package testrunner

import (
	"os"
	"testing"

	"charm-ide/internal/platform"
)

func TestMain(m *testing.M) {
	for _, k := range []string{"MAKEFLAGS", "MFLAGS", "MAKELEVEL"} { // as main does
		_ = os.Unsetenv(k)
	}
	code := m.Run()
	platform.CleanupTemp()
	os.Exit(code)
}
