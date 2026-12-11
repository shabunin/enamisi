package analysis

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"charm-ide/internal/fs"
	"charm-ide/internal/platform"
)

//go:embed scripts/rename.py
var pythonRename string

// RenamePython renames the Python name at line/col (0-based, byte column) of filePath wherever it
// means the same, as Python's own parser sees it. Places that may mean the same are left alone and
// returned.
func RenamePython(fsys fs.FileSystem, projectRoot string, files []string, overrides map[string]string, filePath string, line, col int, oldName, newName string) (RenameResult, error) {
	var none RenameResult
	bin := platform.ResolveTool("python3")
	if bin == "" {
		return none, errors.New("python3 is not installed")
	}
	sources := make(map[string]string)
	for _, fp := range append([]string{filePath}, files...) {
		if DetectLang(fp) != LangPython {
			continue
		}
		src, open := overrides[fp]
		if !open {
			var err error
			if src, err = fsys.ReadFile(fp); err != nil {
				continue
			}
		}
		sources[fp] = strings.ReplaceAll(src, "\r\n", "\n")
	}
	req, err := json.Marshal(map[string]any{
		"files": sources, "root": projectRoot, "file": filePath, "line": line + 1, "col": col, "old": oldName, "new": newName,
	})
	if err != nil {
		return none, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-I", "-c", pythonRename)
	cmd.Stdin = bytes.NewReader(req)
	var out, msgs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &msgs
	if err := cmd.Run(); err != nil {
		text := strings.Split(strings.TrimSpace(msgs.String()), "\n")
		return none, fmt.Errorf("python3: %s", text[len(text)-1])
	}
	var res struct {
		Files map[string]string
		Count int
		Left  []string
		Error string
	}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		return none, err
	}
	if res.Error != "" {
		return none, errors.New(res.Error)
	}
	return RenameResult{Files: res.Files, Count: res.Count, Left: res.Left}, nil
}
