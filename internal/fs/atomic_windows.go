package fs

import (
	"bytes"
	"errors"
	"os"
	"syscall"
	"time"
	"unsafe"
)

var (
	kernel32                         = syscall.NewLazyDLL("kernel32.dll")
	procGetFileInformationByHandleEx = kernel32.NewProc("GetFileInformationByHandleEx")
	procSetFileInformationByHandle   = kernel32.NewProc("SetFileInformationByHandle")
	procGetKernelObjectSecurity      = syscall.NewLazyDLL("advapi32.dll").NewProc("GetKernelObjectSecurity")
)

const (
	fileBasicInfo  = 0
	fileStreamInfo = 7

	ownerGroupAndPermissions = 0x1 | 0x2 | 0x4

	errSharingViolation = syscall.Errno(32)
	errLockViolation    = syscall.Errno(33)

	attributeNotIndexed = 0x2000
	// attributesToGive are those that a file can simply be given.
	attributesToGive = syscall.FILE_ATTRIBUTE_HIDDEN | syscall.FILE_ATTRIBUTE_SYSTEM | attributeNotIndexed
	// attributesOfNoMatter are set by the system when a file is written, or say nothing.
	attributesOfNoMatter = syscall.FILE_ATTRIBUTE_ARCHIVE | syscall.FILE_ATTRIBUTE_NORMAL
)

// mustWriteInPlace reports whether replacing the file by rename would break hard links, or lose what
// is kept beside its contents, such as where it was downloaded from.
func mustWriteInPlace(f *os.File, _ os.FileInfo) bool {
	var about syscall.ByHandleFileInformation
	if syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &about) == nil && about.NumberOfLinks > 1 {
		return true
	}
	var streams [128]uint64 // each begins with how far the next one is
	ok, _, err := procGetFileInformationByHandleEx.Call(f.Fd(), fileStreamInfo, uintptr(unsafe.Pointer(&streams)), unsafe.Sizeof(streams))
	if ok == 0 {
		return err == syscall.ERROR_MORE_DATA
	}
	return uint32(streams[0]) != 0
}

// preserveIdentity gives tmp the attributes of the file and the time when it was made. It reports
// false if the file has another owner or other permissions than what the user makes beside it, or is
// kept in another way, such as compressed, so that the caller can write in place instead.
func preserveIdentity(tmp *os.File, p string, info os.FileInfo) bool {
	was, ok := info.Sys().(*syscall.Win32FileAttributeData)
	if !ok {
		return false
	}
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	if !bytes.Equal(security(f), security(tmp)) {
		return false
	}
	var made syscall.ByHandleFileInformation
	if syscall.GetFileInformationByHandle(syscall.Handle(tmp.Fd()), &made) != nil {
		return false
	}
	if (was.FileAttributes^made.FileAttributes)&^(attributesToGive|attributesOfNoMatter) != 0 {
		return false
	}
	give := struct {
		created, accessed, written, changed int64 // none is changed that is zero
		attributes                          uint32
	}{
		created:    int64(was.CreationTime.HighDateTime)<<32 | int64(was.CreationTime.LowDateTime),
		attributes: made.FileAttributes | was.FileAttributes&attributesToGive,
	}
	given, _, _ := procSetFileInformationByHandle.Call(tmp.Fd(), fileBasicInfo, uintptr(unsafe.Pointer(&give)), unsafe.Sizeof(give))
	return given != 0
}

// security tells who a file belongs to, and who may do what with it, as the system keeps it.
func security(f *os.File) []byte {
	buf := make([]byte, 1<<10)
	for {
		var need uint32
		ok, _, _ := procGetKernelObjectSecurity.Call(f.Fd(), ownerGroupAndPermissions, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), uintptr(unsafe.Pointer(&need)))
		if ok != 0 {
			return buf[:need]
		}
		if int(need) <= len(buf) {
			return nil // a disk that keeps none
		}
		buf = make([]byte, need)
	}
}

// replaceFile gives tmp the name of the file. A virus scanner, or whatever else reads the file just
// now, is in the way of that, but not for long.
func replaceFile(tmp, p string) error {
	for end := time.Now().Add(100 * time.Millisecond); ; time.Sleep(5 * time.Millisecond) {
		err := os.Rename(tmp, p)
		if err == nil || !canFallbackInPlace(err) || time.Now().After(end) {
			return err
		}
	}
}

// canFallbackInPlace reports whether an error means that the file cannot be replaced, while it may be
// that it can be written: the folder is not for us to make files in, or another program has the file
// open.
func canFallbackInPlace(err error) bool {
	return errors.Is(err, os.ErrPermission) || errors.Is(err, errSharingViolation)
}

// inUse reports whether an error means that another program has the file open, and lets nobody write.
func inUse(err error) bool {
	return errors.Is(err, errSharingViolation) || errors.Is(err, errLockViolation)
}

// shortenFirst says that a file may refuse to become shorter, which is to be known before anything is
// written: Windows does not let go of what another program has mapped into its memory.
const shortenFirst = true

func processUmask() os.FileMode { return 0 }
