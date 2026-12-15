package vcs

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/shabunin/enamisi/internal/platform"
)

// GitFileStatus represents one changed, staged, or untracked file from `git status --porcelain=v2`.
type GitFileStatus struct {
	RelPath     string
	AbsPath     string
	OrigPath    string
	IndexStatus byte // 'M', 'A', 'D', 'R', 'C', '.', '?'
	WorkStatus  byte // 'M', 'D', '.', '?'
	Staged      bool
	Unstaged    bool
	Untracked   bool
	Conflict    bool
}

// GitRepoStatus holds the parsed working-tree & branch state of a real Git repository.
type GitRepoStatus struct {
	GitInstalled bool
	InRepo       bool
	RepoRoot     string
	Branch       string
	Upstream     string
	Ahead        int
	Behind       int
	Detached     bool
	Files        []GitFileStatus
}

// StagedCount returns the number of files with staged changes in the index.
func (s GitRepoStatus) StagedCount() int {
	n := 0
	for _, f := range s.Files {
		if f.Staged {
			n++
		}
	}
	return n
}

// UnstagedCount returns the number of files with unstaged or untracked working-tree changes.
func (s GitRepoStatus) UnstagedCount() int {
	n := 0
	for _, f := range s.Files {
		if f.Unstaged || f.Untracked {
			n++
		}
	}
	return n
}

// GitBranch represents one local Git branch returned by `git branch`.
type GitBranch struct {
	Name     string
	Current  bool
	Upstream string
	Hash     string
	Subject  string
}

// GitCommitEntry represents one real commit from `git log`.
type GitCommitEntry struct {
	Hash    string
	Author  string
	Date    string
	Refs    string
	Subject string
}

// GitStashEntry represents one real entry from `git stash list`.
type GitStashEntry struct {
	Ref     string // e.g. "stash@{0}"
	RelTime string
	Message string
}

// GitDiffHunk represents a single unified-diff hunk parsed from `git diff` that can be staged or unstaged independently.
type GitDiffHunk struct {
	Header    string   // e.g. "@@ -10,5 +10,7 @@ func main()"
	FileHead  []string // diff --git / --- / +++ header lines required by `git apply`
	Lines     []string // hunk header + body lines
	StartLine int      // line index inside full diff output
}

// gitWriteTimeout bounds operations that change the repository or use the network. It is generous
// because hooks and large transfers are slow, and an interrupted write can leave stale locks.
const gitWriteTimeout = 10 * time.Minute

func runGit(dir string, timeout time.Duration, stdin string, args ...string) (string, string, error) {
	gitBin := platform.ResolveTool("git")
	if gitBin == "" {
		return "", "git binary not found in PATH", fmt.Errorf("git not installed")
	}
	if timeout <= 0 {
		timeout = 6 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, gitBin, append([]string{"-c", "core.quotepath=off"}, args...)...)
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_LITERAL_PATHSPECS=1", "LC_ALL=C.UTF-8")
	if os.Getenv("GIT_SSH_COMMAND") == "" {
		// ssh would otherwise ask for a passphrase on the terminal the UI is drawn on.
		cmd.Env = append(cmd.Env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes")
	}
	platform.ConfigureProcessGroup(cmd)
	if timeout >= gitWriteTimeout {
		platform.StopGracefully(cmd) // let Git release its lock files
	}
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

// GitAvailable reports whether the real `git` executable is installed in PATH.
func GitAvailable() bool {
	return platform.ResolveTool("git") != ""
}

// GitIgnored returns the files and directories below dir that Git is told to ignore.
func GitIgnored(dir string) map[string]bool {
	out, _, err := runGit(dir, 10*time.Second, "", "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--directory")
	if err != nil {
		return nil // it is not a repository, for example
	}
	ignored := make(map[string]bool)
	for name := range strings.SplitSeq(out, "\x00") {
		if name != "" {
			ignored[filepath.Join(dir, filepath.FromSlash(name))] = true
		}
	}
	return ignored
}

// GitStatus queries real repository status (`git status --porcelain=v2 --branch`) for projectRoot.
func GitStatus(projectRoot string) GitRepoStatus {
	st := GitRepoStatus{GitInstalled: GitAvailable()}
	if !st.GitInstalled || projectRoot == "" {
		return st
	}
	topOut, _, err := runGit(projectRoot, 2*time.Second, "", "rev-parse", "--show-toplevel")
	if err != nil {
		return st
	}
	st.InRepo = true
	st.RepoRoot = asGiven(projectRoot, strings.TrimSpace(topOut))

	out, _, err := runGit(st.RepoRoot, 5*time.Second, "", "status", "--porcelain=v2", "--branch", "--untracked-files=all", "-z")
	if err != nil {
		return st
	}

	// -z keeps file names verbatim: no quoting of spaces, tabs, or non-ASCII characters.
	records := strings.Split(out, "\x00")
	oid := ""
	for i := 0; i < len(records); i++ {
		line := records[i]
		if line == "" {
			continue
		}
		switch {
		case strings.HasPrefix(line, "# branch.head "):
			head := strings.TrimSpace(strings.TrimPrefix(line, "# branch.head "))
			if head == "(detached)" {
				st.Detached = true
				st.Branch = "HEAD (detached)"
				if len(oid) >= 8 {
					st.Branch = "HEAD@" + oid[:8]
				}
			} else {
				st.Branch = head
			}
		case strings.HasPrefix(line, "# branch.oid "):
			oid = strings.TrimSpace(strings.TrimPrefix(line, "# branch.oid "))
		case strings.HasPrefix(line, "# branch.upstream "):
			st.Upstream = strings.TrimSpace(strings.TrimPrefix(line, "# branch.upstream "))
		case strings.HasPrefix(line, "# branch.ab "):
			ab := strings.Fields(strings.TrimPrefix(line, "# branch.ab "))
			if len(ab) >= 2 {
				st.Ahead, _ = strconv.Atoi(strings.TrimPrefix(ab[0], "+"))
				st.Behind, _ = strconv.Atoi(strings.TrimPrefix(ab[1], "-"))
			}
		case strings.HasPrefix(line, "1 "):
			// Ordinary changed entry: "1 <XY> <sub> <mH> <mI> <mW> <hH> <hI> <path>"
			parts := strings.SplitN(line, " ", 9)
			if len(parts) == 9 && len(parts[1]) == 2 {
				xy := parts[1]
				rel := parts[8]
				st.Files = append(st.Files, GitFileStatus{
					RelPath:     rel,
					AbsPath:     filepath.Join(st.RepoRoot, filepath.FromSlash(rel)),
					IndexStatus: xy[0],
					WorkStatus:  xy[1],
					Staged:      xy[0] != '.',
					Unstaged:    xy[1] != '.',
				})
			}
		case strings.HasPrefix(line, "2 "):
			// Renamed or copied entry: "2 <XY> ... <X><score> <path>\t<origPath>"
			parts := strings.SplitN(line, " ", 10)
			if len(parts) == 10 && len(parts[1]) == 2 {
				xy := parts[1]
				rel := parts[9]
				orig := ""
				if i+1 < len(records) { // the original path is a record of its own
					i++
					orig = records[i]
				}
				st.Files = append(st.Files, GitFileStatus{
					RelPath:     rel,
					AbsPath:     filepath.Join(st.RepoRoot, filepath.FromSlash(rel)),
					OrigPath:    orig,
					IndexStatus: xy[0],
					WorkStatus:  xy[1],
					Staged:      xy[0] != '.',
					Unstaged:    xy[1] != '.',
				})
			}
		case strings.HasPrefix(line, "u "):
			// Unmerged conflict entry
			parts := strings.SplitN(line, " ", 11)
			if len(parts) == 11 {
				rel := parts[10]
				st.Files = append(st.Files, GitFileStatus{
					RelPath:     rel,
					AbsPath:     filepath.Join(st.RepoRoot, filepath.FromSlash(rel)),
					IndexStatus: 'U',
					WorkStatus:  'U',
					Unstaged:    true,
					Conflict:    true,
				})
			}
		case strings.HasPrefix(line, "? "):
			rel := strings.TrimPrefix(line, "? ")
			st.Files = append(st.Files, GitFileStatus{
				RelPath:     rel,
				AbsPath:     filepath.Join(st.RepoRoot, filepath.FromSlash(rel)),
				IndexStatus: '?',
				WorkStatus:  '?',
				Untracked:   true,
			})
		}
	}
	return st
}

// GitInit initializes a brand new Git repository at dir.
func GitInit(dir string) (string, error) {
	out, errOut, err := runGit(dir, gitWriteTimeout, "", "init")
	if err != nil {
		return strings.TrimSpace(errOut + " " + out), err
	}
	InvalidateHeadCache(dir)
	return strings.TrimSpace(out), nil
}

// GitStageFile stages a single file (`git add -- <relPath>`).
func GitStageFile(repoRoot, relPath string) error {
	_, errOut, err := runGit(repoRoot, gitWriteTimeout, "", "add", "--", relPath)
	if err != nil {
		return fmt.Errorf("%s", strings.TrimSpace(errOut))
	}
	return nil
}

// GitStageAll stages all modified, deleted, and untracked files (`git add -A`).
func GitStageAll(repoRoot string) error {
	_, errOut, err := runGit(repoRoot, gitWriteTimeout, "", "add", "-A")
	if err != nil {
		return fmt.Errorf("%s", strings.TrimSpace(errOut))
	}
	return nil
}

// GitUnstageFile removes a file from the Git index without losing working-tree edits.
func GitUnstageFile(repoRoot, relPath string) error {
	// Check whether HEAD exists yet (unborn branch requires `git rm --cached`)
	if _, _, headErr := runGit(repoRoot, 2*time.Second, "", "rev-parse", "--verify", "HEAD"); headErr != nil {
		_, errOut, err := runGit(repoRoot, gitWriteTimeout, "", "rm", "--cached", "--", relPath)
		if err != nil {
			return fmt.Errorf("%s", strings.TrimSpace(errOut))
		}
		return nil
	}
	_, errOut, err := runGit(repoRoot, gitWriteTimeout, "", "reset", "HEAD", "--", relPath)
	if err != nil {
		return fmt.Errorf("%s", strings.TrimSpace(errOut))
	}
	return nil
}

// GitUnstageAll clears the entire staging index while keeping working-tree edits intact.
func GitUnstageAll(repoRoot string) error {
	if _, _, headErr := runGit(repoRoot, 2*time.Second, "", "rev-parse", "--verify", "HEAD"); headErr != nil {
		_, errOut, err := runGit(repoRoot, gitWriteTimeout, "", "rm", "-r", "--cached", ".")
		if err != nil {
			return fmt.Errorf("%s", strings.TrimSpace(errOut))
		}
		return nil
	}
	_, errOut, err := runGit(repoRoot, gitWriteTimeout, "", "reset", "HEAD")
	if err != nil {
		return fmt.Errorf("%s", strings.TrimSpace(errOut))
	}
	return nil
}

// GitDiscardFile discards unstaged edits (or deletes an untracked file).
func GitDiscardFile(repoRoot, relPath string, untracked bool) error {
	if untracked {
		return os.Remove(filepath.Join(repoRoot, filepath.FromSlash(relPath)))
	}
	_, errOut, err := runGit(repoRoot, gitWriteTimeout, "", "checkout", "--", relPath)
	if err != nil {
		return fmt.Errorf("%s", strings.TrimSpace(errOut))
	}
	return nil
}

// GitDiffForFile returns the real unified diff lines for a file (staged or unstaged, or full content for untracked).
func GitDiffForFile(repoRoot string, f GitFileStatus, stagedView bool) []string {
	if f.Untracked {
		data, err := os.ReadFile(f.AbsPath)
		if err != nil {
			return []string{"(unable to read untracked file: " + err.Error() + ")"}
		}
		rawLines := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
		out := []string{
			fmt.Sprintf("diff --git a/%s b/%s", f.RelPath, f.RelPath),
			"new file (untracked)",
			"--- /dev/null",
			"+++ b/" + f.RelPath,
			fmt.Sprintf("@@ -0,0 +1,%d @@", len(rawLines)),
		}
		for _, ln := range rawLines {
			out = append(out, "+"+ln)
		}
		return out
	}

	args := []string{"diff", "--no-color"}
	queriedCached := stagedView || (f.Staged && !f.Unstaged)
	if queriedCached {
		args = append(args, "--cached")
	}
	args = append(args, "--", f.RelPath)
	out, _, err := runGit(repoRoot, 4*time.Second, "", args...)
	if err != nil {
		return []string{"(git diff failed)"}
	}
	trimmed := strings.TrimRight(out, "\n")
	if trimmed == "" {
		// Fallback to the opposite side if requested side has no diff
		altArgs := []string{"diff", "--no-color"}
		if !queriedCached {
			altArgs = append(altArgs, "--cached")
		}
		altArgs = append(altArgs, "--", f.RelPath)
		out2, _, _ := runGit(repoRoot, 4*time.Second, "", altArgs...)
		trimmed = strings.TrimRight(out2, "\n")
	}
	if trimmed == "" {
		return []string{"(no diff lines)"}
	}
	return strings.Split(trimmed, "\n")
}

// GitParseHunks splits a unified diff into individual apply-able hunks.
func GitParseHunks(diffLines []string) []GitDiffHunk {
	var fileHead []string
	var hunks []GitDiffHunk
	var cur *GitDiffHunk

	for i, line := range diffLines {
		if strings.HasPrefix(line, "@@ ") {
			if cur != nil {
				hunks = append(hunks, *cur)
			}
			cur = &GitDiffHunk{
				Header:    line,
				FileHead:  append([]string(nil), fileHead...),
				Lines:     []string{line},
				StartLine: i,
			}
			continue
		}
		if cur == nil {
			fileHead = append(fileHead, line)
		} else {
			cur.Lines = append(cur.Lines, line)
		}
	}
	if cur != nil {
		hunks = append(hunks, *cur)
	}
	return hunks
}

// GitApplyHunk stages (reverse=false) or unstages (reverse=true) a single diff hunk in the Git index
// using real `git apply --cached --unidiff-zero`.
func GitApplyHunk(repoRoot string, hunk GitDiffHunk, reverse bool) error {
	var patch strings.Builder
	for _, h := range hunk.FileHead {
		patch.WriteString(h)
		patch.WriteByte('\n')
	}
	for _, l := range hunk.Lines {
		patch.WriteString(l)
		patch.WriteByte('\n')
	}
	args := []string{"apply", "--cached", "--recount", "--whitespace=nowarn"}
	if reverse {
		args = append(args, "-R")
	}
	_, errOut, err := runGit(repoRoot, gitWriteTimeout, patch.String(), args...)
	if err != nil {
		return fmt.Errorf("%s", strings.TrimSpace(errOut))
	}
	return nil
}

// GitCommit creates a real commit (or amends HEAD when amend=true) using `git commit`.
func GitCommit(repoRoot, message string, amend bool) (string, error) {
	msg := strings.TrimSpace(message)
	if msg == "" && !amend {
		return "", fmt.Errorf("commit message cannot be empty")
	}
	args := []string{"commit"}
	if amend {
		args = append(args, "--amend")
		if msg == "" {
			args = append(args, "--no-edit")
		} else {
			args = append(args, "-m", msg)
		}
	} else {
		args = append(args, "-m", msg)
	}
	out, errOut, err := runGit(repoRoot, gitWriteTimeout, "", args...)
	if err != nil {
		detail := strings.TrimSpace(errOut)
		if detail == "" {
			detail = strings.TrimSpace(out)
		}
		return detail, fmt.Errorf("%s", detail)
	}
	InvalidateHeadCache(repoRoot)
	firstLine := strings.Split(strings.TrimSpace(out), "\n")[0]
	return firstLine, nil
}

// GitBranches lists all local Git branches with current status, upstream, hash, and subject.
func GitBranches(repoRoot string) []GitBranch {
	out, _, err := runGit(repoRoot, 3*time.Second, "", "branch",
		"--format=%(HEAD)\x1f%(refname:short)\x1f%(upstream:short)\x1f%(objectname:short)\x1f%(subject)")
	if err != nil {
		return nil
	}
	var branches []GitBranch
	for _, ln := range strings.Split(strings.TrimRight(out, "\r\n"), "\n") {
		if ln == "" {
			continue
		}
		parts := strings.SplitN(ln, "\x1f", 5)
		if len(parts) < 2 {
			continue
		}
		b := GitBranch{
			Current: strings.TrimSpace(parts[0]) == "*",
			Name:    parts[1],
		}
		if len(parts) > 2 {
			b.Upstream = parts[2]
		}
		if len(parts) > 3 {
			b.Hash = parts[3]
		}
		if len(parts) > 4 {
			b.Subject = parts[4]
		}
		branches = append(branches, b)
	}
	return branches
}

func rejectLeadingDash(what, s string) error {
	if strings.HasPrefix(s, "-") {
		return fmt.Errorf("invalid %s %q: cannot start with '-'", what, s)
	}
	return nil
}

// GitCheckoutBranch switches to an existing branch (`git checkout <name>`).
func GitCheckoutBranch(repoRoot, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("branch name cannot be empty")
	}
	if err := rejectLeadingDash("branch", name); err != nil {
		return "", err
	}
	out, errOut, err := runGit(repoRoot, gitWriteTimeout, "", "checkout", name)
	if err != nil {
		return "", fmt.Errorf("%s", strings.TrimSpace(errOut+" "+out))
	}
	InvalidateHeadCache(repoRoot)
	return strings.TrimSpace(out + " " + errOut), nil
}

// GitCreateBranch creates and switches to a new branch (`git checkout -b <name>`).
func GitCreateBranch(repoRoot, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("branch name cannot be empty")
	}
	if err := rejectLeadingDash("branch", name); err != nil {
		return "", err
	}
	out, errOut, err := runGit(repoRoot, gitWriteTimeout, "", "checkout", "-b", name)
	if err != nil {
		return "", fmt.Errorf("%s", strings.TrimSpace(errOut+" "+out))
	}
	InvalidateHeadCache(repoRoot)
	return strings.TrimSpace(out + " " + errOut), nil
}

// GitDeleteBranch deletes a merged local branch (`git branch -d <name>`).
func GitDeleteBranch(repoRoot, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("branch name cannot be empty")
	}
	if err := rejectLeadingDash("branch", name); err != nil {
		return "", err
	}
	out, errOut, err := runGit(repoRoot, gitWriteTimeout, "", "branch", "-d", "--", name)
	if err != nil {
		return "", fmt.Errorf("%s", strings.TrimSpace(errOut+" "+out))
	}
	return strings.TrimSpace(out), nil
}

// GitLog returns the most recent real commits from `git log`.
func GitLog(repoRoot string, limit int) []GitCommitEntry {
	if limit <= 0 {
		limit = 40
	}
	out, _, err := runGit(repoRoot, 4*time.Second, "", "log",
		"-n", strconv.Itoa(limit),
		"--date=short",
		"--pretty=format:%h\x1f%an\x1f%ad\x1f%D\x1f%s")
	if err != nil || strings.TrimSpace(out) == "" {
		return nil
	}
	var entries []GitCommitEntry
	for _, ln := range strings.Split(strings.TrimRight(out, "\r\n"), "\n") {
		parts := strings.SplitN(ln, "\x1f", 5)
		if len(parts) < 5 {
			continue
		}
		entries = append(entries, GitCommitEntry{
			Hash:    parts[0],
			Author:  parts[1],
			Date:    parts[2],
			Refs:    parts[3],
			Subject: parts[4],
		})
	}
	return entries
}

// GitShowCommit returns the real commit metadata, diffstat, and patch for hash.
func GitShowCommit(repoRoot, hash string) []string {
	hash = strings.TrimSpace(hash)
	if hash == "" {
		return nil
	}
	if err := rejectLeadingDash("commit", hash); err != nil {
		return []string{"git show error: " + err.Error()}
	}
	out, errOut, err := runGit(repoRoot, 5*time.Second, "", "show", "--stat", "--patch", "--no-color", hash)
	if err != nil {
		return []string{"git show error: " + strings.TrimSpace(errOut)}
	}
	return strings.Split(strings.TrimRight(out, "\n"), "\n")
}

// GitStashList lists all real stashes (`git stash list`).
func GitStashList(repoRoot string) []GitStashEntry {
	out, _, err := runGit(repoRoot, 3*time.Second, "", "stash", "list", "--format=%gd\x1f%cr\x1f%gs")
	if err != nil || strings.TrimSpace(out) == "" {
		return nil
	}
	var list []GitStashEntry
	for _, ln := range strings.Split(strings.TrimRight(out, "\r\n"), "\n") {
		parts := strings.SplitN(ln, "\x1f", 3)
		if len(parts) < 3 {
			continue
		}
		list = append(list, GitStashEntry{
			Ref:     parts[0],
			RelTime: parts[1],
			Message: parts[2],
		})
	}
	return list
}

// GitStashPush saves uncommitted changes (including untracked files) to the Git stash.
func GitStashPush(repoRoot, msg string) (string, error) {
	args := []string{"stash", "push", "-u"}
	if strings.TrimSpace(msg) != "" {
		args = append(args, "-m", strings.TrimSpace(msg))
	}
	out, errOut, err := runGit(repoRoot, gitWriteTimeout, "", args...)
	if err != nil {
		return "", fmt.Errorf("%s", strings.TrimSpace(errOut+" "+out))
	}
	InvalidateHeadCache(repoRoot)
	return strings.TrimSpace(out), nil
}

// GitStashAction applies, pops, or drops a stash entry (`apply`, `pop`, `drop`).
func GitStashAction(repoRoot, action, ref string) (string, error) {
	switch action {
	case "apply", "pop", "drop":
	default:
		return "", fmt.Errorf("unsupported stash action %q", action)
	}
	ref = strings.TrimSpace(ref)
	if err := rejectLeadingDash("stash ref", ref); err != nil {
		return "", err
	}
	args := []string{"stash", action}
	if ref != "" {
		args = append(args, ref)
	}
	out, errOut, err := runGit(repoRoot, gitWriteTimeout, "", args...)
	if err != nil {
		return "", fmt.Errorf("%s", strings.TrimSpace(errOut+" "+out))
	}
	InvalidateHeadCache(repoRoot)
	return strings.TrimSpace(out + " " + errOut), nil
}

// GitShowStash returns the real diff patch for a stash entry (`git stash show -p`).
func GitShowStash(repoRoot, ref string) []string {
	ref = strings.TrimSpace(ref)
	if err := rejectLeadingDash("stash ref", ref); err != nil {
		return []string{"git stash show error: " + err.Error()}
	}
	args := []string{"stash", "show", "-p", "--include-untracked", "--no-color"}
	if ref != "" {
		args = append(args, ref)
	}
	out, errOut, err := runGit(repoRoot, 5*time.Second, "", args...)
	if err != nil {
		return []string{"git stash show error: " + strings.TrimSpace(errOut)}
	}
	trimmed := strings.TrimRight(out, "\n")
	if trimmed == "" {
		return []string{"(empty stash diff)"}
	}
	return strings.Split(trimmed, "\n")
}

// GitSync runs `git fetch`, `git pull`, or `git push` against the real configured remote.
func GitSync(repoRoot, op string) ([]string, string, error) {
	var args []string
	switch op {
	case "fetch":
		args = []string{"fetch", "--all", "--prune"}
	case "pull":
		args = []string{"pull", "--ff-only"}
	case "push":
		args = []string{"push"}
	default:
		return nil, "", fmt.Errorf("unknown git sync op: %s", op)
	}
	out, errOut, err := runGit(repoRoot, gitWriteTimeout, "", args...)
	combined := strings.TrimSpace(strings.TrimSpace(out) + "\n" + strings.TrimSpace(errOut))
	if combined == "" {
		combined = fmt.Sprintf("git %s completed cleanly ✓", op)
	}
	lines := strings.Split(combined, "\n")
	if err != nil {
		return lines, fmt.Sprintf("git %s failed: %s", op, lines[0]), err
	}
	InvalidateHeadCache(repoRoot)
	return lines, fmt.Sprintf("git %s ✓ (%s)", op, lines[0]), nil
}
