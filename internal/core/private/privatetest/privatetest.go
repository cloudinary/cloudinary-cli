// Package privatetest checks, in tests, that a file or folder is private as package private
// makes it: mode 0600 or 0700 on Unix, the protected owner-only DACL on Windows.
package privatetest
