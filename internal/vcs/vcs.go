package vcs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"charm-ide/internal/platform"
)

// GutterSign classifies a line's real Git modification state relative to HEAD.
type GutterSign uint8

const (
	SignNone     GutterSign = 0
	SignAdded    GutterSign = 1 // Green ▎
	SignModified GutterSign = 2 // Blue/Cyan ▎
	SignDeleted  GutterSign = 3 // Red ▾
)

// BlameEntry holds real `git blame` metadata for a single 1-indexed line.
type BlameEntry struct {
	Hash    string
	Author  string
	Date    string
	Summary string
}

// GitLineSignsForBuffer compares live in-memory buffer content against real `git show HEAD:<relPath>`
// so the editor gutter reflects unsaved edits against Git HEAD in real time.
func GitLineSignsForBuffer(projectRoot, filePath, liveContent string) map[int]GutterSign {
	headContent, inRepo, ok := gitHeadFileContent(projectRoot, filePath)
	if !inRepo {
		return nil
	}
	if !ok {
		return nil
	}
	return ComputeLineSigns(strings.ReplaceAll(headContent, "\r\n", "\n"), strings.ReplaceAll(liveContent, "\r\n", "\n"))
}

// TrackedAtHead tells whether Git has a committed version of a file, to compare its lines with.
// It is asked at each key, and answers from what it remembers until the repository changes.
func TrackedAtHead(projectRoot, filePath string) bool {
	_, inRepo, ok := gitHeadFileContent(projectRoot, filePath)
	return inRepo && ok
}

type headCacheKey struct {
	repoRoot string
	filePath string
}

type headCacheEntry struct {
	stamp   string
	content string
	ok      bool
}

var (
	headCacheMu sync.RWMutex
	headCache   = make(map[headCacheKey]headCacheEntry)
)

// InvalidateHeadCache clears cached Git HEAD blobs for repoRoot (or all repos if repoRoot == "").
func InvalidateHeadCache(repoRoot string) {
	headCacheMu.Lock()
	defer headCacheMu.Unlock()
	if repoRoot == "" {
		clear(headCache)
		return
	}
	clean := filepath.Clean(repoRoot)
	for k := range headCache {
		if k.repoRoot == clean || k.repoRoot == repoRoot {
			delete(headCache, k)
		}
	}
}

func findGitRoot(startDir string) (repoRoot string, gitDir string, ok bool) {
	cur := filepath.Clean(startDir)
	for {
		candidate := filepath.Join(cur, ".git")
		info, err := os.Stat(candidate)
		if err == nil {
			if info.IsDir() {
				return cur, candidate, true
			}
			// Worktree or submodule (.git file)
			return cur, "", true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", "", false
		}
		cur = parent
	}
}

func computeGitHeadStamp(gitDir string) string {
	if gitDir == "" {
		return ""
	}
	var b strings.Builder
	statAppend := func(p string) {
		if st, err := os.Stat(p); err == nil {
			b.WriteString(strconv.FormatInt(st.ModTime().UnixNano(), 10))
			b.WriteByte(':')
			b.WriteString(strconv.FormatInt(st.Size(), 10))
			b.WriteByte(';')
		} else {
			b.WriteString("-;")
		}
	}
	headPath := filepath.Join(gitDir, "HEAD")
	statAppend(headPath)
	statAppend(filepath.Join(gitDir, "index"))
	if raw, err := os.ReadFile(headPath); err == nil {
		line := strings.TrimSpace(string(raw))
		b.WriteString(line)
		b.WriteByte(';')
		if strings.HasPrefix(line, "ref:") {
			refRel := strings.TrimSpace(strings.TrimPrefix(line, "ref:"))
			statAppend(filepath.Join(gitDir, filepath.FromSlash(refRel)))
		}
	}
	return b.String()
}

func gitHeadFileContent(projectRoot, filePath string) (content string, inRepo bool, ok bool) {
	if filePath == "" {
		return "", false, false
	}
	dir := projectRoot
	if dir == "" {
		dir = filepath.Dir(filePath)
	}
	repoRoot, gitDir, found := findGitRoot(dir)
	if !found {
		return "", false, false
	}
	gitBin := platform.ResolveTool("git")
	if gitBin == "" {
		return "", true, false
	}

	stamp := computeGitHeadStamp(gitDir)
	key := headCacheKey{repoRoot: repoRoot, filePath: filePath}
	if stamp != "" {
		headCacheMu.RLock()
		if entry, exists := headCache[key]; exists && entry.stamp == stamp {
			headCacheMu.RUnlock()
			return entry.content, true, entry.ok
		}
		headCacheMu.RUnlock()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if gitDir == "" {
		// Worktree / submodule: resolve exact toplevel via git
		topCmd := exec.CommandContext(ctx, gitBin, "rev-parse", "--show-toplevel")
		topCmd.Dir = dir
		topCmd.Env = os.Environ()
		platform.ConfigureProcessGroup(topCmd)
		topOut, err := topCmd.Output()
		if err != nil {
			return "", false, false
		}
		repoRoot = strings.TrimSpace(string(topOut))
	}

	rel, err := filepath.Rel(repoRoot, filePath)
	if err != nil || strings.HasPrefix(rel, "..") {
		return "", true, false
	}
	relSlash := filepath.ToSlash(rel)

	showCmd := exec.CommandContext(ctx, gitBin, "show", "HEAD:"+relSlash)
	showCmd.Dir = repoRoot
	showCmd.Env = os.Environ()
	platform.ConfigureProcessGroup(showCmd)
	out, err := showCmd.Output()
	if err != nil {
		if stamp != "" {
			headCacheMu.Lock()
			headCache[key] = headCacheEntry{stamp: stamp, ok: false}
			headCacheMu.Unlock()
		}
		return "", true, false
	}
	text := string(out)
	if stamp != "" {
		headCacheMu.Lock()
		headCache[key] = headCacheEntry{stamp: stamp, content: text, ok: true}
		headCacheMu.Unlock()
	}
	return text, true, true
}

// GitBlameFile runs real `git blame --line-porcelain -- <filePath>` and returns 1-indexed line -> BlameEntry.
func GitBlameFile(projectRoot, filePath string) map[int]BlameEntry {
	gitBin := platform.ResolveTool("git")
	if gitBin == "" || filePath == "" {
		return nil
	}
	dir := projectRoot
	if dir == "" {
		dir = filepath.Dir(filePath)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, gitBin, "blame", "--line-porcelain", "--", filePath)
	cmd.Dir = dir
	cmd.Env = os.Environ()
	platform.ConfigureProcessGroup(cmd)
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		return nil
	}

	res := make(map[int]BlameEntry)
	var curHash, curAuthor, curDate, curSummary string
	curLine := 0

	for _, ln := range strings.Split(string(out), "\n") {
		if len(ln) >= 40 && isHexHash(ln[:40]) {
			fields := strings.Fields(ln)
			curHash = fields[0][:8]
			if len(fields) >= 3 {
				curLine, _ = strconv.Atoi(fields[2])
			}
			continue
		}
		switch {
		case strings.HasPrefix(ln, "author "):
			curAuthor = strings.TrimSpace(strings.TrimPrefix(ln, "author "))
		case strings.HasPrefix(ln, "author-time "):
			tsStr := strings.TrimSpace(strings.TrimPrefix(ln, "author-time "))
			if sec, err := strconv.ParseInt(tsStr, 10, 64); err == nil {
				curDate = time.Unix(sec, 0).Format("2006-01-02")
			}
		case strings.HasPrefix(ln, "summary "):
			curSummary = strings.TrimSpace(strings.TrimPrefix(ln, "summary "))
		case strings.HasPrefix(ln, "\t"):
			if curLine > 0 {
				res[curLine] = BlameEntry{
					Hash:    curHash,
					Author:  curAuthor,
					Date:    curDate,
					Summary: curSummary,
				}
			}
		}
	}
	return res
}

// GitFileDiff runs real `git diff HEAD -- <filePath>` (and `git status -s -- <filePath>`) for the Output panel.
func GitFileDiff(projectRoot, filePath string) ([]string, string) {
	gitBin := platform.ResolveTool("git")
	if gitBin == "" {
		return []string{"git binary not found in PATH"}, "git not installed"
	}
	dir := projectRoot
	if dir == "" && filePath != "" {
		dir = filepath.Dir(filePath)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	args := []string{"-c", "core.quotepath=off", "diff", "--no-color", "HEAD"}
	if filePath != "" {
		args = append(args, "--", filePath)
	}
	cmd := exec.CommandContext(ctx, gitBin, args...)
	cmd.Dir = dir
	cmd.Env = os.Environ()
	platform.ConfigureProcessGroup(cmd)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	_ = cmd.Run()

	raw := strings.TrimRight(buf.String(), "\n")
	if raw == "" {
		return []string{"(working tree matches git HEAD — no uncommitted diff)"}, "Git working tree clean ✓"
	}
	lines := strings.Split(raw, "\n")
	return lines, fmt.Sprintf("git diff HEAD (%d lines)", len(lines))
}

func isHexHash(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// --- Persistent Local History Store (JetBrains Local History) ---

// HistorySnapshot describes one real point-in-time file snapshot stored on disk.
type HistorySnapshot struct {
	ID        string    `json:"id"`
	FilePath  string    `json:"file_path"`
	Action    string    `json:"action"` // "initial", "save", "format", "refactor", "pre-restore"
	Timestamp time.Time `json:"timestamp"`
	Lines     int       `json:"lines"`
	Bytes     int       `json:"bytes"`
	SHA256    string    `json:"sha256"`
}

func localHistoryRootDir() string {
	if env := strings.TrimSpace(os.Getenv("CHARM_IDE_HISTORY_DIR")); env != "" {
		return env
	}
	if cfgEnv := strings.TrimSpace(os.Getenv("CHARM_IDE_CONFIG")); cfgEnv != "" {
		return filepath.Join(filepath.Dir(cfgEnv), "local-history")
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")); xdg != "" {
		return filepath.Join(xdg, "charm-ide", "local-history")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".cache", "charm-ide", "local-history")
	}
	return filepath.Join(os.TempDir(), "charm-ide-local-history")
}

func fileHistoryDir(filePath string) string {
	clean := filepath.Clean(filePath)
	sum := sha256.Sum256([]byte(clean))
	bucket := hex.EncodeToString(sum[:12])
	return filepath.Join(localHistoryRootDir(), bucket)
}

// RecordSnapshot persists a real local history snapshot of filePath's content on disk.
// Consecutive identical contents are deduplicated automatically; up to 30 snapshots are retained per file.
func RecordSnapshot(filePath, action, content string) (HistorySnapshot, error) {
	if strings.TrimSpace(filePath) == "" {
		return HistorySnapshot{}, fmt.Errorf("empty file path")
	}
	dir := fileHistoryDir(filePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return HistorySnapshot{}, err
	}

	sum := sha256.Sum256([]byte(content))
	hashHex := hex.EncodeToString(sum[:16])

	existing := ListSnapshots(filePath)
	if len(existing) > 0 && existing[0].SHA256 == hashHex {
		// Content unchanged since latest snapshot
		return existing[0], nil
	}

	now := time.Now()
	id := fmt.Sprintf("%d_%s", now.UnixMilli(), sanitizeAction(action))
	snap := HistorySnapshot{
		ID:        id,
		FilePath:  filePath,
		Action:    action,
		Timestamp: now,
		Lines:     strings.Count(content, "\n") + 1,
		Bytes:     len(content),
		SHA256:    hashHex,
	}

	snapPath := filepath.Join(dir, id+".snap")
	if err := os.WriteFile(snapPath, []byte(content), 0o600); err != nil {
		return HistorySnapshot{}, err
	}

	// Prepend newest snapshot and trim to max 30 entries
	updated := append([]HistorySnapshot{snap}, existing...)
	if len(updated) > 30 {
		for _, old := range updated[30:] {
			_ = os.Remove(filepath.Join(dir, old.ID+".snap"))
		}
		updated = updated[:30]
	}

	idxBytes, err := json.MarshalIndent(updated, "", "  ")
	if err == nil {
		_ = os.WriteFile(filepath.Join(dir, "index.json"), idxBytes, 0o600)
	}
	return snap, nil
}

// ListSnapshots returns all recorded Local History snapshots for filePath ordered newest-first.
func ListSnapshots(filePath string) []HistorySnapshot {
	if strings.TrimSpace(filePath) == "" {
		return nil
	}
	dir := fileHistoryDir(filePath)
	data, err := os.ReadFile(filepath.Join(dir, "index.json"))
	if err != nil {
		return nil
	}
	var list []HistorySnapshot
	if err := json.Unmarshal(data, &list); err != nil {
		return nil
	}
	sort.SliceStable(list, func(i, j int) bool {
		return list[i].Timestamp.After(list[j].Timestamp)
	})
	return list
}

// LoadSnapshotContent reads the exact historical content of a snapshot from disk.
func LoadSnapshotContent(filePath, snapID string) (string, error) {
	dir := fileHistoryDir(filePath)
	raw, err := os.ReadFile(filepath.Join(dir, snapID+".snap"))
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// How long the history of a file that is gone is kept: a month, and a day if it was a temporary
// file, which nobody comes back for.
const (
	keepGoneHistory     = 30 * 24 * time.Hour
	keepGoneTempHistory = 24 * time.Hour
)

// PruneLocalHistory removes the history of files that no longer exist and were last saved long
// ago, and reports how many files' histories went. The history of a file that is still there is
// never touched, however old; nor is one that cannot be read, unless it is as old. Nor is that
// of a file that may come back: one of another branch, or of a volume that is not mounted.
func PruneLocalHistory(now time.Time) int {
	root := localHistoryRootDir()
	buckets, err := os.ReadDir(root)
	if err != nil {
		return 0
	}
	temp := filepath.Clean(os.TempDir()) + string(filepath.Separator)
	removed := 0
	for _, b := range buckets {
		if !b.IsDir() || !isHexHash(b.Name()) {
			continue
		}
		dir := filepath.Join(root, b.Name())
		info, err := b.Info()
		if err != nil {
			continue
		}
		last, keep, file := info.ModTime(), keepGoneHistory, ""
		var list []HistorySnapshot
		if data, err := os.ReadFile(filepath.Join(dir, "index.json")); err == nil && json.Unmarshal(data, &list) == nil && len(list) > 0 {
			file = list[0].FilePath
			if _, err := os.Lstat(file); err == nil || !errors.Is(err, os.ErrNotExist) {
				continue // the file is there, or it cannot be told
			}
			if strings.HasPrefix(filepath.Clean(file), temp) {
				keep = keepGoneTempHistory
			}
			for _, snap := range list {
				if snap.Timestamp.After(last) {
					last = snap.Timestamp
				}
			}
		}
		if now.Sub(last) <= keep || file != "" && mayComeBack(file) {
			continue
		}
		if os.RemoveAll(dir) == nil {
			removed++
		}
	}
	return removed
}

// mayComeBack reports whether a file that is not there may be there again without anybody
// writing it anew: it is in a branch of its repository that is not checked out, or on a volume
// that is not mounted. The history of such a file is kept.
func mayComeBack(file string) bool {
	// The nearest directory above the file that is there.
	dir := filepath.Dir(filepath.Clean(file))
	for {
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
	// Where volumes are mounted, a directory that is missing is a volume that is not plugged in.
	switch parent := filepath.Dir(dir); {
	case dir == "/mnt", dir == "/media", dir == "/Volumes", dir == "/run/media", parent == "/media", parent == "/run/media":
		return true
	}
	root, _, ok := findGitRoot(dir)
	gitBin := platform.ResolveTool("git")
	if !ok || gitBin == "" {
		return false
	}
	rel, err := filepath.Rel(root, file)
	if err != nil || strings.HasPrefix(rel, "..") {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	run := func(stdin string, args ...string) string {
		cmd := exec.CommandContext(ctx, gitBin, args...)
		cmd.Dir = root
		cmd.Env = os.Environ()
		cmd.Stdin = strings.NewReader(stdin)
		platform.ConfigureProcessGroup(cmd)
		out, _ := cmd.Output()
		return string(out)
	}
	// The file at the tip of each branch, and in each stash: one question for all of them.
	var asked strings.Builder
	for ref := range strings.SplitSeq(run("", "for-each-ref", "--format=%(refname)", "refs/heads", "refs/remotes", "refs/stash"), "\n") {
		if ref = strings.TrimSpace(ref); ref != "" {
			asked.WriteString(ref + ":" + filepath.ToSlash(rel) + "\n")
		}
	}
	if asked.Len() == 0 {
		return false
	}
	for line := range strings.SplitSeq(run(asked.String(), "cat-file", "--batch-check"), "\n") {
		if f := strings.Fields(line); len(f) == 3 && f[1] == "blob" {
			return true
		}
	}
	return false
}

func sanitizeAction(a string) string {
	var out strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(a)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			out.WriteRune(r)
		} else {
			out.WriteByte('-')
		}
	}
	if out.Len() == 0 {
		return "edit"
	}
	return out.String()
}

// --- Pure Go Line-Diff Engine (for Local History Diff & Live Git Gutter) ---

// DiffLine represents a single line in a comparison between two versions of a file.
type DiffLine struct {
	Kind    byte // ' ' context, '+' added in new, '-' removed from old
	OldLine int
	NewLine int
	Text    string
}

// ComputeLineDiff computes an exact LCS line diff between oldText and newText.
func ComputeLineDiff(oldText, newText string) []DiffLine {
	oldLines := splitLinesPreserve(oldText)
	newLines := splitLinesPreserve(newText)

	// Trim matching prefix & suffix first for speed on large files
	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	oldEnd := len(oldLines)
	newEnd := len(newLines)
	for oldEnd > prefix && newEnd > prefix && oldLines[oldEnd-1] == newLines[newEnd-1] {
		oldEnd--
		newEnd--
	}

	var out []DiffLine
	for i := 0; i < prefix; i++ {
		out = append(out, DiffLine{Kind: ' ', OldLine: i + 1, NewLine: i + 1, Text: oldLines[i]})
	}

	midOld := oldLines[prefix:oldEnd]
	midNew := newLines[prefix:newEnd]
	m, n := len(midOld), len(midNew)

	if m*n <= 250000 {
		dp := make([][]int, m+1)
		for i := range dp {
			dp[i] = make([]int, n+1)
		}
		for i := m - 1; i >= 0; i-- {
			for j := n - 1; j >= 0; j-- {
				if midOld[i] == midNew[j] {
					dp[i][j] = 1 + dp[i+1][j+1]
				} else if dp[i+1][j] >= dp[i][j+1] {
					dp[i][j] = dp[i+1][j]
				} else {
					dp[i][j] = dp[i][j+1]
				}
			}
		}
		i, j := 0, 0
		for i < m || j < n {
			if i < m && j < n && midOld[i] == midNew[j] {
				out = append(out, DiffLine{Kind: ' ', OldLine: prefix + i + 1, NewLine: prefix + j + 1, Text: midOld[i]})
				i++
				j++
			} else if j < n && (i == m || dp[i][j+1] >= dp[i+1][j]) {
				out = append(out, DiffLine{Kind: '+', OldLine: 0, NewLine: prefix + j + 1, Text: midNew[j]})
				j++
			} else {
				out = append(out, DiffLine{Kind: '-', OldLine: prefix + i + 1, NewLine: 0, Text: midOld[i]})
				i++
			}
		}
	} else {
		for i, l := range midOld {
			out = append(out, DiffLine{Kind: '-', OldLine: prefix + i + 1, Text: l})
		}
		for j, l := range midNew {
			out = append(out, DiffLine{Kind: '+', NewLine: prefix + j + 1, Text: l})
		}
	}

	for k := 0; k < len(oldLines)-oldEnd; k++ {
		out = append(out, DiffLine{
			Kind:    ' ',
			OldLine: oldEnd + k + 1,
			NewLine: newEnd + k + 1,
			Text:    oldLines[oldEnd+k],
		})
	}
	return out
}

// ComputeCompactDiffLines formats changed hunks (plus 1 line of surrounding context) for modal preview.
func ComputeCompactDiffLines(oldText, newText string) []DiffLine {
	all := ComputeLineDiff(oldText, newText)
	keep := make([]bool, len(all))
	hasChange := false
	for i, d := range all {
		if d.Kind != ' ' {
			hasChange = true
			for k := i - 1; k <= i+1; k++ {
				if k >= 0 && k < len(all) {
					keep[k] = true
				}
			}
		}
	}
	if !hasChange {
		return nil
	}
	var out []DiffLine
	for i, d := range all {
		if keep[i] {
			out = append(out, d)
		}
	}
	return out
}

// ComputeLineSigns converts a comparison between baseText and liveText into 1-indexed editor GutterSigns.
func ComputeLineSigns(baseText, liveText string) map[int]GutterSign {
	diff := ComputeLineDiff(baseText, liveText)
	signs := make(map[int]GutterSign)
	pendingRemove := false
	lastNewLine := 1

	for _, d := range diff {
		switch d.Kind {
		case ' ':
			if pendingRemove {
				if signs[lastNewLine] == SignNone {
					signs[lastNewLine] = SignDeleted
				}
				pendingRemove = false
			}
			lastNewLine = d.NewLine
		case '-':
			pendingRemove = true
		case '+':
			if pendingRemove {
				signs[d.NewLine] = SignModified
				pendingRemove = false
			} else {
				signs[d.NewLine] = SignAdded
			}
			lastNewLine = d.NewLine
		}
	}
	if pendingRemove && signs[lastNewLine] == SignNone {
		signs[lastNewLine] = SignDeleted
	}
	return signs
}

func splitLinesPreserve(s string) []string {
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}
