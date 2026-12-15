package initcmd

import (
	"io/fs"
	"path/filepath"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private"
)

// On Windows a file's mode says nothing about who can read it: its access control list (DACL)
// does. A --env-file that accounts other than the user, SYSTEM and Administrators can read
// (Everyone, Users, Authenticated Users, another owner or anyone else: private.OtherReaders)
// gets the warning, with an icacls command that gives it the DACL cld gives its own private
// files when the path is safe to paste in both PowerShell and cmd (envfile_acl.go).

// readableWarning is the warning for an existing --env-file that other users can read, from its
// DACL after the line was appended; "" when they cannot.
func readableWarning(path string, _ fs.FileInfo) string { return aclWarning(path) }

// createdWarning is the same check for a file cld created: created with the owner-only DACL, it
// passes, unless its volume keeps no access control lists (FAT, exFAT, some network shares),
// where anyone with access to the volume can read it.
func createdWarning(path string) string { return aclWarning(path) }

func aclWarning(path string) string {
	user, err := private.UserSID()
	var others []string
	var owner string
	if err == nil {
		others, err = private.OtherReaders(path)
	}
	if err == nil {
		_, owner, _, err = private.ACL(path)
	}
	if err != nil {
		return aclUncheckedWarning(path)
	}
	if len(others) == 0 {
		return ""
	}
	names := make([]string, len(others))
	for i, sid := range others {
		names[i] = private.AccountName(sid)
	}
	ownerName := ""
	if owner != "" && owner != user && owner != private.SIDSystem && owner != private.SIDAdministrators {
		ownerName = private.AccountName(owner)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = ""
	}
	return aclReadableWarning(path, abs, user, private.SIDSystem, private.SIDAdministrators, ownerName, names, others)
}
