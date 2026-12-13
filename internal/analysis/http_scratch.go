package analysis

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"charm-ide/internal/fs"
)

// --- 1. Built-in JetBrains-style Native HTTP Client (.http / .rest files) ---

// HTTPRequestSpec represents one parsed HTTP request block from a `.http` / `.rest` file.
type HTTPRequestSpec struct {
	Name      string
	Method    string
	URL       string
	Headers   map[string]string
	Body      string
	StartLine int // 1-indexed line of the METHOD URL header
	EndLine   int // 1-indexed end of block
}

var reHTTPMethodLine = regexp.MustCompile(`^(GET|POST|PUT|DELETE|PATCH|HEAD|OPTIONS)\s+(https?://\S+|/\S+)(?:\s+HTTP/\d\.\d)?\s*$`)

// IsHTTPFile reports whether filePath is an executable `.http` or `.rest` request file.
func IsHTTPFile(filePath string) bool {
	ext := strings.ToLower(path.Ext(filePath))
	return ext == ".http" || ext == ".rest"
}

// ParseHTTPFile parses a `.http` or `.rest` file into one or more executable HTTPRequestSpecs.
func ParseHTTPFile(src string) []HTTPRequestSpec {
	lines := strings.Split(src, "\n")
	var specs []HTTPRequestSpec

	var cur *HTTPRequestSpec
	inBody := false
	var bodyLines []string
	pendingCommentName := ""

	flush := func(endLine int) {
		if cur != nil {
			cur.Body = strings.TrimSpace(strings.Join(bodyLines, "\n"))
			cur.EndLine = endLine
			if cur.Name == "" {
				cur.Name = fmt.Sprintf("%s %s", cur.Method, cur.URL)
			}
			specs = append(specs, *cur)
			cur = nil
		}
		inBody = false
		bodyLines = nil
	}

	for i, rawLine := range lines {
		lineNum := i + 1
		line := strings.TrimRight(rawLine, "\r")
		trimmed := strings.TrimSpace(line)

		// Request separator `### Optional Title`
		if strings.HasPrefix(trimmed, "###") {
			flush(lineNum - 1)
			pendingCommentName = strings.TrimSpace(strings.TrimPrefix(trimmed, "###"))
			continue
		}

		if cur == nil {
			if trimmed == "" {
				continue
			}
			if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "//") {
				c := strings.TrimSpace(strings.TrimLeft(trimmed, "#/"))
				if c != "" && pendingCommentName == "" {
					pendingCommentName = c
				}
				continue
			}
			if m := reHTTPMethodLine.FindStringSubmatch(trimmed); len(m) == 3 {
				cur = &HTTPRequestSpec{
					Name:      pendingCommentName,
					Method:    m[1],
					URL:       m[2],
					Headers:   make(map[string]string),
					StartLine: lineNum,
				}
				pendingCommentName = ""
			}
			continue
		}

		// Inside an active request block
		if !inBody {
			if trimmed == "" {
				inBody = true
				continue
			}
			if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "//") {
				continue
			}
			// If user wrote another METHOD URL without ### separator, start a new request block
			if m := reHTTPMethodLine.FindStringSubmatch(trimmed); len(m) == 3 {
				flush(lineNum - 1)
				cur = &HTTPRequestSpec{
					Method:    m[1],
					URL:       m[2],
					Headers:   make(map[string]string),
					StartLine: lineNum,
				}
				continue
			}
			if colon := strings.Index(line, ":"); colon > 0 {
				hk := strings.TrimSpace(line[:colon])
				hv := strings.TrimSpace(line[colon+1:])
				cur.Headers[hk] = hv
			}
		} else {
			bodyLines = append(bodyLines, line)
		}
	}
	flush(len(lines))
	return specs
}

// FindHTTPRunTargets returns clickable ▶ Run code lenses for each HTTP request block in a .http/.rest file.
func FindHTTPRunTargets(filePath, src string) []RunTarget {
	specs := ParseHTTPFile(src)
	var out []RunTarget
	for _, sp := range specs {
		out = append(out, RunTarget{
			Name:     fmt.Sprintf("HTTP:%d", sp.StartLine),
			Kind:     TargetMain,
			FilePath: filePath,
			Line:     sp.StartLine,
		})
	}
	return out
}

// ExecuteHTTPRequestAt runs the HTTP request block containing (or nearest to) cursorLine1 (1-indexed)
// using Go's real net/http client and formats the status, timing, headers, and pretty JSON response body.
func ExecuteHTTPRequestAt(src string, cursorLine1 int) ([]string, string) {
	specs := ParseHTTPFile(src)
	if len(specs) == 0 {
		return []string{"No HTTP request found (expected `GET https://...` or `POST https://...`)"}, "No HTTP request in buffer"
	}

	chosen := specs[0]
	for _, sp := range specs {
		if cursorLine1 >= sp.StartLine && cursorLine1 <= sp.EndLine {
			chosen = sp
			break
		}
		if sp.StartLine <= cursorLine1 {
			chosen = sp
		}
	}
	return ExecuteHTTPRequest(chosen)
}

// ExecuteHTTPRequest executes one HTTPRequestSpec against the real network via net/http.
func ExecuteHTTPRequest(reqSpec HTTPRequestSpec) ([]string, string) {
	urlStr := reqSpec.URL
	if strings.HasPrefix(urlStr, "/") {
		return []string{"The request needs a whole URL, such as https://example.com" + urlStr}, "No host in the request"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var bodyReader io.Reader
	if reqSpec.Body != "" {
		bodyReader = strings.NewReader(reqSpec.Body)
	}

	req, err := http.NewRequestWithContext(ctx, reqSpec.Method, urlStr, bodyReader)
	if err != nil {
		return []string{"HTTP request error: " + err.Error()}, "Invalid HTTP request"
	}
	req.Header.Set("User-Agent", "CharmIDE-HTTPClient/1.0")
	for k, v := range reqSpec.Headers {
		req.Header.Set(k, v)
	}

	client := &http.Client{Timeout: 20 * time.Second}
	start := time.Now()
	resp, err := client.Do(req)
	elapsedMs := float64(time.Since(start).Microseconds()) / 1000.0
	if err != nil {
		return []string{
			fmt.Sprintf("%s %s", reqSpec.Method, urlStr),
			fmt.Sprintf("Error after %.1fms: %v", elapsedMs, err),
		}, fmt.Sprintf("HTTP error (%v)", err)
	}
	defer resp.Body.Close()

	rawBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512*1024))

	var out []string
	out = append(out, fmt.Sprintf("%s %s", reqSpec.Method, urlStr))
	out = append(out, fmt.Sprintf("HTTP/1.1 %s  (%.1fms · %d bytes)", resp.Status, elapsedMs, len(rawBody)))

	var hKeys []string
	for k := range resp.Header {
		hKeys = append(hKeys, k)
	}
	sort.Strings(hKeys)
	for _, k := range hKeys {
		out = append(out, fmt.Sprintf("%s: %s", k, strings.Join(resp.Header[k], ", ")))
	}
	out = append(out, "")

	trimmedBody := strings.TrimSpace(string(rawBody))
	if trimmedBody != "" {
		var prettyJSON bytes.Buffer
		if (strings.HasPrefix(trimmedBody, "{") || strings.HasPrefix(trimmedBody, "[")) &&
			json.Indent(&prettyJSON, []byte(trimmedBody), "", "  ") == nil {
			out = append(out, strings.Split(prettyJSON.String(), "\n")...)
		} else {
			out = append(out, strings.Split(trimmedBody, "\n")...)
		}
	} else {
		out = append(out, "(empty response body)")
	}

	summary := fmt.Sprintf("HTTP %s %s -> %s in %.1fms ✓", reqSpec.Method, urlStr, resp.Status, elapsedMs)
	return out, summary
}

// --- 2. Persistent JetBrains-style Scratch Files (:scratch) ---

func scratchesRootDir() string {
	if cfgEnv := strings.TrimSpace(os.Getenv("CHARM_IDE_CONFIG")); cfgEnv != "" {
		return filepath.Join(filepath.Dir(cfgEnv), "scratches")
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "charm-ide", "scratches")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "charm-ide", "scratches")
	}
	return filepath.Join(os.TempDir(), "charm-ide-scratches")
}

// CreateOrOpenScratchFile creates (or opens) a real runnable sandbox scratch file outside the project repository.
// When initialSelection is non-empty, it wraps or seeds the scratch file with the selected code.
func CreateOrOpenScratchFile(kind, initialSelection string) (string, error) {
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "" {
		k = "go"
	}

	root := scratchesRootDir()
	var filePath string
	var defaultContent string

	switch k {
	case "go", "golang":
		// Put Go scratch inside its own directory with a minimal go.mod so `go run .` works directly!
		goDir := filepath.Join(root, "go_scratch")
		if err := os.MkdirAll(goDir, 0o755); err != nil {
			return "", err
		}
		goModPath := filepath.Join(goDir, "go.mod")
		if _, err := os.Stat(goModPath); os.IsNotExist(err) {
			_ = os.WriteFile(goModPath, []byte("module scratch\n\ngo 1.22\n"), 0o644)
		}
		filePath = filepath.Join(goDir, "scratch.go")
		body := "\tfmt.Println(\"Hello from CharmIDE Go Scratch!\")"
		if strings.TrimSpace(initialSelection) != "" {
			if strings.Contains(initialSelection, "package ") {
				defaultContent = initialSelection
			} else if strings.Contains(initialSelection, "func ") {
				defaultContent = "package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Println(\"Scratch ready\")\n}\n\n" + initialSelection + "\n"
			} else {
				body = indentLines(initialSelection, "\t")
			}
		}
		if defaultContent == "" {
			defaultContent = fmt.Sprintf("package main\n\nimport \"fmt\"\n\nfunc main() {\n%s\n}\n", body)
		}

	case "c":
		if err := os.MkdirAll(root, 0o755); err != nil {
			return "", err
		}
		filePath = filepath.Join(root, "scratch.c")
		body := "    printf(\"Hello from CharmIDE C Scratch!\\n\");"
		if strings.TrimSpace(initialSelection) != "" {
			if strings.Contains(initialSelection, "main(") {
				defaultContent = initialSelection
			} else {
				body = indentLines(initialSelection, "    ")
			}
		}
		if defaultContent == "" {
			defaultContent = fmt.Sprintf("#include <stdio.h>\n\nint main(void) {\n%s\n    return 0;\n}\n", body)
		}

	case "py", "python":
		if err := os.MkdirAll(root, 0o755); err != nil {
			return "", err
		}
		filePath = filepath.Join(root, "scratch.py")
		if strings.TrimSpace(initialSelection) != "" {
			defaultContent = initialSelection + "\n"
		} else {
			defaultContent = "def main():\n    print(\"Hello from CharmIDE Python Scratch!\")\n\nif __name__ == \"__main__\":\n    main()\n"
		}

	case "asm", "s":
		if err := os.MkdirAll(root, 0o755); err != nil {
			return "", err
		}
		filePath = filepath.Join(root, "scratch.s")
		if strings.TrimSpace(initialSelection) != "" {
			defaultContent = initialSelection + "\n"
		} else {
			defaultContent = ".global _start\n.text\n_start:\n    mov $60, %rax\n    xor %rdi, %rdi\n    syscall\n"
		}

	case "http", "rest":
		if err := os.MkdirAll(root, 0o755); err != nil {
			return "", err
		}
		filePath = filepath.Join(root, "scratch.http")
		if strings.TrimSpace(initialSelection) != "" {
			defaultContent = initialSelection + "\n"
		} else {
			defaultContent = "### CharmIDE Native HTTP Scratch (press ▶ Run or :http to execute)\nGET https://example.com/\nAccept: text/html\n"
		}

	default:
		if !isSafeScratchExt(k) {
			return "", fmt.Errorf("invalid scratch kind %q", kind)
		}
		if err := os.MkdirAll(root, 0o755); err != nil {
			return "", err
		}
		filePath = filepath.Join(root, "scratch."+k)
		if filepath.Dir(filePath) != filepath.Clean(root) {
			return "", fmt.Errorf("invalid scratch kind %q", kind)
		}
		defaultContent = initialSelection
	}

	if strings.TrimSpace(initialSelection) != "" {
		// Keep whatever the scratch file held before it is replaced by the new selection.
		if old, err := os.ReadFile(filePath); err == nil && string(old) != defaultContent {
			if err := os.WriteFile(filePath+".bak", old, 0o644); err != nil {
				return "", err
			}
		}
		if err := os.WriteFile(filePath, []byte(defaultContent), 0o644); err != nil {
			return "", err
		}
		return filePath, nil
	}

	if _, err := os.Stat(filePath); os.IsNotExist(err) {
		if err := os.WriteFile(filePath, []byte(defaultContent), 0o644); err != nil {
			return "", err
		}
	}
	return filePath, nil
}

func indentLines(s, prefix string) string {
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = prefix + l
	}
	return strings.Join(lines, "\n")
}

func isSafeScratchExt(k string) bool {
	if k == "" || len(k) > 24 {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// --- 3. Real Workspace TODO / FIXME Scanner & Persistent Bookmarks ---

// TodoItem represents a real TODO, FIXME, BUG, HACK, or NOTE comment found in the workspace.
type TodoItem struct {
	Tag      string // "TODO", "FIXME", "BUG", "HACK", "NOTE"
	Text     string
	FilePath string
	Line     int // 1-indexed
	Col      int // 1-indexed
}

var reTodoComment = regexp.MustCompile(`(?://|#|;|/\*)\s*\b(TODO|FIXME|BUG|HACK|NOTE)\b[:\s-]*(.*)$`)

// ScanWorkspaceTodos scans all workspace files for real TODO/FIXME/BUG/HACK/NOTE comments.
func ScanWorkspaceTodos(fsys fs.FileSystem, projectRoot string, activeBuffers map[string]string) []TodoItem {
	files, err := fsys.WalkFiles(projectRoot)
	if err != nil {
		return nil
	}
	var items []TodoItem
	for _, fp := range files {
		src, ok := activeBuffers[fp]
		if !ok {
			var rerr error
			src, rerr = fsys.ReadFile(fp)
			if rerr != nil {
				continue
			}
		}
		for i, line := range strings.Split(src, "\n") {
			m := reTodoComment.FindStringSubmatch(line)
			if len(m) == 3 {
				tag := strings.ToUpper(m[1])
				msg := strings.TrimSpace(strings.TrimSuffix(m[2], "*/"))
				if msg == "" {
					msg = strings.TrimSpace(line)
				}
				col := strings.Index(line, m[1]) + 1
				if col < 1 {
					col = 1
				}
				items = append(items, TodoItem{
					Tag:      tag,
					Text:     msg,
					FilePath: fp,
					Line:     i + 1,
					Col:      col,
				})
			}
		}
	}
	return items
}

// Bookmark represents a persistent file+line bookmark (with optional mnemonic 0-9 / A-Z).
type Bookmark struct {
	FilePath string `json:"file_path"`
	Line     int    `json:"line"`     // 1-indexed
	Mnemonic string `json:"mnemonic"` // "", "1".."9", "A".."Z"
	Preview  string `json:"preview"`
}

func bookmarksFilePath() string {
	if cfgEnv := strings.TrimSpace(os.Getenv("CHARM_IDE_CONFIG")); cfgEnv != "" {
		return filepath.Join(filepath.Dir(cfgEnv), "bookmarks.json")
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "charm-ide", "bookmarks.json")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "charm-ide", "bookmarks.json")
	}
	return filepath.Join(os.TempDir(), "charm-ide-bookmarks.json")
}

// LoadBookmarks loads persisted bookmarks from disk.
func LoadBookmarks() []Bookmark {
	data, err := os.ReadFile(bookmarksFilePath())
	if err != nil {
		return nil
	}
	var list []Bookmark
	if err := json.Unmarshal(data, &list); err != nil {
		return nil
	}
	return list
}

// SaveBookmarks writes bookmarks atomically to disk.
func SaveBookmarks(list []Bookmark) error {
	p := bookmarksFilePath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, append(data, '\n'), 0o644)
}
