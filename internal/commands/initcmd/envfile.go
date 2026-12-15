package initcmd

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private"
)

// --env-file: the CLOUDINARY_URL line of a cloud created or connected in this run is
// written to the named file and nowhere else outside the config directory. The file is
// created with mode 0600, or appended to when it has no CLOUDINARY_URL line; one that has one
// is refused with CONFLICT before anything is created. A symbolic link is refused: the line is
// never written through one to wherever it points.

// maxEnvFileBytes is the largest file --env-file reads to look for a CLOUDINARY_URL line.
const maxEnvFileBytes = 1 << 20

// envTarget is a checked --env-file: the path, and whether the file exists (appended to) or
// not (created).
type envTarget struct {
	path   string
	exists bool
	info   fs.FileInfo // the file as checked, when it exists
}

// cldFiles are the files cld keeps in the config directory: the old CLI's config file and its
// lock, cld's profiles file (it has no lock of its own: config.json.lock covers both; the name
// is listed in case one appears) and the init lock. cld writes no subdirectory there.
func cldFiles(configPath string) []string {
	dir := filepath.Dir(configPath)
	return []string{configPath, configPath + ".lock", filepath.Join(dir, config.ProfilesFileName),
		filepath.Join(dir, config.ProfilesFileName+".lock"), filepath.Join(dir, config.InitLockFileName)}
}

// realPath is p made absolute, with symbolic links resolved where it (or its directory) exists.
func realPath(p string) string {
	if a, err := filepath.Abs(p); err == nil {
		p = a
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	if r, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		return filepath.Join(r, filepath.Base(p))
	}
	return p
}

// isCldFile reports whether path is one of cld's own files beside configPath.
func isCldFile(path, configPath string) bool {
	rp := realPath(path)
	for _, f := range cldFiles(configPath) {
		if realPath(f) == rp {
			return true
		}
	}
	return false
}

// checkEnvFile checks path before anything is created: it must not be one of cld's own files
// beside configPath (cldFiles), a symbolic link, a directory or another
// kind of special file; it must not already set CLOUDINARY_URL; and its directory must exist.
// It reads at most maxEnvFileBytes of an existing file and writes nothing.
func checkEnvFile(path, configPath string) (envTarget, error) {
	t := envTarget{path: path}
	if configPath != "" && isCldFile(path, configPath) {
		e := clierr.New(clierr.Usage, path+" is one of cld's own files; nothing was created.")
		e.Fix = "Name a file in the project with --env-file, such as .env."
		return t, e
	}
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		dir, derr := os.Stat(filepath.Dir(path))
		if derr != nil || !dir.IsDir() {
			e := clierr.New(clierr.IO, "The directory of "+path+" does not exist; nothing was created.")
			e.Fix = "Create the directory first, or name a file in an existing one with --env-file."
			return t, e
		}
		return t, nil
	case err != nil:
		return t, envIOError(path, "could not be read")
	case info.Mode()&fs.ModeSymlink != 0:
		e := clierr.New(clierr.Usage, path+" is a symbolic link; cld init does not write the secret through one. Nothing was created.")
		e.Fix = "Name the file itself with --env-file, not a link to it."
		return t, e
	case !info.Mode().IsRegular():
		e := clierr.New(clierr.Usage, path+" is not a regular file; nothing was created.")
		e.Fix = "Name a file with --env-file, such as .env."
		return t, e
	}
	t.exists, t.info = true, info
	data, err := readLimited(path)
	if err != nil {
		return t, err
	}
	if setsURL(data) {
		e := clierr.New(clierr.Conflict, path+" already sets CLOUDINARY_URL; nothing was created.")
		e.Fix = "Remove the CLOUDINARY_URL line from " + path + ", or name another file with --env-file."
		return t, e
	}
	return t, nil
}

// readLimited reads an existing --env-file, refusing one larger than maxEnvFileBytes.
func readLimited(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, envIOError(path, "could not be read")
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxEnvFileBytes+1))
	if err != nil {
		return nil, envIOError(path, "could not be read")
	}
	if len(data) > maxEnvFileBytes {
		e := clierr.New(clierr.IO, path+" is larger than 1 MiB, so cld init cannot check it for a CLOUDINARY_URL line; nothing was created.")
		e.Fix = "Name another file with --env-file."
		return nil, e
	}
	return data, nil
}

// setsURL reports whether an environment file has a CLOUDINARY_URL line: one that, after any
// spaces and an "export " prefix, names CLOUDINARY_URL (bare or quoted) followed by "=" (spaces
// allowed around it). Lines end with LF, CRLF or CR alone; a UTF-8 byte order mark at the start
// is skipped. Comment lines (#) do not count.
func setsURL(data []byte) bool {
	text := strings.TrimPrefix(string(data), "\ufeff")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	for _, line := range strings.FieldsFunc(text, func(r rune) bool { return r == '\n' || r == '\r' }) {
		line = strings.TrimSpace(strings.TrimPrefix(line, "\ufeff"))
		if strings.HasPrefix(line, "#") {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "export"); ok && rest != "" && (rest[0] == ' ' || rest[0] == '\t') {
			line = strings.TrimSpace(rest)
		}
		key, _, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if len(key) >= 2 && (key[0] == '"' || key[0] == '\'') && key[len(key)-1] == key[0] {
			key = key[1 : len(key)-1]
		}
		if key == "CLOUDINARY_URL" {
			return true
		}
	}
	return false
}

// writeEnvFile writes line (CLOUDINARY_URL=<address>, with no newline) to t: a new file is
// created private (mode 0600; on Windows an owner-only DACL, package private), never replacing
// one that appeared since the check; an existing one is appended to, on a line of its own and
// with its own line ending (CRLF when it uses CRLF), after checking again that it is the same
// regular file as checked and still has no CLOUDINARY_URL line. It returns a warning when the
// file can be read by other users (readableWarning, createdWarning).
func writeEnvFile(t envTarget, line string) ([]string, error) {
	if !t.exists {
		f, err := private.CreateNew(t.path)
		if err != nil {
			return nil, envIOError(t.path, "could not be created")
		}
		_, werr := f.WriteString(line + "\n")
		cerr := f.Close()
		if werr != nil || cerr != nil {
			return nil, envIOError(t.path, "could not be written")
		}
		if w := createdWarning(t.path); w != "" {
			return []string{w}, nil
		}
		return nil, nil
	}
	data, err := readLimited(t.path)
	if err != nil {
		return nil, err
	}
	if setsURL(data) {
		e := clierr.New(clierr.Conflict, t.path+" set CLOUDINARY_URL by the time it was written.")
		e.Fix = "Remove the CLOUDINARY_URL line from " + t.path + ", or name another file with --env-file."
		return nil, e
	}
	f, err := os.OpenFile(t.path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return nil, envIOError(t.path, "could not be opened")
	}
	defer func() { _ = f.Close() }()
	now, err := f.Stat()
	if err != nil || !os.SameFile(now, t.info) {
		// Replaced since the check (by a link, perhaps): not written.
		return nil, envIOError(t.path, "changed while cld init ran")
	}
	eol := "\n"
	if bytes.Contains(data, []byte("\r\n")) {
		eol = "\r\n"
	}
	text := line + eol
	if len(data) > 0 && data[len(data)-1] != '\n' && data[len(data)-1] != '\r' {
		text = eol + text
	}
	if _, err := f.WriteString(text); err != nil {
		return nil, envIOError(t.path, "could not be written")
	}
	if err := f.Close(); err != nil {
		return nil, envIOError(t.path, "could not be written")
	}
	if w := readableWarning(t.path, now); w != "" {
		return []string{w}, nil
	}
	return nil, nil
}

func envIOError(path, what string) *clierr.Error {
	e := clierr.New(clierr.IO, path+" "+what+".")
	e.Fix = "Check the path and its permissions, or name another file with --env-file."
	return e
}

// notIgnoredWarning is the contract's warning for an --env-file git does not ignore.
func notIgnoredWarning(path string) string {
	return path + " is not ignored by git; do not commit it."
}
