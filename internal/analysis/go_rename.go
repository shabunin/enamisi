package analysis

import (
	"errors"
	"strings"

	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/gosem"
)

// RenameResult is a proposed rename: new contents by file, and how many identifiers changed.
type RenameResult struct {
	Files map[string]string
	Count int
	Left  []string // places that may mean the same, but were not changed
}

// RenameGo renames the Go identifier at line/col (0-based, byte column) of filePath, changing
// exactly the identifiers that refer to the same declaration. If the cursor is not on oldName, the
// package-level declaration with that name is renamed.
//
// The result is type-checked before it is returned, so a rename that would not compile, or that
// would make a name refer to something else, is refused.
func RenameGo(fsys fs.FileSystem, projectRoot string, _ []string, overrides map[string]string, filePath string, line, col int, oldName, newName string) (RenameResult, error) {
	var none RenameResult
	// A file without unsaved changes has no entry in overrides, and is read from the disk.
	src, haveSrc := overrides[filePath]
	snap := goSnapshotOpt(fsys, projectRoot, filePath, src, haveSrc, overrides)
	if snap == nil {
		return none, errors.New("the file has to be saved first")
	}
	c, err := snap.Rename(filePath, line, col, oldName, newName)
	if err != nil {
		return none, err
	}
	files, err := changedFiles(snap, c)
	if err != nil {
		return none, err
	}
	return RenameResult{Files: files, Count: c.Count, Left: c.Notes}, nil
}

// changedFiles returns the new content of the files that c changes, with the line endings that
// buffers have.
func changedFiles(snap *gosem.Snapshot, c *gosem.Change) (map[string]string, error) {
	files, err := snap.Apply(c)
	if err != nil {
		return nil, err
	}
	for fp, content := range files {
		files[fp] = strings.ReplaceAll(content, "\r\n", "\n")
	}
	return files, nil
}
