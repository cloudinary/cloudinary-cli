package initcmd

import (
	"fmt"
	"strings"
	"unicode"
)

// The text of the Windows --env-file warning (envfile_windows.go builds it from the file's
// access control list). It is plain functions of strings, so it is tested on every system.

// aclReadableWarning is the warning for path, which the accounts names (their SIDs others) can
// read. abs is the path made absolute (filepath.Abs), the one a command names, so that a
// relative path, or one that starts with / or -, never reaches the command as it was given.
// When abs is an absolute Windows path (a drive or a UNC share) that is safe to paste
// (icaclsSafe), and the file's owner (ownerName, "" when it is the user, SYSTEM or
// Administrators) is not another account, the warning ends with an icacls command that gives the
// file the DACL cld gives its own private files: the user, SYSTEM and Administrators, full
// control, nothing inherited. The command ends the text with no punctuation after it, so it
// runs as printed. Otherwise no command is given: the file is named and the way to fix it
// described. A file another account owns cannot be fixed by its list alone (its owner can always
// change the list again), and icacls cannot give the file to the user unless that account or an
// administrator agrees, so no command is offered then.
func aclReadableWarning(path, abs, userSID, systemSID, adminsSID, ownerName string, names, others []string) string {
	head := fmt.Sprintf("%s can be read by other users (its access control list lets %s read it), and now holds the API secret",
		path, strings.Join(names, ", "))
	if ownerName != "" {
		return head + "; it belongs to " + ownerName + ", so that owner, or an administrator taking ownership, must remove " +
			"their access, in the file's Properties, on the Security tab."
	}
	if !windowsAbsolute(abs) || !icaclsSafe(abs) || !icaclsSafe(userSID) {
		return head + "; remove their access in the file's Properties, on the Security tab, or with icacls " +
			"(no command is given because the path has characters a shell could run)."
	}
	remove := make([]string, len(others))
	for i, sid := range others {
		if !sidSafe(sid) {
			return head + "; remove their access in the file's Properties, on the Security tab, or with icacls."
		}
		remove[i] = "*" + sid
	}
	// /inheritance:r drops what the folder passes down, /grant:r leaves the three accounts full
	// control, and /remove:g drops what was granted to the others on the file itself.
	return fmt.Sprintf(`%s; restrict it with: icacls "%s" /inheritance:r /grant:r *%s:F *%s:F *%s:F /remove:g %s`,
		head, abs, userSID, systemSID, adminsSID, strings.Join(remove, " "))
}

// windowsAbsolute reports whether p is an absolute Windows path: a drive letter, a colon and a
// separator (C:\x, C:/x), or a UNC share (\\server\share). Read as text, on any system.
func windowsAbsolute(p string) bool {
	if len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		c := p[0]
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
	}
	return len(p) > 2 && strings.HasPrefix(p, `\\`) && p[2] != '\\' && p[2] != '?' && p[2] != '.'
}

// aclUncheckedWarning is the warning for path when its access control list could not be read.
// It gives no command.
func aclUncheckedWarning(path string) string {
	return path + " may be readable by other users (its access control list could not be checked), and now holds the " +
		"API secret; check who can read it in the file's Properties, on the Security tab."
}

// icaclsSafe reports whether s can be put inside double quotes in a command line that cmd and
// PowerShell both read as that text and nothing more: letters (Unicode categories Lu, Ll, Lt
// and Lo, so no modifier letters or marks) and decimal digits (Nd) of any script, space and
// \ / : . _ - ~ only. Every character either shell gives a meaning inside double
// quotes is left out: $ and the backtick (PowerShell expands $name, $(...) and escapes), % and
// ! (cmd expands %NAME% and, with delayed expansion, !NAME!), the double quote itself and the
// quote marks PowerShell treats as one (“ ” „), and line breaks; so are the operators that
// would matter if a quote were lost (& | < > ^ ; ( ) and the rest), which no character here can
// cause.
//
// ~ is allowed because 8.3 short names carry it (C:\Users\RUNNER~1, the usual TEMP), and it is
// inert inside double quotes in both shells. PowerShell gives a double-quoted string meaning
// only through $, the backtick and its quote marks (about_Quoting_Rules); it reads ~ as the home
// folder only in a path that a provider cmdlet resolves, or (PSNativeWindowsTildeExpansion) at
// the start of an unquoted native argument, never inside a quoted one. cmd gives ~ meaning only
// after %, in %~1 and %NAME:~n,m% (call /? and set /?), and % is refused here.
func icaclsSafe(s string) bool {
	if s == "" || strings.HasSuffix(s, `\`) { // a final \ would escape the closing quote
		return false
	}
	for _, r := range s {
		if unicode.In(r, unicode.Lu, unicode.Ll, unicode.Lt, unicode.Lo, unicode.Nd) || strings.ContainsRune(` \/:._-~`, r) {
			continue
		}
		return false
	}
	return true
}

// sidSafe reports whether s is written like a SID (S-1-...: letters, digits and -), so it can
// follow * in the command as it is.
func sidSafe(s string) bool {
	if !strings.HasPrefix(s, "S-") {
		return false
	}
	return strings.Trim(s, "S-0123456789") == ""
}
