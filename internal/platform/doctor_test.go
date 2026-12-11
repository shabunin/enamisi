package platform

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRunDoctorAndFormatting(t *testing.T) {
	rep := RunDoctor()
	if rep == nil {
		t.Fatal("expected non-nil DoctorReport")
	}
	if rep.Host == "" || rep.Shell == "" || rep.TotalCount == 0 {
		t.Fatalf("incomplete doctor report: %+v", rep)
	}

	plain := FormatDoctorText(rep, false)
	if !strings.Contains(plain, "CharmIDE Doctor") || !strings.Contains(plain, "Go Toolchain") || !strings.Contains(plain, "Python Toolchain") {
		t.Fatalf("unexpected plain doctor output:\n%s", plain)
	}
	if strings.Contains(plain, "\x1b[") {
		t.Fatalf("expected no ANSI codes in plain output")
	}

	ansi := FormatDoctorText(rep, true)
	if !strings.Contains(ansi, "\x1b[") {
		t.Fatalf("expected ANSI escape codes in colored output")
	}

	js := FormatDoctorJSON(rep)
	var decoded DoctorReport
	if err := json.Unmarshal([]byte(js), &decoded); err != nil {
		t.Fatalf("invalid JSON doctor output: %v\n%s", err, js)
	}
	if decoded.Host != rep.Host || len(decoded.Checks) != len(rep.Checks) {
		t.Fatalf("JSON roundtrip mismatch: got %d checks, want %d", len(decoded.Checks), len(rep.Checks))
	}
}

func TestResolveToolsAndHeaders(t *testing.T) {
	ResetCaches()
	goBin := ResolveTool("go")
	if goBin == "" {
		t.Fatal("expected go to resolve on host running go test")
	}
	if GoRootSrcDir() == "" {
		t.Fatal("expected non-empty GoRootSrcDir on host running go test")
	}
	if HostSummary() == "" || ShellName() == "" {
		t.Fatalf("expected host summary and shell name")
	}
}
