// Package syncplan is the pure part of `cld sync`: it
// lists a local folder with the MD5 of each file, reads the Search API listing of a remote
// folder, and decides, with the old CLI's matching rules (cloudinary_cli 1.18, modules/sync.py,
// utils/file_utils.py and utils/api_utils.py), what to upload, download, delete or leave. It
// also reads and writes the old `.cld-sync` name map and keeps the sync record.
//
// Nothing here calls the network or the upload engine, and nothing writes to a stream. The
// package uses only the standard library and other internal/core packages.
package syncplan

import (
	"crypto/md5" //nolint:gosec // MD5 is the service's etag, not a security use.
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// MetaFile is the old CLI's name map file, `.cld-sync`. A file with this base name is never
// synced, at any depth and whatever -H says (sync.py:23, :95, :116).
const MetaFile = ".cld-sync"

// LocalFile is one file found under the local folder.
type LocalFile struct {
	// Rel is the path relative to the local folder, with "/" separators and the name exactly as
	// it is on disk. Key(Rel) is the name the old CLI keyed it by.
	Rel string
	// Abs is the absolute path the file was read from.
	Abs  string
	Size int64
	// MD5 is the lower-case hex MD5 of the bytes read, the same value as the service's etag.
	MD5 string
}

// Problem is a local file or folder that could not be read. It is not fatal: the walk goes on
// (the old CLI stopped at the first one; this is a deliberate difference).
type Problem struct {
	Rel string
	Err *clierr.Error
	// Dir is true when Rel is a folder whose contents could not be listed: nothing under it is
	// known, so the plan neither deletes nor downloads anything there.
	Dir bool
}

// ErrNoRoot is returned, wrapped, by Walk when the local folder does not exist or is not a
// folder. Push treats it as USAGE; pull creates the folder.
var ErrNoRoot = errors.New("local folder does not exist")

// formatAliases is the old FORMAT_ALIASES table (file_utils.py:11-40), unchanged. "mpg/3" can
// never match an extension, as in the old code.
var formatAliases = map[string]string{
	"jpeg": "jpg", "jpe": "jpg", "tif": "tiff", "ps": "eps", "ept": "eps", "eps3": "eps",
	"j2k": "jpc", "jxr": "wdp", "hdp": "wdp", "m4v": "mp4", "h264": "mp4", "asf": "wmv",
	"m2v": "mpeg", "m2t": "ts", "m2ts": "ts", "aif": "aiff", "aifc": "aiff", "mka": "webm",
	"webmda": "webm", "webmdv": "webm", "mp4dv": "mp4", "mp4da": "mp4", "opus": "ogg",
	"bmp2": "bmp", "bmp3": "bmp", "mpg/3": "mp3", "heif": "heic", "mid": "midi",
}

// splitExt is Python's posixpath.splitext: the extension starts at the last dot after the last
// "/", and leading dots of the base name never start one (".bashrc" has none).
func splitExt(p string) (root, ext string) {
	sep := strings.LastIndexByte(p, '/')
	dot := strings.LastIndexByte(p, '.')
	if dot <= sep {
		return p, ""
	}
	for i := sep + 1; i < dot; i++ {
		if p[i] != '.' {
			return p[:dot], p[dot:]
		}
	}
	return p, ""
}

// Key is the old normalize_file_extension (file_utils.py:167-178): the extension is
// lower-cased and an alias replaced (jpeg→jpg, tif→tiff, ...). An empty extension is dropped
// with its dot ("a." → "a"). Nothing else changes: no case folding of the name, no Unicode
// normalisation. Local and remote names are compared by this key; names whose keys differ only
// in letter case are handled by the plan's letter case rule (caseCollisions).
func Key(rel string) string {
	root, ext := splitExt(rel)
	ext = strings.ToLower(strings.TrimPrefix(ext, "."))
	if a, ok := formatAliases[ext]; ok {
		ext = a
	}
	switch {
	case root == "":
		return ext
	case ext == "":
		return root
	}
	return root + "." + ext
}

// isHidden is the old is_hidden_path (file_utils.py:113-115): the name starts with "." or, on
// Windows, the file has the hidden attribute (hasHiddenAttribute, per platform).
func isHidden(abs, name string) bool {
	return strings.HasPrefix(name, ".") || hasHiddenAttribute(abs)
}

// Walk lists the files under root as the old walk_dir does (file_utils.py:86-102, os.walk
// without following links): symbolic links to folders are not entered, a symbolic link to a
// file is read through, hidden files and folders are left out unless includeHidden, and any
// file named MetaFile is left out. Empty files are included. Files are hashed by streaming.
//
// A file or folder that cannot be read (a broken link, no permission, not a regular file)
// becomes a Problem and the walk continues. root not existing, or not a folder, is ErrNoRoot.
// Both lists are sorted by Rel.
func Walk(root string, includeHidden bool) (files []LocalFile, problems []Problem, err error) {
	files, _, problems, err = WalkAll(root, includeHidden)
	return files, problems, err
}

// WalkAll is Walk, and also returns the folders it entered under root (not root itself), as
// "/"-separated paths relative to it, sorted: the folder names a pull must not write a
// differently-cased spelling next to (Input.LocalDirs).
func WalkAll(root string, includeHidden bool) (files []LocalFile, dirs []string, problems []Problem, err error) {
	absRoot, err := ResolveRoot(root)
	if err != nil {
		return nil, nil, nil, err
	}
	st, err := os.Stat(absRoot)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, nil, fmt.Errorf("%w: %s", ErrNoRoot, root)
		}
		return nil, nil, nil, ioErr(fmt.Sprintf("cannot read the local folder %q: %v", root, err),
			"Check the local folder's permissions")
	}
	if !st.IsDir() {
		return nil, nil, nil, fmt.Errorf("%w: %s is not a folder", ErrNoRoot, root)
	}
	walkErr := filepath.WalkDir(absRoot, func(p string, d fs.DirEntry, werr error) error {
		if p == absRoot {
			if werr != nil {
				return werr
			}
			return nil
		}
		rel, rerr := filepath.Rel(absRoot, p)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		if werr != nil {
			isDir := d != nil && d.IsDir()
			problems = append(problems, Problem{Rel: rel, Dir: isDir, Err: ioErr(
				fmt.Sprintf("cannot read %q: %v", rel, cause(werr)), "Check the file's permissions")})
			if isDir {
				return fs.SkipDir
			}
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if !includeHidden && isHidden(p, name) {
				return fs.SkipDir
			}
			dirs = append(dirs, rel)
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			// os.walk lists a link to a folder with the folders and does not enter it.
			if target, serr := os.Stat(p); serr == nil && target.IsDir() {
				return nil
			}
		}
		if !includeHidden && isHidden(p, name) {
			return nil
		}
		if path.Base(Key(rel)) == MetaFile {
			return nil
		}
		f, perr := hashFile(p, rel)
		if perr != nil {
			problems = append(problems, Problem{Rel: rel, Err: perr})
			return nil
		}
		f.Rel = rel
		files = append(files, f)
		return nil
	})
	if walkErr != nil {
		return nil, nil, nil, ioErr(fmt.Sprintf("cannot read the local folder %q: %v", root, walkErr),
			"Check the local folder's permissions")
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Rel < files[j].Rel })
	sort.Slice(problems, func(i, j int) bool { return problems[i].Rel < problems[j].Rel })
	sort.Strings(dirs)
	return files, dirs, problems, nil
}

// ResolveRoot is the local folder as an absolute path with every symbolic link resolved, the
// root itself included, so a folder named through a link is walked, keyed and written to as
// the folder it points to (filepath.WalkDir does not enter a root that is a link). A root that
// does not exist, or a link that points at nothing, is ErrNoRoot; another failure is IO.
func ResolveRoot(root string) (string, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", ioErr(fmt.Sprintf("cannot resolve the local folder %q: %v", root, err),
			"Check the local folder path")
	}
	resolved, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("%w: %s", ErrNoRoot, root)
		}
		return "", ioErr(fmt.Sprintf("cannot resolve the local folder %q: %v", root, cause(err)),
			"Check the local folder path and its permissions")
	}
	return resolved, nil
}

// hashFile reads the file at abs (through a link) and returns its size and MD5. A file that
// is not a regular file is refused before it is opened, so a FIFO never blocks the walk.
// Messages name the file by rel, its path in the local folder, as sync's rows do.
func hashFile(abs, rel string) (LocalFile, *clierr.Error) {
	st, err := os.Stat(abs)
	if err != nil {
		return LocalFile{}, ioErr(fmt.Sprintf("cannot read %q: %v", rel, cause(err)),
			"Check that the file exists and that a link points to an existing file")
	}
	if !st.Mode().IsRegular() {
		return LocalFile{}, ioErr(fmt.Sprintf("%q is not a regular file", rel),
			"Move it out of the folder, or sync a folder without it")
	}
	f, err := os.Open(abs)
	if err != nil {
		return LocalFile{}, ioErr(fmt.Sprintf("cannot open %q: %v", rel, cause(err)), "Check the file's permissions")
	}
	defer func() { _ = f.Close() }()
	h := md5.New() //nolint:gosec // the service's etag
	n, err := io.Copy(h, f)
	if err != nil {
		return LocalFile{}, ioErr(fmt.Sprintf("cannot read %q: %v", rel, cause(err)), "Check the file and the disk")
	}
	return LocalFile{Abs: abs, Size: n, MD5: hex.EncodeToString(h.Sum(nil))}, nil
}

// cause drops the path an os error repeats, as the message names it already.
func cause(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// ioErr is an IO error with its own fix.
func ioErr(msg, fix string) *clierr.Error {
	e := clierr.New(clierr.IO, clierr.Sentence(msg))
	e.Fix = clierr.Sentence(fix)
	return e
}

// usageErr is a USAGE error with its own fix.
func usageErr(msg, fix string) *clierr.Error {
	e := clierr.New(clierr.Usage, clierr.Sentence(msg))
	e.Fix = clierr.Sentence(fix)
	return e
}
