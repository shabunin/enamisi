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
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shabunin/enamisi/internal/config"
	"github.com/shabunin/enamisi/internal/fs"
	"github.com/shabunin/enamisi/internal/platform"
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

// GitLineSignsForLines is GitLineSignsForBuffer for a text that is held as lines, as an editor
// holds it: lines are the text split at "\n". It is asked at each key, and does there only what
// the changed lines need: the lines are not joined into one text, the committed text is split
// once, and only the lines between the first and the last that differ are compared one with
// another.
func GitLineSignsForLines(projectRoot, filePath string, lines []string) map[int]GutterSign {
	headContent, inRepo, ok := gitHeadFileContent(projectRoot, filePath)
	if !inRepo || !ok {
		return nil
	}
	return lineSigns(headLines(filePath, headContent), lines)
}

// headLines splits the committed text of a file into lines, once for a text.
func headLines(filePath, content string) []string {
	headLinesMu.Lock()
	defer headLinesMu.Unlock()
	if e, ok := headLinesOf[filePath]; ok && e.of == content {
		return e.lines
	}
	if len(headLinesOf) >= 64 {
		clear(headLinesOf)
	}
	lines := splitLinesPreserve(strings.ReplaceAll(content, "\r\n", "\n"))
	headLinesOf[filePath] = headLinesEntry{of: content, lines: lines}
	return lines
}

type headLinesEntry struct {
	of    string
	lines []string
}

var (
	headLinesMu sync.Mutex
	headLinesOf = map[string]headLinesEntry{}
)

// lineSigns marks the lines of a text that differ from base. The text is given as an editor
// holds it, and read as ComputeLineSigns reads the same lines joined with "\n": a "\r" before a
// line break is not part of the line, and an empty last line is the end of the text.
func lineSigns(base, lines []string) map[int]GutterSign {
	live := func(i int) string {
		if l := lines[i]; i < len(lines)-1 && strings.HasSuffix(l, "\r") {
			return l[:len(l)-1]
		}
		return lines[i]
	}
	n := len(lines)
	if n > 0 && lines[n-1] == "" {
		n--
	}
	if n == 1 && live(0) == "" {
		n = 0
	}
	prefix := 0
	for prefix < len(base) && prefix < n && base[prefix] == live(prefix) {
		prefix++
	}
	oldEnd, newEnd := len(base), n
	for oldEnd > prefix && newEnd > prefix && base[oldEnd-1] == live(newEnd-1) {
		oldEnd--
		newEnd--
	}
	signs := make(map[int]GutterSign)
	if oldEnd == prefix && newEnd == prefix {
		return signs
	}
	midNew := make([]string, 0, newEnd-prefix)
	for i := prefix; i < newEnd; i++ {
		midNew = append(midNew, live(i))
	}
	// The lines before are the same in both, and so are those after: the first of those ends a
	// run of removed lines as the end of the text does.
	return signsOf(signs, diffMiddle(nil, base[prefix:oldEnd], midNew, prefix), max(prefix, 1))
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
		repoRoot = asGiven(dir, strings.TrimSpace(string(topOut)))
	}

	rel, err := filepath.Rel(repoRoot, filePath)
	if err != nil || !filepath.IsLocal(rel) {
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

// --- Persistent Local History Store ---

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
	if env := strings.TrimSpace(os.Getenv("ENAMISI_HISTORY_DIR")); env != "" {
		return env
	}
	if cfgEnv := strings.TrimSpace(os.Getenv("ENAMISI_CONFIG")); cfgEnv != "" {
		return filepath.Join(filepath.Dir(cfgEnv), "local-history")
	}
	return filepath.Join(config.CacheDir(), "local-history")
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
	baseID := fmt.Sprintf("%d_%s", now.UnixNano(), sanitizeAction(action))
	id := baseID
	for suffix := 1; slices.ContainsFunc(existing, func(s HistorySnapshot) bool { return s.ID == id }); suffix++ {
		id = fmt.Sprintf("%s_%d", baseID, suffix)
	}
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
	temp := os.TempDir()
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
			if _, ok := fs.Inside(temp, file); ok {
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
			return true // the drive itself is not there, or the server of a share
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
	if err != nil || !filepath.IsLocal(rel) {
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

// diffEdits is how many lines may differ between two texts for them to be compared line by
// line. With more, all of the old lines count as removed and all of the new ones as added.
const diffEdits = 1000

// diffMiddle adds to out the comparison of the lines that two texts do not share at their start
// and their end: prefix is how many they share at the start. Of a run of lines that differ, the
// removed ones come before the added ones.
//
// It finds the fewest lines to remove and to add (Myers, "An O(ND) Difference Algorithm"), in a
// time that grows with the number of lines and with the square of how many differ, not with the
// product of the two lengths: two changes far apart in a long file cost little.
func diffMiddle(out []DiffLine, midOld, midNew []string, prefix int) []DiffLine {
	n, m := len(midOld), len(midNew)
	limit := min(n+m, diffEdits)
	// far[at+k] is how far into the old lines the best path on diagonal k has come, where k is
	// lines removed less lines added. reached[d] is far before round d, from -d-1 to d+1.
	at := limit + 1
	far := make([]int32, 2*limit+3)
	var reached [][]int32
	found := false
search:
	for d := 0; d <= limit; d++ {
		reached = append(reached, slices.Clone(far[at-d-1:at+d+2]))
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || k != d && far[at+k-1] < far[at+k+1] {
				x = int(far[at+k+1]) // a line added
			} else {
				x = int(far[at+k-1]) + 1 // a line removed
			}
			for y := x - k; x < n && y < m && midOld[x] == midNew[y]; y++ {
				x++
			}
			if far[at+k] = int32(x); x >= n && x-k >= m {
				found = true
				break search
			}
		}
	}
	if !found {
		for i, l := range midOld {
			out = append(out, DiffLine{Kind: '-', OldLine: prefix + i + 1, Text: l})
		}
		for j, l := range midNew {
			out = append(out, DiffLine{Kind: '+', NewLine: prefix + j + 1, Text: l})
		}
		return out
	}
	// Back from the end, round by round, which gives the lines last first.
	start := len(out)
	x, y := n, m
	for d := len(reached) - 1; d >= 0; d-- {
		was := reached[d] // was[k+d+1] is of diagonal k
		k := x - y
		from := k - 1
		if k == -d || k != d && was[k-1+d+1] < was[k+1+d+1] {
			from = k + 1
		}
		fromX := int(was[from+d+1])
		fromY := fromX - from
		for x > fromX && y > fromY {
			x, y = x-1, y-1
			out = append(out, DiffLine{Kind: ' ', OldLine: prefix + x + 1, NewLine: prefix + y + 1, Text: midOld[x]})
		}
		if d == 0 {
			break
		}
		if x == fromX {
			y--
			out = append(out, DiffLine{Kind: '+', NewLine: prefix + y + 1, Text: midNew[y]})
		} else {
			x--
			out = append(out, DiffLine{Kind: '-', OldLine: prefix + x + 1, Text: midOld[x]})
		}
	}
	slices.Reverse(out[start:])
	// Removed lines before added ones, in each run of lines that differ.
	for i := start; i < len(out); {
		if out[i].Kind == ' ' {
			i++
			continue
		}
		end := i
		for end < len(out) && out[end].Kind != ' ' {
			end++
		}
		slices.SortStableFunc(out[i:end], func(a, b DiffLine) int { return int(b.Kind) - int(a.Kind) }) // '-' is after '+' in ASCII
		i = end
	}
	return out
}

// ComputeLineDiff compares oldText and newText line by line, with the fewest lines removed and
// added.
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

	out = diffMiddle(out, oldLines[prefix:oldEnd], newLines[prefix:newEnd], prefix)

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
	return signsOf(make(map[int]GutterSign), ComputeLineDiff(baseText, liveText), 1)
}

// signsOf adds to signs what a comparison says of the lines of the new text. lastNewLine is the
// line before the comparison, or 1 if it starts with the text.
func signsOf(signs map[int]GutterSign, diff []DiffLine, lastNewLine int) map[int]GutterSign {
	removed := 0 // lines removed since the last line that is the same in both
	for _, d := range diff {
		switch d.Kind {
		case ' ':
			if removed > 0 && signs[lastNewLine] == SignNone {
				signs[lastNewLine] = SignDeleted
			}
			removed = 0
			lastNewLine = d.NewLine
		case '-':
			removed++
		case '+':
			// A line in the place of a removed one is a changed line; those beyond are new.
			if removed > 0 {
				signs[d.NewLine] = SignModified
				removed--
			} else {
				signs[d.NewLine] = SignAdded
			}
			lastNewLine = d.NewLine
		}
	}
	if removed > 0 && signs[lastNewLine] == SignNone {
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

// asGiven returns the root of a repository by the name that a folder in it has here: git tells where it
// really is, which is another name if a link is on the way to it.
func asGiven(dir, root string) string {
	if rel, err := filepath.Rel(root, dir); err == nil && filepath.IsLocal(rel) {
		return root
	}
	want, err := os.Stat(root)
	if err != nil {
		return root
	}
	for d := filepath.Clean(dir); ; d = filepath.Dir(d) {
		if st, err := os.Stat(d); err == nil && os.SameFile(st, want) {
			return d
		}
		if d == filepath.Dir(d) {
			return root
		}
	}
}
