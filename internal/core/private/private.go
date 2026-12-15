// Package private creates the files and folders that only their owner may read: the saved
// configurations and their secrets (config.json, cld-profiles.json, cld-tokens.json), a .env
// file cld init creates, and the caches (the sync record, the upload sessions, the usage
// cache) with the folders made for them.
//
// On Unix that is mode 0600 for a file and 0700 for a folder, exactly as before this package
// existed: every function here is the os call it replaces. On Windows, where a mode has no
// such meaning, it is a protected access control list (DACL): no entry inherited from the
// folder, and full control for exactly three accounts:
//
//   - the user running cld (the user of the process's token);
//   - SYSTEM, which Windows services such as backup and antivirus run as: an entry that left
//     it out would break them while protecting nothing, since SYSTEM can read any file;
//   - the Administrators group, which can take ownership of any file and so read it anyway.
//
// This is the set OpenSSH for Windows requires of a private key file (owner, SYSTEM and
// Administrators, nobody else); it is the Windows counterpart of 0600 and 0700. A folder's
// entries are also inherited by what is created inside it.
//
// The functions mirror Unix: MkdirAll protects only the folders it creates, never an existing
// one (os.MkdirAll's mode applies only to new folders); CreateTemp and CreateNew create the
// file already protected, so a secret is never written to a file with a broad ACL; Restrict is
// the chmod 0600 that callers make before writing, and on Windows it fails when the volume
// keeps no access control lists (FAT, exFAT, some network shares), as a failed chmod fails
// the write on Unix. A file renamed over another keeps its own protected DACL: an explicit
// security descriptor moves with the file on the same volume, and a protected one takes
// nothing from the new folder (see private_windows.go).
package private
