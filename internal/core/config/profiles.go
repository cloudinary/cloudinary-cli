package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
)

// cld's own file of saved configurations whose secret is in the keychain. It sits beside the
// old CLI's
// config.json, is written under the same lock (config.json.lock) and never holds a secret:
//
//	{"version": 1, "default": "<name or empty>",
//	 "profiles": {"<name>": {"address": "cloudinary://<api_key>@<cloud_name>?<options>", "store": "keychain"}}}
//
// Members this version does not know, at the top level and inside a profile, are kept as they
// are when the file is rewritten (re-indented), so a newer cld's additions survive an older one.

// ProfilesFileName is the name of cld's own profiles file, in the config file's directory.
const ProfilesFileName = "cld-profiles.json"

// ProfilesVersion is the only version of the profiles file this cld reads and writes.
const ProfilesVersion = 1

// StoreKeychain is the store of every profile in the profiles file.
const StoreKeychain = "keychain"

// Profile is one entry of the profiles file.
type Profile struct {
	// Address is cloudinary://<api_key>@<cloud_name> with options, never with the secret.
	Address string
	// Store is where the secret is: always StoreKeychain in this version.
	Store string

	extra map[string]json.RawMessage
}

// Profiles is the content of the profiles file. Its edits are pure; Store.UpdateProfiles and
// Store.UpdateBoth run them under the lock and write the result.
type Profiles struct {
	// Path is the file the content was read from.
	Path string
	// Exists reports whether the file was found.
	Exists bool

	def      string
	profiles map[string]Profile
	extra    map[string]json.RawMessage

	// signins and signinProfiles are the sign-ins of cld login and the configurations that
	// use them (signin.go).
	signins        map[string]SignIn
	signinProfiles map[string]SignInProfile
}

func newProfiles(path string) *Profiles {
	return &Profiles{Path: path, profiles: map[string]Profile{}, signins: map[string]SignIn{}, signinProfiles: map[string]SignInProfile{}}
}

// ProfilesPath returns the profiles file beside the config file at configPath, or "" when
// configPath is "".
func ProfilesPath(configPath string) string {
	if configPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(configPath), ProfilesFileName)
}

// LoadProfiles reads the profiles file at path. It only opens the file for reading: it takes no
// lock and creates or changes nothing. A missing file (or an empty path) is an empty set. A file
// that cannot be read, is larger than MaxFileBytes, is not the expected JSON, has a version
// other than ProfilesVersion, or holds an address with a secret, is IO naming the file; no
// error contains an address. A default naming no profile is dropped.
func LoadProfiles(path string) (*Profiles, error) {
	p := newProfiles(path)
	if path == "" {
		return p, nil
	}
	fh, err := openRegular(path)
	if errors.Is(err, fs.ErrNotExist) {
		return p, nil
	}
	if errors.Is(err, errNotRegular) {
		return nil, profilesError(path, "The profiles file "+path+" is not a regular file.")
	}
	if err != nil {
		return nil, profilesError(path, "Could not read the profiles file "+path+".")
	}
	defer func() { _ = fh.Close() }()
	data, err := io.ReadAll(io.LimitReader(fh, MaxFileBytes+1))
	if err != nil {
		return nil, profilesError(path, "Could not read the profiles file "+path+".")
	}
	if len(data) > MaxFileBytes {
		return nil, profilesError(path, "The profiles file "+path+" is larger than 1 MiB.")
	}
	if err := p.parse(data); err != nil {
		return nil, err
	}
	p.Exists = true
	return p, nil
}

func (p *Profiles) parse(data []byte) error {
	malformed := func() error {
		return profilesError(p.Path, "The profiles file "+p.Path+` is not a JSON object with "version", "default" and "profiles".`)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil || top == nil {
		return malformed()
	}
	raw, ok := top["version"]
	var version json.Number
	if !ok || len(raw) == 0 || raw[0] == '"' || json.Unmarshal(raw, &version) != nil {
		return malformed()
	}
	if version.String() != "1" {
		e := profilesError(p.Path, "The profiles file "+p.Path+" has version "+version.String()+"; this version of the CLI reads version 1 only.")
		e.Fix = "Use the version of the CLI that wrote " + p.Path + ", or a newer one, or remove the file (that forgets its configurations but not their secrets); it was not changed."
		return e
	}
	if raw, ok := top["default"]; ok && string(raw) != "null" {
		if json.Unmarshal(raw, &p.def) != nil {
			return malformed()
		}
	}
	var entries map[string]json.RawMessage
	if raw, ok := top["profiles"]; ok && string(raw) != "null" {
		if json.Unmarshal(raw, &entries) != nil {
			return malformed()
		}
	}
	for name, raw := range entries {
		if !keychain.ValidName(name) {
			// The name is not quoted: it may hold control characters meant for a terminal.
			return profilesError(p.Path, "The profiles file "+p.Path+" has a configuration name that is not letters, digits, '.', '_', '-', '@' and ':' (at most 256 bytes).")
		}
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil || fields == nil {
			return malformed()
		}
		for k := range fields {
			if strings.EqualFold(k, "api_secret") {
				return profilesError(p.Path, "The profiles file "+p.Path+" has an api_secret member for "+quoteName(name)+"; it never holds a secret.")
			}
		}
		var prof Profile
		if json.Unmarshal(fields["address"], &prof.Address) != nil || json.Unmarshal(fields["store"], &prof.Store) != nil {
			return malformed()
		}
		if prof.Store != StoreKeychain {
			return malformed()
		}
		if err := checkAddress(prof.Address); err != nil {
			return profilesError(p.Path, "The profiles file "+p.Path+" has an address for "+quoteName(name)+" that "+err.Error()+".")
		}
		delete(fields, "address")
		delete(fields, "store")
		if len(fields) > 0 {
			prof.extra = fields
		}
		p.profiles[name] = prof
	}
	for _, k := range []string{"version", "default", "profiles"} {
		delete(top, k)
	}
	if err := p.parseSignIns(top); err != nil {
		return err
	}
	if len(top) > 0 {
		p.extra = top
	}
	_, isProfile := p.profiles[p.def]
	_, isSignIn := p.signinProfiles[p.def]
	if !isProfile && !isSignIn {
		p.def = ""
	}
	return nil
}

// quoteName quotes a profile name for a message.
func quoteName(name string) string {
	b, _ := json.Marshal(name)
	return string(b)
}

// errAddressSecret and errAddressShape say what is wrong with an address, without quoting it.
var (
	errAddressSecret = errors.New("contains a secret")
	errAddressShape  = errors.New("is not a cloudinary://<api_key>@<cloud_name> address")
)

// checkAddress accepts cloudinary://<api_key>@<cloud_name> with optional path and options, and
// refuses one with a secret: a password in the user information, even an empty one, or an
// api_secret option.
func checkAddress(address string) error {
	u, err := url.Parse(address)
	if err != nil || !strings.EqualFold(u.Scheme, Scheme) || u.User == nil {
		// A parse failure's text quotes the address; it is never used.
		if strings.Contains(address, ":") && strings.Contains(address, "@") && hasUserPassword(address) {
			return errAddressSecret
		}
		return errAddressShape
	}
	if _, has := u.User.Password(); has {
		return errAddressSecret
	}
	if q, err := url.ParseQuery(u.RawQuery); err == nil && q.Has("api_secret") {
		return errAddressSecret
	} else if err != nil && strings.Contains(u.RawQuery, "api_secret") {
		return errAddressSecret
	}
	if u.User.Username() == "" || u.Hostname() == "" {
		return errAddressShape
	}
	return nil
}

// hasUserPassword reports whether the text between "//" and the last "@" holds a ':', for an
// address url.Parse refuses.
func hasUserPassword(address string) bool {
	_, rest, ok := strings.Cut(address, "//")
	if !ok {
		return false
	}
	at := strings.LastIndex(rest, "@")
	return at >= 0 && strings.Contains(rest[:at], ":")
}

func profilesError(path, msg string) *clierr.Error {
	e := clierr.New(clierr.IO, msg)
	e.Fix = "Fix or remove " + path + ", cld's file of configurations saved in the keychain; cld did not change it. Removing it forgets those configurations but not their secrets."
	return e
}

// Names returns the names of every configuration in the file, sorted: those saved in the
// keychain (KeychainNames) and the signed-in ones (SignInProfile).
func (p *Profiles) Names() []string {
	if p == nil {
		return nil
	}
	names := make([]string, 0, len(p.profiles)+len(p.signinProfiles))
	for n := range p.profiles {
		names = append(names, n)
	}
	for n := range p.signinProfiles {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// Get returns the profile named name.
func (p *Profiles) Get(name string) (Profile, bool) {
	if p == nil {
		return Profile{}, false
	}
	prof, ok := p.profiles[name]
	return prof, ok
}

// Default returns the default profile's name, or "" when there is none.
func (p *Profiles) Default() string {
	if p == nil {
		return ""
	}
	return p.def
}

// SetProfile adds or replaces the profile named name. Store "" means StoreKeychain; another
// store, an empty name, or an address that is malformed or holds a secret, is refused and
// nothing changes. A replaced profile keeps members this version does not know.
func (p *Profiles) SetProfile(name string, prof Profile) error {
	if prof.Store == "" {
		prof.Store = StoreKeychain
	}
	if !keychain.ValidName(name) || prof.Store != StoreKeychain {
		e := clierr.New(clierr.Internal, "A configuration whose name a keychain entry cannot have, or not stored in the keychain, cannot go in "+ProfilesFileName+".")
		return e
	}
	if err := checkAddress(prof.Address); err != nil {
		e := clierr.New(clierr.Internal, "The address for "+quoteName(name)+" "+err.Error()+", so it cannot go in "+ProfilesFileName+".")
		return e
	}
	if _, ok := p.signinProfiles[name]; ok {
		e := clierr.New(clierr.Conflict, "The saved configuration "+name+" is signed in with cld login; it is not replaced with an address.")
		e.Fix = "Save under another name, or remove it first with cld config -rm " + name + "."
		return e
	}
	if old, ok := p.profiles[name]; ok && prof.extra == nil {
		prof.extra = old.extra
	}
	p.profiles[name] = prof
	return nil
}

// RemoveProfile removes the profile named name, saved in the keychain or signed in, and the
// default when it named it. It reports whether the profile was there. A signed-in
// configuration's sign-in stays (RemoveSignIn ends it).
func (p *Profiles) RemoveProfile(name string) bool {
	_, isProfile := p.profiles[name]
	_, isSignIn := p.signinProfiles[name]
	if !isProfile && !isSignIn {
		return false
	}
	delete(p.profiles, name)
	delete(p.signinProfiles, name)
	if p.def == name {
		p.def = ""
	}
	return true
}

// SetDefault makes name the default. It reports false, changing nothing, when there is no such
// profile.
func (p *Profiles) SetDefault(name string) bool {
	_, isProfile := p.profiles[name]
	_, isSignIn := p.signinProfiles[name]
	if !isProfile && !isSignIn {
		return false
	}
	p.def = name
	return true
}

// ClearDefault removes the default and reports whether there was one.
func (p *Profiles) ClearDefault() bool {
	had := p.def != ""
	p.def = ""
	return had
}

// Bytes returns the file's content: one JSON object with keys sorted (profile names included),
// two-space indentation and a trailing newline.
func (p *Profiles) Bytes() []byte {
	top := map[string]any{}
	for k, v := range p.extra {
		top[k] = v
	}
	profs := map[string]map[string]any{}
	for name, prof := range p.profiles {
		m := map[string]any{}
		for k, v := range prof.extra {
			m[k] = v
		}
		m["address"] = prof.Address
		m["store"] = prof.Store
		profs[name] = m
	}
	top["version"] = ProfilesVersion
	top["default"] = p.def
	top["profiles"] = profs
	p.signInsJSON(top)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(top); err != nil {
		// Only strings, numbers and raw JSON that was parsed from the file go in; this cannot
		// fail.
		panic("config: encoding the profiles file: " + err.Error())
	}
	return buf.Bytes()
}

// names returns the set of profile names.
func (p *Profiles) names() map[string]bool {
	out := make(map[string]bool, len(p.profiles))
	for n := range p.profiles {
		out[n] = true
	}
	return out
}

// ProfilesPath returns the profiles file beside the store's config file.
func (s *Store) ProfilesPath() string { return ProfilesPath(s.Path) }

// ReadProfiles reads the profiles file with LoadProfiles: no lock, no write.
func (s *Store) ReadProfiles() (*Profiles, error) { return LoadProfiles(s.ProfilesPath()) }

// UpdateProfiles changes the profiles file under the config file's lock, as Update does for the
// config file: it re-reads the file under the lock, calls fn, and when fn reports a change
// replaces the file atomically (mode 0600). The config file is not touched.
func (s *Store) UpdateProfiles(ctx context.Context, fn func(p *Profiles) (changed bool, err error)) error {
	return s.UpdateBoth(ctx, func(_ *Doc, p *Profiles) (bool, bool, error) {
		changed, err := fn(p)
		return false, changed, err
	})
}

// UpdateBoth changes the config file and the profiles file under one acquisition of the lock,
// so that moving a configuration between them is one step for other cld and old CLI processes.
// It is UpdateBothWritten without the report of what was written.
func (s *Store) UpdateBoth(ctx context.Context, fn func(d *Doc, p *Profiles) (docChanged, profilesChanged bool, err error)) error {
	_, err := s.UpdateBothWritten(ctx, fn)
	return err
}

// Written says which files an UpdateBothWritten replaced, whether or not it then failed.
type Written struct {
	Doc, Profiles bool
}

// UpdateBothWritten changes both files under one acquisition of the lock, as UpdateBoth
// documents, and reports which of them it replaced, also when it fails: a caller that changed
// something outside the files (the keychain) uses it to undo exactly what the files do not
// record. Both files are re-read under the lock; when either cannot be read nothing is called
// or written. fn reports which of the two it changed; each changed file is replaced atomically.
//
// The two renames are not one atomic step if the process dies between them. They are ordered so
// that a configuration is never in neither file: the profiles file goes first unless the edit
// removes a profile, in which case the config file goes first.
func (s *Store) UpdateBothWritten(ctx context.Context, fn func(d *Doc, p *Profiles) (docChanged, profilesChanged bool, err error)) (Written, error) {
	var w Written
	err := s.locked(ctx, func(dir string) error {
		d, err := s.read()
		if err != nil {
			return err
		}
		p, err := LoadProfiles(s.ProfilesPath())
		if err != nil {
			return err
		}
		before := p.names()
		docChanged, profChanged, err := fn(d, p)
		if err != nil {
			return err
		}
		writeDoc := func() error {
			if !docChanged {
				return nil
			}
			if err := s.write(dir, s.Path, d.Bytes()); err != nil {
				return err
			}
			w.Doc = true
			return nil
		}
		writeProfiles := func() error {
			if !profChanged {
				return nil
			}
			if err := s.write(dir, s.ProfilesPath(), p.Bytes()); err != nil {
				return err
			}
			w.Profiles = true
			return nil
		}
		removes := false
		for n := range before {
			if _, ok := p.profiles[n]; !ok {
				removes = true
				break
			}
		}
		first, second := writeProfiles, writeDoc
		if removes {
			first, second = writeDoc, writeProfiles
		}
		if err := first(); err != nil {
			return err
		}
		return second()
	})
	return w, err
}
