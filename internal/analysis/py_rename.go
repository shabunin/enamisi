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

	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/platform"
)

//go:embed scripts/rename.py
var pythonRename string

// RenamePython renames the Python name at line/col (0-based, byte column) of filePath wherever it
// means the same, as Python's own parser sees it. Places that may mean the same are left alone and
// returned.
func RenamePython(fsys fs.FileSystem, projectRoot string, files []string, overrides map[string]string, filePath string, line, col int, oldName, newName string) (RenameResult, error) {
	var none RenameResult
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
	var res struct {
		Files map[string]string
		Count int
		Left  []string
		Error string
	}
	if err := runPython(pythonRename, map[string]any{
		"files": sources, "root": projectRoot, "file": filePath, "line": line + 1, "col": col, "old": oldName, "new": newName,
	}, &res); err != nil {
		return none, err
	}
	if res.Error != "" {
		return none, errors.New(res.Error)
	}
	return RenameResult{Files: res.Files, Count: res.Count, Left: res.Left}, nil
}

// runPython runs one of our scripts, which reads JSON and writes JSON.
func runPython(script string, req, res any) error {
	bin := platform.ResolveTool("python3")
	if bin == "" {
		return errors.New("python3 is not installed")
	}
	in, err := json.Marshal(req)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-I", "-c", script)
	cmd.Stdin = bytes.NewReader(in)
	var out, msgs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &msgs
	if err := cmd.Run(); err != nil {
		text := strings.Split(strings.TrimSpace(msgs.String()), "\n")
		return fmt.Errorf("python3: %s", text[len(text)-1])
	}
	return json.Unmarshal(out.Bytes(), res)
}
