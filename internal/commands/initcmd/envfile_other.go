//go:build !windows

package initcmd

import (
	"fmt"
	"io/fs"
)

// readableWarning is the warning for an existing --env-file that group or others can read,
// from its mode as checked before the line was appended; "" when they cannot.
func readableWarning(path string, info fs.FileInfo) string {
	if perm := info.Mode().Perm(); perm&0o044 != 0 {
		return fmt.Sprintf("%s can be read by other users (mode %04o), and now holds the API secret; restrict it with chmod 600.", path, perm)
	}
	return ""
}

// createdWarning is "": a file cld creates is mode 0600.
func createdWarning(string) string { return "" }
