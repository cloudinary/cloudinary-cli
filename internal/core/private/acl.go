package private

// The reading of a Windows DACL that decides who besides the user can read a file. It works on
// plain values, so it is tested on every system; ACL (Windows only) reads them from a file.

// Well-known SIDs.
const (
	// SIDSystem is SYSTEM (LocalSystem).
	SIDSystem = "S-1-5-18"
	// SIDAdministrators is the BUILTIN\Administrators group.
	SIDAdministrators = "S-1-5-32-544"
	// SIDEveryone is Everyone (World).
	SIDEveryone = "S-1-1-0"
	// SIDOwnerRights is OWNER RIGHTS: an entry for it applies to the file's owner.
	SIDOwnerRights = "S-1-3-4"
	// FileAllAccess is FILE_ALL_ACCESS, "FA" in SDDL: full control.
	FileAllAccess = 0x001F01FF
)

// Entry types and flags, as Windows numbers them (winnt.h).
const (
	aceAllowed         = 0    // ACCESS_ALLOWED_ACE_TYPE
	aceDenied          = 1    // ACCESS_DENIED_ACE_TYPE
	aceAllowedCallback = 9    // ACCESS_ALLOWED_CALLBACK_ACE_TYPE: allowed when a condition holds
	aceInheritOnly     = 0x08 // INHERIT_ONLY_ACE: passed to a folder's contents, applies to none here
)

// Entry is one entry of a DACL.
type Entry struct {
	// SID is the account's SID, as S-1-...; "" for an entry type that names none here.
	SID string
	// Type is the entry's type (allowed 0, denied 1, conditional allowed 9, ...).
	Type uint8
	// Flags are its inheritance flags.
	Flags uint8
	// Mask is the access it allows or denies.
	Mask uint32
}

// readAccess is any access that lets an account read a file's contents, at once or by giving
// itself the right: FILE_READ_DATA, the generic rights that include it, and WRITE_DAC and
// WRITE_OWNER (with either, an account can change the list to let itself read).
const readAccess = 0x00000001 | 0x80000000 /* GENERIC_READ */ | 0x10000000 /* GENERIC_ALL */ |
	0x00040000 /* WRITE_DAC */ | 0x00080000 /* WRITE_OWNER */

// otherReaders are the SIDs other than user, SYSTEM, Administrators and OWNER RIGHTS that can
// read a file owned by owner whose DACL is entries, in the order met: the file's owner when it
// is another account (an owner can always change the list), then each account an allowed entry,
// conditional or not, gives read access or the right to grant it. An entry that only passes to a
// folder's contents (inherit-only) is not counted; a deny entry is not subtracted (the warning
// errs towards saying more). A NULL DACL is given by ACL as Everyone with full control.
func otherReaders(user, owner string, entries []Entry) []string {
	allowed := map[string]bool{user: true, SIDSystem: true, SIDAdministrators: true, SIDOwnerRights: true}
	var others []string
	seen := map[string]bool{}
	add := func(sid string) {
		if sid != "" && !allowed[sid] && !seen[sid] {
			seen[sid] = true
			others = append(others, sid)
		}
	}
	add(owner)
	for _, e := range entries {
		if (e.Type == aceAllowed || e.Type == aceAllowedCallback) && e.Flags&aceInheritOnly == 0 && e.Mask&readAccess != 0 {
			add(e.SID)
		}
	}
	return others
}
