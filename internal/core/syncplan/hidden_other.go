//go:build !windows

package syncplan

// hasHiddenAttribute is false off Windows: only the leading dot hides a file there, as in the
// old has_hidden_attribute (file_utils.py:118-129), which needs st_file_attributes.
func hasHiddenAttribute(string) bool { return false }
