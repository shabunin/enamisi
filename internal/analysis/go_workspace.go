package analysis

import (
	"path/filepath"
	"sort"

	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/gosem"
)

// AnalyzeGoFiles type-checks every package that contains one of files and returns the errors by
// file. A package that did not change since it was last asked about costs nothing. Files whose
// packages depend on something that is not loaded yet are returned in notLoaded, for WarmGo.
func AnalyzeGoFiles(fsys fs.FileSystem, projectRoot string, files []string, overrides map[string]string) (map[string][]Diagnostic, []string) {
	out := make(map[string][]Diagnostic)
	byDir := make(map[string]string)
	want := make(map[string]bool, len(files))
	var dirs []string
	for _, fp := range files {
		want[fp] = true
		d := filepath.Dir(fp)
		if _, ok := byDir[d]; !ok {
			byDir[d] = fp
			dirs = append(dirs, d)
		}
	}
	sort.Strings(dirs)
	var notLoaded []string
	for _, dir := range dirs {
		// A file without unsaved changes has no entry in overrides, and is read from the disk.
		src, haveSrc := overrides[byDir[dir]]
		snap := goSnapshotOpt(fsys, projectRoot, byDir[dir], src, haveSrc, overrides)
		if snap == nil {
			continue
		}
		found, err := snap.PackageDiagnostics(dir, false)
		if err == gosem.ErrNotReady {
			notLoaded = append(notLoaded, byDir[dir])
			continue
		}
		for fp, list := range found {
			if want[fp] {
				out[fp] = append(out[fp], goTypeDiagnostics(snap, list)...)
			}
		}
	}
	return out, notLoaded
}
