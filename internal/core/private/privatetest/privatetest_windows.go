package privatetest

import (
	"fmt"
	"slices"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private"
)

// File checks that path is a file only its owner can read: its DACL is protected (nothing
// inherited) and allows full control to exactly the user, SYSTEM and Administrators, with no
// other entry.
func File(t testing.TB, path string) {
	t.Helper()
	check(t, path, 0)
}

// Dir checks that path is a folder only its owner can enter: as File, with each entry also
// inherited by what is created inside it.
func Dir(t testing.TB, path string) {
	t.Helper()
	check(t, path, private.DirFlags)
}

func check(t testing.TB, path string, flags uint8) {
	t.Helper()
	user, err := private.UserSID()
	if err != nil {
		t.Fatal(err)
	}
	protected, _, entries, err := private.ACL(path)
	if err != nil {
		t.Errorf("%s: %v", path, err)
		return
	}
	var got []string
	for _, e := range entries {
		got = append(got, fmt.Sprintf("type %d flags %#x mask %#x %s", e.Type, e.Flags, e.Mask, e.SID))
	}
	var want []string
	for _, sid := range []string{user, private.SIDSystem, private.SIDAdministrators} {
		want = append(want, fmt.Sprintf("type %d flags %#x mask %#x %s", 0, flags, private.FileAllAccess, sid))
	}
	slices.Sort(got)
	slices.Sort(want)
	if !protected || !slices.Equal(got, want) {
		t.Errorf("%s: DACL protected %v, entries %q; want protected, entries %q", path, protected, got, want)
	}
}

// SIDUsers is the BUILTIN\Users group.
const SIDUsers = "S-1-5-32-545"

// Share makes the file at path readable by other users: a protected DACL giving the user full
// control and the Users group read access (as a folder shared on a machine would pass down).
func Share(t testing.TB, path string) {
	t.Helper()
	user, err := private.UserSID()
	if err != nil {
		t.Fatal(err)
	}
	SetDACL(t, path, "D:P(A;;FA;;;"+user+")(A;;FR;;;"+SIDUsers+")")
}

// SharedWarning is how cld init's --env-file warning describes a file Share made readable.
func SharedWarning() string {
	return "can be read by other users (its access control list lets " + private.AccountName(SIDUsers) + " read it)"
}

// SetDACL replaces path's DACL with the one in sddl (for example "D:(A;OICI;FA;;;WD)").
func SetDACL(t testing.TB, path, sddl string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	control, _, err := sd.Control()
	if err != nil {
		t.Fatal(err)
	}
	info := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION | windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
	if control&windows.SE_DACL_PROTECTED != 0 {
		info = windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, info, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
}
