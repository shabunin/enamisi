package platform

import (
	"runtime"
	"runtime/debug"
	"strings"
	"time"
)

// Version is the version of the build when one is given to it:
// go build -ldflags "-X github.com/shabunin/enamisi/internal/platform.Version=1.2". Else it is the module's, which
// go install gives, or "dev".
var Version = ""

// Build is what is known of how the program running was built.
type Build struct {
	Version  string    // 1.2, or dev
	Revision string    // the commit it was built from, "" if unknown
	Time     time.Time // when that commit was made
	Modified bool      // built with changes that were not committed
	Go       string    // the version of Go
	Target   string    // linux/amd64
}

// BuildInfo is what the program running knows of its build: go build stamps the commit of the
// repository it is built in into the program.
func BuildInfo() Build {
	b := Build{Version: Version, Go: runtime.Version(), Target: HostSummary()}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		info = &debug.BuildInfo{}
	} else {
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				b.Revision = s.Value
			case "vcs.time":
				b.Time, _ = time.Parse(time.RFC3339, s.Value)
			case "vcs.modified":
				b.Modified = s.Value == "true"
			}
		}
	}
	// go build gives the module a version made of the commit (v0.0.0-20261214231823-44e5ae3b481a),
	// which says no more than the commit: a tag's version is kept.
	if v := strings.TrimSuffix(info.Main.Version, "+dirty"); b.Version == "" && ok && v != "" && v != "(devel)" &&
		(len(b.Revision) < 12 || !strings.Contains(v, b.Revision[:12])) {
		b.Version = v
	}
	if b.Version == "" {
		b.Version = "dev"
	}
	return b
}

// Short is the commit, as git log --oneline gives it.
func (b Build) Short() string {
	if len(b.Revision) > 7 {
		return b.Revision[:7]
	}
	return b.Revision
}

// String is the build on one line: dev · 44e5ae3+ (2026-12-15) · go1.26 · linux/amd64; a + says
// that it was built with changes that were not committed.
func (b Build) String() string {
	parts := []string{b.Version}
	if b.Revision != "" {
		rev := b.Short()
		if b.Modified {
			rev += "+"
		}
		if !b.Time.IsZero() {
			rev += " (" + b.Time.Local().Format("2006-01-02") + ")"
		}
		parts = append(parts, rev)
	}
	parts = append(parts, b.Go, b.Target)
	return strings.Join(parts, " · ")
}
