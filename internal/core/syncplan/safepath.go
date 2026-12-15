package syncplan

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/fsname"
)

// maxSegment is the longest file or folder name, in bytes, that pull writes: the limit of
// ext4, APFS, NTFS (in UTF-16 units, so lower in bytes for most names) and most others.
const maxSegment = 255

// windowsForbidden are the characters Windows does not allow in a name.
const windowsForbidden = `<>:"|?*`

// checkRel is the lexical part of SafeLocalPath on this system (checkRelOn).
func checkRel(rel string) string { return checkRelOn(runtime.GOOS, rel) }

// checkRelOn is checkRel for a machine running goos: rel is a relative path with "/"
// separators whose every segment is a plain name. It rejects an empty path, a leading "/",
// empty, "." and ".." segments, a backslash anywhere (rejected on every system, so a name never
// means one thing on Linux and another on Windows), NUL and other control characters (newlines
// included), a segment longer than maxSegment bytes, and on Windows the characters
// windowsForbidden, names ending with a dot or a space, and device names (CON, NUL, AUX.jpg,
// COM1, ...: fsname.ReservedOnWindows), whose bytes Windows would send to a device.
func checkRelOn(goos, rel string) string {
	if rel == "" {
		return "the name is empty"
	}
	if strings.HasPrefix(rel, "/") {
		return "the name is an absolute path"
	}
	for _, seg := range strings.Split(rel, "/") {
		switch seg {
		case "":
			return "the name has an empty path segment"
		case ".", "..":
			return fmt.Sprintf("the name has a %q path segment", seg)
		}
		if len(seg) > maxSegment {
			return fmt.Sprintf("a path segment is longer than %d bytes", maxSegment)
		}
		for _, r := range seg {
			switch {
			case r == '\\':
				return "the name has a backslash"
			case r < 0x20 || r == 0x7f:
				return "the name has a control character"
			case goos == "windows" && strings.ContainsRune(windowsForbidden, r):
				return fmt.Sprintf("the name has %q, which Windows does not allow", r)
			}
		}
		if goos == "windows" && (strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ")) {
			return "a path segment ends with a dot or a space, which Windows does not allow"
		}
		if goos == "windows" && fsname.ReservedOnWindows(seg) {
			return fmt.Sprintf("%q is a device name on Windows, where the file would never be written", seg)
		}
	}
	return ""
}

// SafeLocalPath returns where pull may write the file named rel under root,
// or an IO error naming why not. rel must pass the lexical checks (see checkRel), the result
// must stay inside root after cleaning, and no folder between root and the file may be a
// symbolic link, so a link inside the local folder cannot lead a write out of it. A root that
// is itself a link is resolved first, as Walk resolves it, and the result is under the resolved
// root (on macOS a folder under /var or /tmp gives /private/...): it is the path that was
// checked, for writing and for comparing with LocalFile.Abs, never for a message, which names
// rel or the folder as the user gave it. Folders that
// do not exist yet are fine: the caller creates them. The caller calls it right before writing.
func SafeLocalPath(root, rel string) (string, error) {
	if why := checkRel(rel); why != "" {
		return "", unsafeName(rel, why)
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", ioErr(fmt.Sprintf("cannot resolve the local folder %q: %v", root, err), "Check the local folder path")
	}
	// The root itself may be a link (Walk resolves it the same way); links below it are refused.
	if resolved, rerr := filepath.EvalSymlinks(absRoot); rerr == nil {
		absRoot = resolved
	}
	target := filepath.Join(absRoot, filepath.FromSlash(rel))
	back, err := filepath.Rel(absRoot, target)
	if err != nil || back == ".." || strings.HasPrefix(back, ".."+string(filepath.Separator)) || filepath.IsAbs(back) {
		return "", unsafeName(rel, "it would be written outside the local folder")
	}
	segs := strings.Split(rel, "/")
	cur := absRoot
	for i, seg := range segs[:len(segs)-1] {
		cur = filepath.Join(cur, seg)
		st, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if err != nil {
			return "", ioErr(fmt.Sprintf("cannot check %q: %v", strings.Join(segs[:i+1], "/"), cause(err)),
				"Check the local folder's permissions")
		}
		if st.Mode()&fs.ModeSymlink != 0 {
			return "", unsafeName(rel, "a folder on its path is a symbolic link")
		}
		if !st.IsDir() {
			return "", unsafeName(rel, "a file is in the way of one of its folders")
		}
	}
	return target, nil
}

// unsafeName is the IO error for a remote name pull will not write.
func unsafeName(rel, why string) error {
	return ioErr(fmt.Sprintf("refusing to write %q: %s", rel, why),
		"Rename the asset in Cloudinary, or pull into a folder where the name is allowed; nothing was written for it")
}
