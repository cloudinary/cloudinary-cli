//go:build windows

package syncplan

import "syscall"

// hasHiddenAttribute reports whether the file at abs has FILE_ATTRIBUTE_HIDDEN, as the old
// has_hidden_attribute does through os.stat (file_utils.py:118-129). Any error means not hidden.
func hasHiddenAttribute(abs string) bool {
	p, err := syscall.UTF16PtrFromString(abs)
	if err != nil {
		return false
	}
	attrs, err := syscall.GetFileAttributes(p)
	if err != nil {
		return false
	}
	return attrs&syscall.FILE_ATTRIBUTE_HIDDEN != 0
}
