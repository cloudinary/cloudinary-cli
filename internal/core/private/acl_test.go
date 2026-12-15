package private

import (
	"slices"
	"testing"
)

// otherReaders counts every way another account can read the file: read access, full control,
// the right to change the list or the file's owner (WRITE_DAC, WRITE_OWNER), a conditional allow, and
// owning the file; it does not count the user, SYSTEM, Administrators, OWNER RIGHTS, entries
// without read, deny entries or inherit-only entries.
func TestOtherReaders(t *testing.T) {
	t.Parallel()
	const user, users, auth, other = "S-1-5-21-9-1001", "S-1-5-32-545", "S-1-5-11", "S-1-5-21-9-1002"
	private := []Entry{
		{SID: user, Type: aceAllowed, Mask: FileAllAccess},
		{SID: SIDSystem, Type: aceAllowed, Mask: FileAllAccess},
		{SID: SIDAdministrators, Type: aceAllowed, Mask: FileAllAccess},
		{SID: SIDOwnerRights, Type: aceAllowed, Mask: FileAllAccess},
	}
	for _, c := range []struct {
		name    string
		owner   string
		entries []Entry
		want    []string
	}{
		{"private", user, private, nil},
		{"owned by Administrators", SIDAdministrators, private, nil},
		{"read data", user, append(slices.Clone(private), Entry{SID: users, Type: aceAllowed, Mask: 0x1}), []string{users}},
		{"generic read", user, []Entry{{SID: users, Type: aceAllowed, Mask: 0x80000000}}, []string{users}},
		{"generic all", user, []Entry{{SID: SIDEveryone, Type: aceAllowed, Mask: 0x10000000}}, []string{SIDEveryone}},
		{"write DAC only", user, []Entry{{SID: auth, Type: aceAllowed, Mask: 0x00040000}}, []string{auth}},
		{"write owner only", user, []Entry{{SID: auth, Type: aceAllowed, Mask: 0x00080000}}, []string{auth}},
		{"conditional allow", user, []Entry{{SID: users, Type: aceAllowedCallback, Mask: 0x1}}, []string{users}},
		{"owned by another user", other, private, []string{other}},
		{"another owner, and Users", other, []Entry{{SID: users, Type: aceAllowed, Mask: 0x1}, {SID: other, Type: aceAllowed, Mask: 0x1}}, []string{other, users}},
		{"write only", user, []Entry{{SID: users, Type: aceAllowed, Mask: 0x2 | 0x4}}, nil},
		{"denied", user, []Entry{{SID: users, Type: aceDenied, Mask: FileAllAccess}}, nil},
		{"inherit only", user, []Entry{{SID: users, Type: aceAllowed, Flags: aceInheritOnly | 0x3, Mask: FileAllAccess}}, nil},
		{"no owner read", "", []Entry{{SID: users, Type: aceAllowed, Mask: 0x1}, {SID: users, Type: aceAllowed, Mask: 0x1}}, []string{users}},
	} {
		if got := otherReaders(user, c.owner, c.entries); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}
