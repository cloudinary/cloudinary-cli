package config

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
)

// FileName is the name of the old CLI's config file inside its directory.
const FileName = "config.json"

// defaultKey names the default configuration inside the file.
const defaultKey = "__default__"

// MaxFileBytes is the largest config file Load reads; a larger one is IO.
const MaxFileBytes = 1 << 20

// File is a read-only view of the old CLI's config file: one flat JSON object of name to
// cloudinary:// address, plus "__default__" naming one entry.
type File struct {
	// Path is the file the view was read from.
	Path string
	// Exists reports whether the file was found.
	Exists bool

	entries map[string]string
	def     string
	// members is how many members the file's object has, __default__ and every other one.
	members int
	// notString are the names whose value is not a string (a number, an object, null).
	notString map[string]bool
}

// Path returns the config file's path: $CLOUDINARY_HOME/config.json when CLOUDINARY_HOME is
// set, else <homeDir>/.cloudinary-cli/config.json. An empty homeDir is looked up with
// os.UserHomeDir; when that fails too, Path returns "" (no file).
//
// A CLOUDINARY_HOME that is set but empty counts as not set, deliberately: the old CLI would
// read and write config.json in the current directory then, and a file of secrets written
// there by accident is worse than using the usual place.
func Path(getenv func(string) string, homeDir string) string {
	if getenv != nil {
		if dir := getenv("CLOUDINARY_HOME"); dir != "" {
			return filepath.Join(dir, FileName)
		}
	}
	if homeDir == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		homeDir = h
	}
	return filepath.Join(homeDir, ".cloudinary-cli", FileName)
}

// KeychainScope returns the keychain scope (keychain.DirScope) of the config directory this run
// uses: "" when CLOUDINARY_HOME is unset or empty (the default directory, as Path), or names the
// default directory <homeDir>/.cloudinary-cli however spelled; otherwise the scope of the
// CLOUDINARY_HOME directory. Keychain entries of the default directory therefore keep their
// bare names.
func KeychainScope(getenv func(string) string, homeDir string) string {
	if getenv == nil {
		return ""
	}
	dir := getenv("CLOUDINARY_HOME")
	if dir == "" {
		return ""
	}
	def := ""
	if p := Path(nil, homeDir); p != "" {
		def = filepath.Dir(p)
	}
	return keychain.DirScope(dir, def)
}

// Reserved reports whether name has the form __x__, which the file keeps for its own use.
func Reserved(name string) bool {
	return len(name) >= 4 && strings.HasPrefix(name, "__") && strings.HasSuffix(name, "__")
}

// Load reads the file at path. It only opens the file for reading: it never creates, locks or
// changes it, and never touches config.json.lock. A missing file (or an empty path) is an empty
// view, and so is a zero-byte file (as the old CLI reads it). A file that cannot be read, is
// larger than MaxFileBytes, or is not one JSON object, is IO. Values that are not
// strings are skipped, as are reserved names; a default naming no entry is ignored.
func Load(path string) (*File, error) {
	f := &File{Path: path, entries: map[string]string{}}
	if path == "" {
		return f, nil
	}
	fh, err := openRegular(path)
	if errors.Is(err, fs.ErrNotExist) {
		return f, nil
	}
	if errors.Is(err, errNotRegular) {
		return nil, notRegular(path)
	}
	if err != nil {
		return nil, unreadable(path)
	}
	defer func() { _ = fh.Close() }()
	data, err := io.ReadAll(io.LimitReader(fh, MaxFileBytes+1))
	if err != nil {
		return nil, unreadable(path)
	}
	if len(data) > MaxFileBytes {
		e := clierr.New(clierr.IO, "The saved configurations file "+path+" is larger than 1 MiB.")
		e.Fix = "Check that " + path + " is the saved configurations file of the Cloudinary CLI, a small JSON object of names to cloudinary:// addresses; cld did not change it."
		return nil, e
	}
	if len(data) == 0 {
		// A zero-byte file holds no configurations, as the old CLI and the writer (Doc) read it.
		f.Exists = true
		return f, nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil || raw == nil {
		e := clierr.New(clierr.IO, "The saved configurations file "+path+" is not a JSON object.")
		e.Fix = "Check " + path + " is a JSON object of names to cloudinary:// addresses; cld did not change it."
		return nil, e
	}
	f.Exists = true
	f.members = len(raw)
	for name, v := range raw {
		var sp *string // null leaves it nil: only real strings are kept
		if json.Unmarshal(v, &sp) != nil || sp == nil {
			if name != defaultKey && !Reserved(name) {
				if f.notString == nil {
					f.notString = map[string]bool{}
				}
				f.notString[name] = true
			}
			continue
		}
		s := *sp
		if name == defaultKey {
			f.def = s
			continue
		}
		if Reserved(name) {
			continue
		}
		f.entries[name] = s
	}
	if _, ok := f.entries[f.def]; !ok {
		f.def = ""
	}
	return f, nil
}

// errNotRegular is openRegular's error for a path that exists but is not a regular file.
var errNotRegular = errors.New("not a regular file")

// notRegular is the IO error for a config file that is not a regular file.
func notRegular(path string) *clierr.Error {
	e := clierr.New(clierr.IO, path+" is not a regular file.")
	e.Fix = "Replace " + path + " with the file itself, or remove it; cld did not change it."
	return e
}

func unreadable(path string) *clierr.Error {
	e := clierr.New(clierr.IO, "Could not read the saved configurations file "+path+".")
	e.Fix = "Check that " + path + " is a readable file; cld did not change it."
	return e
}

// Names returns the saved configuration names, sorted.
func (f *File) Names() []string {
	if f == nil {
		return nil
	}
	names := make([]string, 0, len(f.entries))
	for n := range f.entries {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// HasMembers reports whether the file's object has any member at all: a configuration, a
// value that is not one, or __default__ alone.
func (f *File) HasMembers() bool { return f != nil && f.members > 0 }

// Lookup returns the address saved under name.
func (f *File) Lookup(name string) (string, bool) {
	if f == nil {
		return "", false
	}
	v, ok := f.entries[name]
	return v, ok
}

// NotAddress reports whether name is in the file with a value that is not a string, so it
// cannot be a cloudinary:// address.
func (f *File) NotAddress(name string) bool {
	return f != nil && f.notString[name]
}

// Default returns the name of the default configuration, or "" when there is none.
func (f *File) Default() string {
	if f == nil {
		return ""
	}
	return f.def
}
