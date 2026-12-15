//go:build !(linux && (amd64 || arm64)) && !(windows && amd64)

package testrunner

import (
	"context"
	"errors"
)

func countInstructions(context.Context, string, string) (instructionCounts, string, error) {
	return instructionCounts{}, "", errors.New("only possible on Linux, and on Windows with an x86-64 processor")
}
