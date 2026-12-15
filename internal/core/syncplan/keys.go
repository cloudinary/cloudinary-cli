package syncplan

import (
	"path"
	"strings"
	"unicode"
)

// posixRelPath is the old posix_rel_path (file_utils.py:196-204), os.path.relpath for two
// relative paths: both are cleaned ("a//b", "a/./b" and "a/../b" collapse) and end is made
// relative to start, with ".." where it leaves start. Python resolves both against the working
// directory, so a path that climbs above it depended on where the old CLI ran; here both are
// resolved against one fixed root, which gives the same answer whenever the old one did not
// depend on the working directory. The same path as start is ".".
func posixRelPath(end, start string) string {
	e := splitClean(end)
	s := splitClean(start)
	i := 0
	for i < len(e) && i < len(s) && e[i] == s[i] {
		i++
	}
	parts := make([]string, 0, len(s)-i+len(e)-i)
	for range s[i:] {
		parts = append(parts, "..")
	}
	parts = append(parts, e[i:]...)
	if len(parts) == 0 {
		return "."
	}
	return strings.Join(parts, "/")
}

// splitClean cleans p as if it hung from a root and returns its segments.
func splitClean(p string) []string {
	c := path.Clean("/" + p)
	if c == "/" {
		return nil
	}
	return strings.Split(c[1:], "/")
}

// assetSource is the old asset_source (api_utils.py:268-291): the public ID, with "." and the
// format for an image or video, and alone for raw and fetch assets.
func assetSource(a *RemoteAsset) string {
	if a.PublicID == "" {
		return ""
	}
	if a.ResourceType == "raw" || a.Type == "fetch" {
		return a.PublicID
	}
	return a.PublicID + "." + a.Format
}

// relativePath is the old _relative_path (api_utils.py:148-153): the source relative to the
// remote folder, or the source unchanged when it does not start with the folder's text.
func relativePath(a *RemoteAsset, folder string) string {
	src := assetSource(a)
	if !strings.HasPrefix(src, folder) {
		return src
	}
	if src == "" {
		return ""
	}
	return posixRelPath(src, folder)
}

// displayPath is the old _display_path (api_utils.py:123-138): the asset folder, then the
// display name with the format for an image or video, alone for fetch, and for raw with the
// public ID's extension added when the display name does not end with it (compared without
// case). Without a display name it is "".
//
// Deliberate difference: an asset in the root folder (asset folder "") is "<name>". The old
// code made it "/<name>", which posix_rel_path then turned into a path relative to the
// working directory ("../../<name>"), so a dynamic-mode sync of the root matched nothing.
func displayPath(a *RemoteAsset) string {
	if !a.HasDisplayName {
		return ""
	}
	name := a.DisplayName
	switch {
	case a.ResourceType == "raw":
		_, ext := splitExt(a.PublicID)
		if ext != "" && !strings.HasSuffix(strings.ToLower(name), strings.ToLower(ext)) {
			name += ext
		}
	case a.Type == "fetch":
	default:
		if name != "" && a.Format != "" {
			name += "." + a.Format
		} else if name == "" {
			name = a.Format
		}
	}
	if a.AssetFolder == "" {
		return name
	}
	return a.AssetFolder + "/" + name
}

// relativeDisplayPath is the old _relative_display_path (api_utils.py:141-145).
func relativeDisplayPath(a *RemoteAsset, folder string) string {
	if !a.HasDisplayName {
		return ""
	}
	return posixRelPath(displayPath(a), folder)
}

// RemoteKey is the name the old CLI gives an asset relative to the remote folder, before the
// duplicate display name rule (query_cld_folder, api_utils.py:84-87): in fixed mode the public
// ID with the format for an image or video and the bare public ID for raw and fetch assets; in
// dynamic mode the asset folder and display name (see displayPath). Then Key is applied.
// Slashes around remoteFolder are ignored. It is also the remote name of an upload result,
// for NextNameMap (sync.py:356-358).
func RemoteKey(a RemoteAsset, remoteFolder string, mode Mode) string {
	folder := strings.Trim(remoteFolder, "/")
	if mode == ModeDynamic {
		return Key(relativeDisplayPath(&a, folder))
	}
	return Key(relativePath(&a, folder))
}

// populateDuplicateName is the old populate_duplicate_name (file_utils.py:181-193):
// "name (i).ext", or the name unchanged for index 0.
func populateDuplicateName(name string, index int) string {
	root, ext := splitExt(name)
	if index != 0 {
		root = root + " (" + itoa(index) + ")"
	}
	ext = strings.TrimPrefix(ext, ".")
	switch {
	case root == "":
		return ext
	case ext == "":
		return root
	}
	return root + "." + ext
}

// itoa avoids strconv for one small positive number.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// matchesCandidate is the old _local_candidates pattern (sync.py:331-333): name is candidate
// itself, or "<root> (<digits>)<ext>" where root and ext split candidate. Digits are any
// Unicode decimal digits, as Python's \d is.
func matchesCandidate(name, candidate string) bool {
	if name == candidate {
		return true
	}
	root, ext := splitExt(candidate)
	prefix, suffix := root+" (", ")"+ext
	if len(name) < len(prefix)+1+len(suffix) || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
		return false
	}
	digits := name[len(prefix) : len(name)-len(suffix)]
	for _, r := range digits {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

// destinationFolder is the old get_destination_folder with no parent (file_utils.py:149-164):
// the remote folder, then the folders of the file's key, without slashes at either end.
func destinationFolder(folder, key string) string {
	parts := []string{folder}
	if dir := path.Dir(path.Clean(key)); dir != "." && dir != "/" {
		parts = append(parts, dir)
	}
	return strings.Trim(strings.Join(parts, "/"), "/")
}
