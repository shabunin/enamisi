package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unsafe"

	"github.com/shabunin/enamisi/internal/platform"
)

var (
	advapi32                 = syscall.NewLazyDLL("advapi32.dll")
	procReadDescriptor       = advapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
	procGetNamedSecurityInfo = advapi32.NewProc("GetNamedSecurityInfoW")
	procGetAce               = advapi32.NewProc("GetAce")
)

const (
	sidSystem         = "S-1-5-18"
	sidAdministrators = "S-1-5-32-544"
	sidCreatorOwner   = "S-1-3-0" // stands for whoever makes something in a folder
	sidOwnerRights    = "S-1-3-4" // stands for whoever something belongs to
	sidHighLevel      = "S-1-16-12288"
	sidSystemLevel    = "S-1-16-16384"

	errConnectionRefused = syscall.Errno(10061) // WSAECONNREFUSED
)

// self tells who runs this program, and whether it has the rights of an administrator. The programs of
// one user are not equal in that: the terminal that was started as an administrator has these rights,
// and the others have not.
func self() (user string, admin bool, err error) {
	token, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		return "", false, os.NewSyscallError("OpenProcessToken", err)
	}
	defer token.Close()
	who, err := token.GetTokenUser()
	if err != nil {
		return "", false, os.NewSyscallError("GetTokenInformation", err)
	}
	if user, err = who.User.Sid.String(); err != nil {
		return "", false, os.NewSyscallError("ConvertSidToStringSid", err)
	}
	var elevated, n uint32
	err = syscall.GetTokenInformation(token, syscall.TokenElevation, (*byte)(unsafe.Pointer(&elevated)), uint32(unsafe.Sizeof(elevated)), &n)
	return user, elevated != 0, os.NewSyscallError("GetTokenInformation", err)
}

// userNumber tells the user from the others on this system, and an administrator from the same user
// without these rights.
func userNumber() (string, error) {
	user, admin, err := self()
	number := user[strings.LastIndexByte(user, '-')+1:]
	if admin {
		number += "-admin"
	}
	return number, err
}

// makeAlone makes a folder that only the user may enter, and the system, if it is not there. One that is
// made with the rights of an administrator lets in no program without them.
func makeAlone(dir string) error {
	if _, err := os.Lstat(dir); err == nil {
		return nil
	}
	user, admin, err := self()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return err
	}
	rights := "D:P(A;OICI;FA;;;" + user + ")(A;OICI;FA;;;SY)" // and not what the folder above says
	if admin {
		rights += "S:(ML;OICI;NW;;;HI)"
	}
	text, err := syscall.UTF16PtrFromString(rights)
	if err != nil {
		return err
	}
	name, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	var descriptor uintptr
	if ok, _, err := procReadDescriptor.Call(uintptr(unsafe.Pointer(text)), 1, uintptr(unsafe.Pointer(&descriptor)), 0); ok == 0 {
		return os.NewSyscallError("ConvertStringSecurityDescriptorToSecurityDescriptor", err)
	}
	defer syscall.LocalFree(syscall.Handle(descriptor))
	security := syscall.SecurityAttributes{SecurityDescriptor: descriptor}
	security.Length = uint32(unsafe.Sizeof(security))
	if err := syscall.CreateDirectory(name, &security); err != nil && err != syscall.ERROR_ALREADY_EXISTS {
		return &os.PathError{Op: "mkdir", Path: dir, Err: err}
	}
	return nil
}

// ownedAlone tells what is wrong with the folder of the sockets, if another user could have made it or
// can enter it. The administrators can enter any folder.
func ownedAlone(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	user, admin, err := self()
	if err != nil {
		return err
	}
	name, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	const (
		aFile                  = 1
		ownerAccessAndItsLevel = 0x1 | 0x4 | 0x10
	)
	var owner *syscall.SID
	var access, level *accessList
	var descriptor syscall.Handle
	if code, _, _ := procGetNamedSecurityInfo.Call(uintptr(unsafe.Pointer(name)), aFile, ownerAccessAndItsLevel, uintptr(unsafe.Pointer(&owner)), 0,
		uintptr(unsafe.Pointer(&access)), uintptr(unsafe.Pointer(&level)), uintptr(unsafe.Pointer(&descriptor))); code != 0 {
		return &os.PathError{Op: "GetNamedSecurityInfo", Path: dir, Err: syscall.Errno(code)}
	}
	defer syscall.LocalFree(descriptor)

	mine := []string{user, sidSystem, sidAdministrators}
	alone := info.IsDir() && access != nil && slices.Contains(mine, sidText(owner)) // without a list everybody may enter
	for _, r := range access.rules() {
		switch r.kind {
		case ruleDenied:
		case ruleAllowed:
			alone = alone && slices.Contains(append(mine, sidCreatorOwner, sidOwnerRights), r.who)
		default:
			alone = false
		}
	}
	if !alone {
		return fmt.Errorf("%s is not a folder of yours alone", dir)
	}
	if admin && !slices.ContainsFunc(level.rules(), func(r accessRule) bool {
		return r.kind == ruleLevel && r.what&noWriteUp != 0 && (r.who == sidHighLevel || r.who == sidSystemLevel)
	}) {
		return fmt.Errorf("%s is open to programs without the rights of an administrator", dir)
	}
	return nil
}

// accessList is the head of an ACL: after it come the rules.
type accessList struct {
	_           [2]byte
	size, count uint16
	_           uint16
}

type accessRule struct {
	kind byte
	what uint32
	who  string
}

const (
	ruleAllowed = 0
	ruleDenied  = 1
	ruleLevel   = 0x11 // programs below a level may not do something, whoever runs them
	noWriteUp   = 1
)

func (l *accessList) rules() []accessRule {
	if l == nil {
		return nil
	}
	out := make([]accessRule, l.count)
	for i := range out {
		var r *struct {
			kind, flags byte
			size        uint16
			what        uint32
			who         syscall.SID // which is longer than that
		}
		if ok, _, _ := procGetAce.Call(uintptr(unsafe.Pointer(l)), uintptr(i), uintptr(unsafe.Pointer(&r))); ok == 0 {
			out[i].kind = 0xff
			continue
		}
		out[i].kind = r.kind
		if r.kind == ruleAllowed || r.kind == ruleDenied || r.kind == ruleLevel { // others hold something else there
			out[i].what, out[i].who = r.what, sidText(&r.who)
		}
	}
	return out
}

func sidText(sid *syscall.SID) string {
	text, _ := sid.String()
	return text
}

// refused tells whether nothing listens on a socket that was dialled.
func refused(err error) bool { return errors.Is(err, errConnectionRefused) }

// listenAlone makes a socket that only the user can write to: its folder sees to that.
func listenAlone(sock string) (net.Listener, error) { return net.Listen("unix", sock) }

// startAlone starts a program that goes on when the terminal is gone that this one has. It has a
// console of its own, without a window, and is in dir: a folder that a program is in cannot be removed.
func startAlone(out *os.File, dir string, argv ...string) (cmd *exec.Cmd, err error) {
	// Programs may be ended together with what has started them, as those of an ssh connection are: it
	// is to have no part in that, if it is allowed to.
	const breakAway = 0x01000000
	for _, flags := range []uint32{breakAway, 0} {
		cmd = exec.Command(argv[0], argv[1:]...)
		cmd.Stdout, cmd.Stderr, cmd.Dir = out, out, dir
		cmd.Env = append(os.Environ(), platform.ShellEnv+"="+platform.UserShell())
		platform.HideConsole(cmd)
		cmd.SysProcAttr.CreationFlags |= flags
		if err = cmd.Start(); !errors.Is(err, syscall.ERROR_ACCESS_DENIED) {
			break
		}
	}
	return cmd, err
}
