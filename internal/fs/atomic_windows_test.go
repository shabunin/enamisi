package fs

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fileAbout is what a disk knows of a file: where it is kept, when it was made, and its attributes.
func fileAbout(t *testing.T, p string) syscall.ByHandleFileInformation {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var about syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &about); err != nil {
		t.Fatal(err)
	}
	return about
}

func permissions(t *testing.T, p string) string {
	t.Helper()
	out, err := exec.Command("icacls", p).CombinedOutput()
	if err != nil {
		t.Skipf("%v\n%s", err, out)
	}
	return string(out)
}

// save writes a file, and reports whether it was written in place rather than replaced.
func save(t *testing.T, p, text string) (inPlace bool) {
	t.Helper()
	before := fileAbout(t, p)
	if err := NewOSFS().WriteFile(p, text); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != text {
		t.Fatalf("%v: it holds %q, want %q", err, b, text)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(p), ".enamisi-*")); len(left) != 0 {
		t.Errorf("temporary files left behind: %v", left)
	}
	after := fileAbout(t, p)
	return before.FileIndexLow == after.FileIndexLow && before.FileIndexHigh == after.FileIndexHigh
}

func madeFile(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "a.txt")
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// What a file has besides its contents is there after it was saved.
func TestWriteFileKeepsWhatWindowsKnows(t *testing.T) {
	p := madeFile(t, "old")
	if save(t, p, "new") {
		t.Error("a file like any other was written in place, which a crash would leave half written")
	}

	name, _ := syscall.UTF16PtrFromString(p)
	h, err := syscall.CreateFile(name, syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	made := syscall.NsecToFiletime(time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC).UnixNano())
	if err := syscall.SetFileTime(h, &made, nil, nil); err != nil {
		t.Fatal(err)
	}
	syscall.CloseHandle(h)
	if err := syscall.SetFileAttributes(name, syscall.FILE_ATTRIBUTE_HIDDEN|attributeNotIndexed); err != nil {
		t.Fatal(err)
	}
	inPlace := save(t, p, "hidden")
	about := fileAbout(t, p)
	if inPlace || about.CreationTime != made || about.FileAttributes&attributesToGive != syscall.FILE_ATTRIBUTE_HIDDEN|attributeNotIndexed {
		t.Errorf("in place %v; made %v, attributes %#x", inPlace, time.Unix(0, about.CreationTime.Nanoseconds()).UTC(), about.FileAttributes)
	}
	if age := time.Since(time.Unix(0, about.LastWriteTime.Nanoseconds())); age > time.Minute {
		t.Errorf("it was written %v ago", age)
	}

	// Where it was downloaded from.
	p = madeFile(t, "old")
	if err := os.WriteFile(p+":Zone.Identifier", []byte("[ZoneTransfer]"), 0o644); err != nil {
		t.Skip("a disk without streams")
	}
	save(t, p, "downloaded")
	if b, err := os.ReadFile(p + ":Zone.Identifier"); err != nil || string(b) != "[ZoneTransfer]" {
		t.Errorf("%v: the other stream holds %q", err, b)
	}

	// Who may do what with it.
	p = madeFile(t, "old")
	if out, err := exec.Command("icacls", p, "/inheritance:d", "/grant", "*S-1-1-0:(R)").CombinedOutput(); err != nil {
		t.Skipf("%v\n%s", err, out)
	}
	before := permissions(t, p)
	save(t, p, "for everyone")
	if after := permissions(t, p); after != before || strings.Contains(after, "(I)") {
		t.Errorf("the permissions were\n%sand are\n%s", before, after)
	}
}

// Other programs have files open: that keeps nobody from saving, if they let others write.
func TestWriteFileThatIsOpenElsewhere(t *testing.T) {
	p := madeFile(t, "old")
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	save(t, p, "new")
	f.Close()

	name, _ := syscall.UTF16PtrFromString(p)
	alone := func() syscall.Handle {
		h, err := syscall.CreateFile(name, syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	h := alone()
	if err := NewOSFS().WriteFile(p, "newer"); !errors.Is(err, errSharingViolation) {
		t.Errorf("nobody may open it, and the error is %v", err)
	}
	time.AfterFunc(50*time.Millisecond, func() { syscall.CloseHandle(h) })
	if err := NewOSFS().WriteFile(p, "newest"); err != nil {
		t.Errorf("the other program was done, and %v", err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "newest" {
		t.Errorf("%v: it holds %q", err, b)
	}
}

// A file that another program has mapped cannot become shorter. It is not to be left with the new text
// and the end of the old one.
func TestWriteFileThatIsMapped(t *testing.T) {
	const text = "a text that is longer than the next one"
	p := madeFile(t, text)
	if err := os.Link(p, p+"2"); err != nil { // so that it is written in place
		t.Skip("hard links unavailable")
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	m, err := syscall.CreateFileMapping(syscall.Handle(f.Fd()), nil, syscall.PAGE_READONLY, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	view, err := syscall.MapViewOfFile(m, syscall.FILE_MAP_READ, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	err = NewOSFS().WriteFile(p, "short")
	if b, _ := os.ReadFile(p); err == nil || string(b) != text {
		t.Errorf("%v, and it holds %q", err, b)
	}
	if err := syscall.UnmapViewOfFile(view); err != nil {
		t.Fatal(err)
	}
	syscall.CloseHandle(m)
	if !save(t, p, "short") {
		t.Error("the other name of the file is now another file")
	}
}
