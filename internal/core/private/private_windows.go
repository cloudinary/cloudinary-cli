package private

import (
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// DirFlags are the flags of a folder's entries: inherited by the files (OBJECT_INHERIT_ACE) and
// folders (CONTAINER_INHERIT_ACE) created inside it. A file's entries have none.
const DirFlags = windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE

// ErrNoACLs is Restrict's error on a volume that keeps no access control lists (FAT, exFAT,
// some network shares): the file cannot be made private there.
var ErrNoACLs = errors.New("this volume keeps no access control lists, so the file cannot be made private")

// UserSID is the SID of the user running cld: the user of the process's token.
var UserSID = sync.OnceValues(func() (string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	return u.User.Sid.String(), nil
})

// sddl is the protected DACL in SDDL: full control ("FA") for the user, SYSTEM ("SY") and
// Administrators ("BA"), inherited inside a folder ("OICI"), and "P": nothing inherited from
// the parent folder, then or ever.
func sddl(dir bool) (string, error) {
	user, err := UserSID()
	if err != nil {
		return "", err
	}
	flags := ""
	if dir {
		flags = "OICI"
	}
	return fmt.Sprintf("D:P(A;%[1]s;FA;;;%[2]s)(A;%[1]s;FA;;;SY)(A;%[1]s;FA;;;BA)", flags, user), nil
}

// descriptor is the security descriptor of a private file or folder.
func descriptor(dir bool) (*windows.SECURITY_DESCRIPTOR, error) {
	s, err := sddl(dir)
	if err != nil {
		return nil, err
	}
	return windows.SecurityDescriptorFromString(s)
}

// attributes are the security attributes that create a file or folder with descriptor(dir).
func attributes(dir bool) (*windows.SecurityAttributes, error) {
	sd, err := descriptor(dir)
	if err != nil {
		return nil, err
	}
	return &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd}, nil
}

// longPath is p as the system calls below can reach it: a path of 248 characters or more gets
// the \\?\ prefix (absolute, as the prefix needs), as package os does for its own calls.
func longPath(p string) string {
	if len(p) < 248 || strings.HasPrefix(p, `\\?\`) {
		return p
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	if strings.HasPrefix(abs, `\\`) {
		return `\\?\UNC\` + abs[2:]
	}
	return `\\?\` + abs
}

// MkdirAll creates dir and any missing parents, each new folder with the protected DACL (its
// entries inherited inside it); existing folders are left as they are, as os.MkdirAll leaves
// them on Unix.
func MkdirAll(dir string) error {
	if dir == "" {
		return os.MkdirAll(dir, 0o700) // its error for an empty path
	}
	var missing []string
	for p := filepath.Clean(dir); ; {
		info, err := os.Stat(p)
		if err == nil {
			if !info.IsDir() {
				return &fs.PathError{Op: "mkdir", Path: p, Err: syscall.ENOTDIR}
			}
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		missing = append(missing, p)
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		p = parent
	}
	if len(missing) == 0 {
		return nil
	}
	sa, err := attributes(true)
	if err != nil {
		return &fs.PathError{Op: "mkdir", Path: dir, Err: err}
	}
	for i := len(missing) - 1; i >= 0; i-- {
		name, err := windows.UTF16PtrFromString(longPath(missing[i]))
		if err != nil {
			return &fs.PathError{Op: "mkdir", Path: missing[i], Err: err}
		}
		if err := windows.CreateDirectory(name, sa); err != nil {
			if info, serr := os.Stat(missing[i]); serr == nil && info.IsDir() {
				continue // made by another process meanwhile, as os.MkdirAll allows
			}
			return &fs.PathError{Op: "mkdir", Path: missing[i], Err: err}
		}
	}
	return nil
}

// create creates path with the protected DACL already in place (CreateFile with security
// attributes), so no byte is ever written to it under a broader one.
func create(path string, access, mode uint32) (*os.File, error) {
	sa, err := attributes(false)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	name, err := windows.UTF16PtrFromString(longPath(path))
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	h, err := windows.CreateFile(name, access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, sa, mode,
		windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(h), path), nil
}

// CreateTemp creates a new temporary file in dir with the protected DACL, named as
// os.CreateTemp names it: pattern with its last "*" replaced by a random decimal number.
//
// Callers rename it over the file it replaces, in the same folder. A rename on one NTFS volume
// moves the file's security descriptor with it and does not apply the new folder's inheritable
// entries (Microsoft, "How permissions are handled when you copy and move files and folders":
// an object moved within a volume keeps its permissions); and a protected DACL never takes
// inherited entries in any case. So the file in place has exactly the DACL set here.
func CreateTemp(dir, pattern string) (*os.File, error) {
	if dir == "" {
		dir = os.TempDir()
	}
	if strings.ContainsAny(pattern, `/\`) {
		return nil, &fs.PathError{Op: "createtemp", Path: pattern, Err: errors.New("pattern contains path separator")}
	}
	prefix, suffix := pattern, ""
	if i := strings.LastIndexByte(pattern, '*'); i >= 0 {
		prefix, suffix = pattern[:i], pattern[i+1:]
	}
	for range 10000 {
		name := filepath.Join(dir, prefix+strconv.FormatUint(uint64(rand.Uint32()), 10)+suffix)
		f, err := create(name, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.WRITE_DAC, windows.CREATE_NEW)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return f, err
	}
	return nil, &fs.PathError{Op: "createtemp", Path: filepath.Join(dir, prefix+"*"+suffix), Err: fs.ErrExist}
}

// CreateNew creates path for writing with the protected DACL, failing when it exists.
func CreateNew(path string) (*os.File, error) {
	return create(path, windows.GENERIC_WRITE|windows.WRITE_DAC, windows.CREATE_NEW)
}

// Restrict sets the protected DACL on f (one CreateTemp or CreateNew made already has it),
// through f's own handle (they open it with WRITE_DAC), so it is the file f has open whatever
// the name now names; and fails with ErrNoACLs when f's volume keeps no access control lists:
// there a secret cannot be kept from other users, and the write fails as a failed chmod fails
// it on Unix.
func Restrict(f *os.File) error {
	var flags uint32
	if err := windows.GetVolumeInformationByHandle(windows.Handle(f.Fd()), nil, 0, nil, nil, &flags, nil, 0); err != nil {
		return &fs.PathError{Op: "restrict", Path: f.Name(), Err: err}
	}
	if flags&windows.FILE_PERSISTENT_ACLS == 0 {
		return &fs.PathError{Op: "restrict", Path: f.Name(), Err: ErrNoACLs}
	}
	sd, err := descriptor(false)
	if err != nil {
		return &fs.PathError{Op: "restrict", Path: f.Name(), Err: err}
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return &fs.PathError{Op: "restrict", Path: f.Name(), Err: err}
	}
	err = windows.SetSecurityInfo(windows.Handle(f.Fd()), windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
	if err != nil {
		return &fs.PathError{Op: "restrict", Path: f.Name(), Err: err}
	}
	return nil
}

// ACL is path's DACL: whether it is protected, the SID of its owner and its entries in order. A
// NULL DACL, and a descriptor with no DACL at all, let everyone do anything: either is given as
// one entry allowing Everyone full control.
func ACL(path string) (protected bool, owner string, entries []Entry, err error) {
	sd, err := windows.GetNamedSecurityInfo(longPath(path), windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return false, "", nil, err
	}
	control, _, err := sd.Control()
	if err != nil {
		return false, "", nil, err
	}
	if o, _, err := sd.Owner(); err == nil && o != nil {
		owner = o.String()
	}
	protected = control&windows.SE_DACL_PROTECTED != 0
	everyone := []Entry{{SID: SIDEveryone, Type: aceAllowed, Mask: FileAllAccess}}
	dacl, _, err := sd.DACL()
	switch {
	case errors.Is(err, windows.ERROR_OBJECT_NOT_FOUND): // no DACL present (DACL() says so this way)
		return protected, owner, everyone, nil
	case err != nil:
		return false, "", nil, err
	case dacl == nil: // a NULL DACL
		return protected, owner, everyone, nil
	}
	for i := range uint32(dacl.AceCount) {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			return false, "", nil, err
		}
		e := Entry{Type: ace.Header.AceType, Flags: ace.Header.AceFlags, Mask: uint32(ace.Mask)}
		// An allowed, a denied and a conditional allowed entry start the same way: the SID
		// follows the mask (a condition, if any, follows the SID).
		if e.Type == aceAllowed || e.Type == aceDenied || e.Type == aceAllowedCallback {
			e.SID = (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()
		}
		entries = append(entries, e)
	}
	return protected, owner, entries, nil
}

// OtherReaders are the SIDs other than the user, SYSTEM, Administrators and OWNER RIGHTS that
// can read path, or give themselves the right to (otherReaders): Everyone, Users, Authenticated
// Users, an owner who is another user, or anyone else.
func OtherReaders(path string) ([]string, error) {
	user, err := UserSID()
	if err != nil {
		return nil, err
	}
	_, owner, entries, err := ACL(path)
	if err != nil {
		return nil, err
	}
	return otherReaders(user, owner, entries), nil
}

// AccountName is the account a SID names, as DOMAIN\name (BUILTIN\Users, say), or the SID
// itself when it names none this machine knows.
func AccountName(sid string) string {
	s, err := windows.StringToSid(sid)
	if err != nil {
		return sid
	}
	account, domain, _, err := s.LookupAccount("")
	switch {
	case err != nil || account == "":
		return sid
	case domain == "":
		return account
	}
	return domain + `\` + account
}
