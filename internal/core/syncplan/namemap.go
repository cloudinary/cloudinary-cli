package syncplan

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"unicode/utf8"
)

// NameMap is the old `.cld-sync` file: local name → the name Cloudinary stored it under, for
// files whose names differ (sanitised names, raw files saved without their extension).
type NameMap map[string]string

// LoadNameMap reads <root>/.cld-sync as the old read_json_from_file does
// (json_utils.py:10-15): a missing or empty file is an empty map. A file that cannot be read,
// is not a JSON object, or has a value that is not a string is also an empty map, with a
// warning for the caller to show; it is never an error (the old CLI stopped with a traceback).
// Keys and values are returned as written; Build normalises them.
func LoadNameMap(root string) (NameMap, string) {
	p := filepath.Join(root, MetaFile)
	data, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return NameMap{}, ""
	}
	if err != nil {
		return NameMap{}, fmt.Sprintf("Ignoring %s: it could not be read (%v).", p, err)
	}
	if len(data) == 0 {
		return NameMap{}, ""
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil || raw == nil {
		return NameMap{}, fmt.Sprintf("Ignoring %s: it is not a JSON object of names.", p)
	}
	m := NameMap{}
	for k, v := range raw {
		s, ok := v.(string)
		if !ok {
			return NameMap{}, fmt.Sprintf("Ignoring %s: the value for %q is not a name.", p, k)
		}
		m[k] = s
	}
	return m, ""
}

// SaveNameMap writes m to <root>/.cld-sync in the old format (write_json_to_file with indent 2
// and atomic=True, json_utils.py:18-26, file_utils.py:43-83): Python's json.dump with
// ensure_ascii, two-space indent, ": " and "," separators, no newline at the end, and "{}" for
// an empty map. It goes through a temporary file in the same folder, created with the
// process's default permissions, and is then renamed into place.
//
// The old writer kept the keys in the order it built them, which depended on the order uploads
// finished; here they are sorted, so a file the old CLI wrote with sorted keys is written back
// byte for byte, and any other order is read the same.
func SaveNameMap(root string, m NameMap) error {
	data := EncodeNameMap(m)
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return ioErr(fmt.Sprintf("cannot write %s: %v", MetaFile, err), "Run the command again")
	}
	tmp := filepath.Join(root, ".tmp-"+hex.EncodeToString(rnd[:]))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return ioErr(fmt.Sprintf("cannot write %s in %q: %v", MetaFile, root, err), "Check the local folder's permissions")
	}
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		return ioErr(fmt.Sprintf("cannot write %s: %v", MetaFile, err), "Check the disk")
	}
	if err := f.Close(); err != nil {
		return ioErr(fmt.Sprintf("cannot write %s: %v", MetaFile, err), "Check the disk")
	}
	if err := os.Rename(tmp, filepath.Join(root, MetaFile)); err != nil {
		return ioErr(fmt.Sprintf("cannot replace %s: %v", MetaFile, err), "Check the local folder's permissions")
	}
	ok = true
	return nil
}

// EncodeNameMap is the bytes SaveNameMap writes.
func EncodeNameMap(m NameMap) []byte {
	if len(m) == 0 {
		return []byte("{}")
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var buf bytes.Buffer
	buf.WriteString("{\n")
	for i, k := range keys {
		buf.WriteString("  ")
		writePyString(&buf, k)
		buf.WriteString(": ")
		writePyString(&buf, m[k])
		if i < len(keys)-1 {
			buf.WriteByte(',')
		}
		buf.WriteByte('\n')
	}
	buf.WriteByte('}')
	return buf.Bytes()
}

// writePyString writes s as Python's json.dumps(ensure_ascii=True) does: printable ASCII as
// is except `"` and `\`, the short escapes \n \r \t \b \f, every other character as \uXXXX in
// lower-case hex, with surrogate pairs above U+FFFF. A byte that is not UTF-8 (a Linux file
// name) is written as the lone surrogate \udcXX, as Python's surrogateescape names it.
func writePyString(buf *bytes.Buffer, s string) {
	buf.WriteByte('"')
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			fmt.Fprintf(buf, `\u%04x`, 0xdc00+int(s[i]))
			i++
			continue
		}
		i += size
		switch {
		case r == '"':
			buf.WriteString(`\"`)
		case r == '\\':
			buf.WriteString(`\\`)
		case r == '\n':
			buf.WriteString(`\n`)
		case r == '\r':
			buf.WriteString(`\r`)
		case r == '\t':
			buf.WriteString(`\t`)
		case r == '\b':
			buf.WriteString(`\b`)
		case r == '\f':
			buf.WriteString(`\f`)
		case r >= 0x20 && r <= 0x7e:
			buf.WriteRune(r)
		case r > 0xffff:
			r -= 0x10000
			fmt.Fprintf(buf, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
		default:
			fmt.Fprintf(buf, `\u%04x`, r)
		}
	}
	buf.WriteByte('"')
}

// NextNameMap is the old _save_sync_meta_file decision (sync.py:353-373) after a push:
// uploaded maps each uploaded file's local key to the remote name of its upload result
// (RemoteKey of the result). Pairs that differ are added; entries whose local file is gone are
// dropped. write is false when nothing needs writing, as the old code left the file alone then.
// The old code wrote nothing for a dry run, a push with nothing to upload, or a pull.
func NextNameMap(current NameMap, local []LocalFile, uploaded map[string]string) (next NameMap, write bool) {
	present := map[string]bool{}
	for _, f := range local {
		present[Key(f.Rel)] = true
	}
	next = NameMap{}
	for k, v := range current {
		if present[k] {
			next[k] = v
		}
	}
	changed := len(next) != len(current)
	added := false
	for l, r := range uploaded {
		l, r = Key(l), Key(r)
		if l != r {
			next[l] = r
			added = true
		}
	}
	if !added && !changed {
		return current, false
	}
	return next, true
}
