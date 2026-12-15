package vcs_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shabunin/enamisi/internal/vcs"
)

func TestLocalHistorySnapshotsAndLineDiff(t *testing.T) {
	t.Setenv("ENAMISI_HISTORY_DIR", filepath.Join(t.TempDir(), "history"))
	fp := "/workspace/demo.go"

	v1 := "package main\n\nfunc main() {\n\tprintln(1)\n}\n"
	v2 := "package main\n\nfunc main() {\n\tprintln(1)\n\tprintln(2)\n}\n"

	snap1, err := vcs.RecordSnapshot(fp, "initial", v1)
	if err != nil || snap1.ID == "" {
		t.Fatalf("RecordSnapshot v1 failed: %v", err)
	}
	// Duplicate content should deduplicate
	snapDup, err := vcs.RecordSnapshot(fp, "save", v1)
	if err != nil || snapDup.ID != snap1.ID {
		t.Fatalf("expected duplicate snapshot to deduplicate, got %q vs %q", snapDup.ID, snap1.ID)
	}

	snap2, err := vcs.RecordSnapshot(fp, "save", v2)
	if err != nil || snap2.ID == snap1.ID {
		t.Fatalf("expected distinct snapshot ID for v2")
	}

	list := vcs.ListSnapshots(fp)
	if len(list) != 2 {
		t.Fatalf("expected 2 snapshots, got %d", len(list))
	}

	loaded1, err := vcs.LoadSnapshotContent(fp, snap1.ID)
	if err != nil || loaded1 != v1 {
		t.Fatalf("LoadSnapshotContent mismatch: %q err=%v", loaded1, err)
	}

	signs := vcs.ComputeLineSigns(v1, v2)
	if signs[5] != vcs.SignAdded {
		t.Fatalf("expected line 5 to be SignAdded, got %v", signs)
	}
}

// setTempDir names the directory for temporary files.
func setTempDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil { // Windows takes no other one
		t.Fatal(err)
	}
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, dir)
	}
}

// The history of a file is of use while the file is there, and for a while after it is gone.
func TestLocalHistoryOfGoneFilesIsPruned(t *testing.T) {
	t.Setenv("ENAMISI_HISTORY_DIR", filepath.Join(t.TempDir(), "history"))
	work := t.TempDir() // stands for a project: not below the directory for temporary files
	setTempDir(t, filepath.Join(work, "tmp"))
	here := filepath.Join(work, "here.go")
	gone := filepath.Join(work, "gone.go")
	scratch := filepath.Join(work, "tmp", "scratch.go")
	if err := os.WriteFile(here, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, fp := range []string{here, gone, scratch} {
		if _, err := vcs.RecordSnapshot(fp, "save", "package p // "+fp); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	left := func() string {
		var out []string
		for _, fp := range []string{here, gone, scratch} {
			if len(vcs.ListSnapshots(fp)) > 0 {
				out = append(out, filepath.Base(fp))
			}
		}
		return strings.Join(out, " ")
	}
	if n := vcs.PruneLocalHistory(now.Add(time.Hour)); n != 0 || left() != "here.go gone.go scratch.go" {
		t.Errorf("an hour later %d went, left: %s", n, left())
	}
	if n := vcs.PruneLocalHistory(now.Add(48 * time.Hour)); n != 1 || left() != "here.go gone.go" {
		t.Errorf("two days later %d went, left: %s; want the temporary file's alone to go", n, left())
	}
	if n := vcs.PruneLocalHistory(now.Add(40 * 24 * time.Hour)); n != 1 || left() != "here.go" {
		t.Errorf("forty days later %d went, left: %s; want that of the file that is there to stay", n, left())
	}
}

// A file of a branch that is not checked out is not gone: its history stays, and that of a file
// which no branch has goes.
func TestLocalHistoryOfAFileOnAnotherBranchIsKept(t *testing.T) {
	if !vcs.GitAvailable() {
		t.Skip("git not installed")
	}
	t.Setenv("ENAMISI_HISTORY_DIR", filepath.Join(t.TempDir(), "history"))
	repo := t.TempDir()
	setTempDir(t, filepath.Join(repo, "tmp")) // the repository is not a temporary directory
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=CharmDev", "GIT_AUTHOR_EMAIL=dev@charm.sh",
			"GIT_COMMITTER_NAME=CharmDev", "GIT_COMMITTER_EMAIL=dev@charm.sh",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
	}
	write := func(name string) string {
		t.Helper()
		fp := filepath.Join(repo, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(fp, []byte("package p\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return fp
	}
	runGit("init")
	main := write("main.go")
	runGit("add", ".")
	runGit("commit", "-m", "first")
	trunk := vcs.GitStatus(repo).Branch
	runGit("checkout", "-b", "feature")
	onBranch := write("feature/new.go") // its directory too is only on the branch
	runGit("add", ".")
	runGit("commit", "-m", "on the branch")
	never := write("never.go") // no branch has it
	for _, fp := range []string{main, onBranch, never} {
		if _, err := vcs.RecordSnapshot(fp, "save", "package p // "+fp); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(never); err != nil {
		t.Fatal(err)
	}
	runGit("checkout", trunk)
	if _, err := os.Stat(onBranch); err == nil {
		t.Fatal("the file of the branch is still there, so this tests nothing")
	}
	n := vcs.PruneLocalHistory(time.Now().Add(40 * 24 * time.Hour))
	if n != 1 || len(vcs.ListSnapshots(main)) == 0 || len(vcs.ListSnapshots(onBranch)) == 0 || len(vcs.ListSnapshots(never)) != 0 {
		t.Errorf("%d went; left: main %d, on the branch %d, on no branch %d; want only the last to go",
			n, len(vcs.ListSnapshots(main)), len(vcs.ListSnapshots(onBranch)), len(vcs.ListSnapshots(never)))
	}
}

func TestRealGitGutterAndBlame(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=CharmDev",
			"GIT_AUTHOR_EMAIL=dev@charm.sh",
			"GIT_COMMITTER_NAME=CharmDev",
			"GIT_COMMITTER_EMAIL=dev@charm.sh",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
	}

	runGit("init")
	fp := filepath.Join(repo, "main.go")
	v1 := "package main\nfunc main() {\n\tprintln(1)\n}\n"
	_ = os.WriteFile(fp, []byte(v1), 0o644)
	runGit("add", "main.go")
	runGit("commit", "-m", "initial commit")

	blame := vcs.GitBlameFile(repo, fp)
	if len(blame) < 3 || blame[1].Author != "CharmDev" || blame[1].Summary != "initial commit" {
		t.Fatalf("unexpected git blame output: %+v", blame)
	}

	// Modify line 3 and add line 4 in live buffer
	v2 := "package main\nfunc main() {\n\tprintln(42)\n\tprintln(99)\n}\n"
	signs := vcs.GitLineSignsForBuffer(repo, fp, v2)
	if signs[3] != vcs.SignModified && signs[4] != vcs.SignAdded {
		t.Fatalf("expected live git gutter signs on lines 3/4, got %+v", signs)
	}
}

func TestRealGitWorkflowAndHunkStaging(t *testing.T) {
	if !vcs.GitAvailable() {
		t.Skip("git not installed")
	}
	repo := t.TempDir()
	// Init via our real GitInit helper
	if _, err := vcs.GitInit(repo); err != nil {
		t.Fatalf("GitInit failed: %v", err)
	}
	// Configure local repo user identity so GitCommit works in isolated temp env
	for _, cfg := range [][]string{
		{"config", "user.name", "CharmDev"},
		{"config", "user.email", "dev@charm.sh"},
	} {
		cmd := exec.Command("git", cfg...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", cfg, err, string(out))
		}
	}

	// 1. Untracked file -> status -> stage -> unstage (unborn HEAD) -> stage -> commit
	fp := filepath.Join(repo, "app.go")
	initial := "package main\n\nfunc a() int { return 1 }\n\n\n\n\n\n\n\n\nfunc b() int { return 2 }\n"
	if err := os.WriteFile(fp, []byte(initial), 0o644); err != nil {
		t.Fatal(err)
	}

	st := vcs.GitStatus(repo)
	if !st.InRepo || len(st.Files) != 1 || !st.Files[0].Untracked {
		t.Fatalf("expected 1 untracked file, got %+v", st)
	}
	if err := vcs.GitStageFile(repo, "app.go"); err != nil {
		t.Fatalf("GitStageFile failed: %v", err)
	}
	st = vcs.GitStatus(repo)
	if st.StagedCount() != 1 {
		t.Fatalf("expected 1 staged file, got %+v", st)
	}
	if err := vcs.GitUnstageFile(repo, "app.go"); err != nil {
		t.Fatalf("GitUnstageFile (unborn HEAD) failed: %v", err)
	}
	st = vcs.GitStatus(repo)
	if st.StagedCount() != 0 {
		t.Fatalf("expected 0 staged files after unstage, got %+v", st)
	}
	if err := vcs.GitStageAll(repo); err != nil {
		t.Fatalf("GitStageAll failed: %v", err)
	}
	if _, err := vcs.GitCommit(repo, "initial app", false); err != nil {
		t.Fatalf("GitCommit failed: %v", err)
	}

	// 2. Two separated hunks -> stage ONLY the first hunk via real `git apply --cached`
	modified := "package main\n\nfunc a() int { return 100 }\n\n\n\n\n\n\n\n\nfunc b() int { return 200 }\n"
	if err := os.WriteFile(fp, []byte(modified), 0o644); err != nil {
		t.Fatal(err)
	}
	st = vcs.GitStatus(repo)
	if len(st.Files) != 1 || !st.Files[0].Unstaged {
		t.Fatalf("expected 1 unstaged modified file, got %+v", st)
	}
	diffLines := vcs.GitDiffForFile(repo, st.Files[0], false)
	hunks := vcs.GitParseHunks(diffLines)
	if len(hunks) != 2 {
		t.Fatalf("expected 2 distinct hunks, got %d (%v)", len(hunks), diffLines)
	}
	if err := vcs.GitApplyHunk(repo, hunks[0], false); err != nil {
		t.Fatalf("GitApplyHunk stage failed: %v", err)
	}
	st = vcs.GitStatus(repo)
	if !st.Files[0].Staged || !st.Files[0].Unstaged {
		t.Fatalf("expected partially staged file (both Staged and Unstaged), got %+v", st.Files[0])
	}
	if _, err := vcs.GitCommit(repo, "update func a", false); err != nil {
		t.Fatalf("GitCommit hunk 1 failed: %v", err)
	}

	// 3. Stash remaining change (func b) -> list -> show -> pop
	if _, err := vcs.GitStashPush(repo, "wip func b"); err != nil {
		t.Fatalf("GitStashPush failed: %v", err)
	}
	stashes := vcs.GitStashList(repo)
	if len(stashes) != 1 {
		t.Fatalf("expected 1 stash, got %+v", stashes)
	}
	stashPatch := vcs.GitShowStash(repo, stashes[0].Ref)
	if len(stashPatch) == 0 {
		t.Fatalf("expected non-empty stash patch")
	}
	if _, err := vcs.GitStashAction(repo, "pop", stashes[0].Ref); err != nil {
		t.Fatalf("GitStashAction pop failed: %v", err)
	}
	// Discard restored change
	if err := vcs.GitDiscardFile(repo, "app.go", false); err != nil {
		t.Fatalf("GitDiscardFile failed: %v", err)
	}

	// 4. Branches + Log + ShowCommit
	origBranch := vcs.GitStatus(repo).Branch
	if _, err := vcs.GitCreateBranch(repo, "feature/git-ui"); err != nil {
		t.Fatalf("GitCreateBranch failed: %v", err)
	}
	branches := vcs.GitBranches(repo)
	if len(branches) < 2 {
		t.Fatalf("expected >= 2 branches, got %+v", branches)
	}
	if _, err := vcs.GitCheckoutBranch(repo, origBranch); err != nil {
		t.Fatalf("GitCheckoutBranch back failed: %v", err)
	}
	if _, err := vcs.GitDeleteBranch(repo, "feature/git-ui"); err != nil {
		t.Fatalf("GitDeleteBranch failed: %v", err)
	}

	logEntries := vcs.GitLog(repo, 10)
	if len(logEntries) != 2 || logEntries[0].Subject != "update func a" {
		t.Fatalf("unexpected GitLog: %+v", logEntries)
	}
	commitPatch := vcs.GitShowCommit(repo, logEntries[0].Hash)
	if len(commitPatch) < 4 {
		t.Fatalf("expected commit patch lines, got %v", commitPatch)
	}
}

func TestRapidSameActionSnapshotsKeepDistinctIDs(t *testing.T) {
	t.Setenv("ENAMISI_HISTORY_DIR", filepath.Join(t.TempDir(), "history"))
	tmp := t.TempDir()
	fp := filepath.Join(tmp, "rapid.go")
	seen := make(map[string]string)
	for i := range 10 {
		body := fmt.Sprintf("package main\nvar v = %d\n", i)
		snap, err := vcs.RecordSnapshot(fp, "Save", body)
		if err != nil {
			t.Fatalf("RecordSnapshot #%d: %v", i, err)
		}
		if prev, dup := seen[snap.ID]; dup {
			t.Fatalf("duplicate snapshot ID %q for %q and %q", snap.ID, prev, body)
		}
		seen[snap.ID] = body
	}
	for id, want := range seen {
		got, err := vcs.LoadSnapshotContent(fp, id)
		if err != nil || got != want {
			t.Errorf("snapshot %q: got %q (%v), want %q", id, got, err, want)
		}
	}
}

func TestGitRejectsFlagInjection(t *testing.T) {
	if !vcs.GitAvailable() {
		t.Skip("git not available")
	}
	repo := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init")
	run("config", "user.name", "Test")
	run("config", "user.email", "test@example.com")
	fp := filepath.Join(repo, "a.txt")
	_ = os.WriteFile(fp, []byte("v1\n"), 0o644)
	run("add", "a.txt")
	run("commit", "-m", "init")
	// Uncommitted change that `git checkout -f` would destroy.
	_ = os.WriteFile(fp, []byte("uncommitted\n"), 0o644)

	if _, err := vcs.GitCheckoutBranch(repo, "-f"); err == nil {
		t.Fatal("expected GitCheckoutBranch(-f) to be rejected")
	}
	if got, _ := os.ReadFile(fp); string(got) != "uncommitted\n" {
		t.Fatalf("uncommitted file was clobbered: %q", string(got))
	}
	if _, err := vcs.GitCreateBranch(repo, "--orphan"); err == nil {
		t.Fatal("expected GitCreateBranch(--orphan) to be rejected")
	}
	if _, err := vcs.GitDeleteBranch(repo, "-D"); err == nil {
		t.Fatal("expected GitDeleteBranch(-D) to be rejected")
	}
	if _, err := vcs.GitStashAction(repo, "apply", "--index"); err == nil {
		t.Fatal("expected GitStashAction with flag ref to be rejected")
	}
	outFile := filepath.Join(repo, "pwn.txt")
	_ = vcs.GitShowCommit(repo, "--output="+outFile)
	_ = vcs.GitShowStash(repo, "--output="+outFile)
	if _, err := os.Stat(outFile); err == nil {
		t.Fatal("flag injection in GitShowCommit/GitShowStash wrote to disk")
	}
}
