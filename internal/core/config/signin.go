package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
)

// Sign-ins made by `cld login`. A sign-in is stored once
// per account and referred to by the configurations that use it:
//
//   - cld-profiles.json gains two top-level members, which an older cld keeps as they are and
//     does not read: "signins", the non-secret record of each signed-in account (client,
//     issuer, scopes, where its tokens are, when its access token expires), and
//     "signin_profiles", the configurations that use one, by name: a cloud and an account.
//     Neither ever holds a token.
//   - The tokens go to the keychain, one entry per account (SignInEntry), or with no usable
//     keychain to cld-tokens.json in the config directory (mode 0600), never to the old CLI's
//     config.json.

// SignInSuffix ends the keychain entry of a sign-in's tokens: <account_id>:signin. No new
// configuration name may end with it (ValidNewName), so the entry is never a configuration's.
const SignInSuffix = ":signin"

// SignInEntry is the keychain entry name of the tokens of the sign-in for account.
func SignInEntry(account string) string { return account + SignInSuffix }

// ValidAccountID reports whether account can name a sign-in: its keychain entry is a valid
// keychain name.
func ValidAccountID(account string) bool {
	return account != "" && keychain.ValidName(SignInEntry(account))
}

// Token stores of a sign-in.
const (
	SignInStoreKeychain = "keychain"
	SignInStoreFile     = "file"
)

// SignIn is the non-secret record of one signed-in account.
type SignIn struct {
	// AccountID names the account; it is the key of the record.
	AccountID string
	// UserID is the token's ext.user_id, as read (never trusted as proof).
	UserID string
	// ClientID is the OAuth client the tokens were issued to; refreshes and revocation use it.
	ClientID string
	// Issuer is the authorization server, such as https://oauth.cloudinary.com.
	Issuer string
	// Scopes are the scopes granted, space-separated.
	Scopes string
	// Store is where the tokens are: SignInStoreKeychain or SignInStoreFile.
	Store string
	// ExpiresAt is when the access token stored last expires (RFC 3339), "" when unknown.
	ExpiresAt string
	// SignedInAt is when the sign-in was made (RFC 3339).
	SignedInAt string
	// ObtainedAt is when the access token stored last was obtained, by the clock of the run
	// that obtained it (RFC 3339); "" when unknown.
	ObtainedAt string

	extra map[string]json.RawMessage
}

// SignInProfile is one configuration that uses a sign-in.
type SignInProfile struct {
	// CloudName is the product environment.
	CloudName string
	// AccountID is the sign-in it uses.
	AccountID string
	// UploadPrefix is the API host, when not the default (the test seam: a loopback address).
	UploadPrefix string
	// APIProxy is api_proxy: the proxy for the API and the authorization server.
	APIProxy string

	extra map[string]json.RawMessage
}

// parseSignIns reads the "signins" and "signin_profiles" members out of top, removing them.
func (p *Profiles) parseSignIns(top map[string]json.RawMessage) error {
	malformed := func(what string) error {
		return profilesError(p.Path, "The profiles file "+p.Path+" has a "+what+" cld cannot read.")
	}
	p.signins = map[string]SignIn{}
	p.signinProfiles = map[string]SignInProfile{}
	if raw, ok := top["signins"]; ok && string(raw) != "null" {
		var entries map[string]map[string]json.RawMessage
		if json.Unmarshal(raw, &entries) != nil {
			return malformed(`"signins" member`)
		}
		for acct, fields := range entries {
			if !ValidAccountID(acct) || fields == nil {
				return malformed("sign-in account")
			}
			si := SignIn{AccountID: acct}
			for k, dst := range map[string]*string{"user_id": &si.UserID, "client_id": &si.ClientID, "issuer": &si.Issuer,
				"scopes": &si.Scopes, "store": &si.Store, "expires_at": &si.ExpiresAt, "signed_in_at": &si.SignedInAt, "obtained_at": &si.ObtainedAt} {
				if v, ok := fields[k]; ok {
					if json.Unmarshal(v, dst) != nil {
						return malformed("sign-in record")
					}
					delete(fields, k)
				}
			}
			if si.ClientID == "" || si.Issuer == "" || (si.Store != SignInStoreKeychain && si.Store != SignInStoreFile) {
				return malformed("sign-in record")
			}
			for k := range fields {
				if strings.Contains(strings.ToLower(k), "token") || strings.EqualFold(k, "api_secret") {
					return profilesError(p.Path, "The profiles file "+p.Path+" has a token or secret in a sign-in record; it never holds one.")
				}
			}
			if len(fields) > 0 {
				si.extra = fields
			}
			p.signins[acct] = si
		}
	}
	if raw, ok := top["signin_profiles"]; ok && string(raw) != "null" {
		var entries map[string]map[string]json.RawMessage
		if json.Unmarshal(raw, &entries) != nil {
			return malformed(`"signin_profiles" member`)
		}
		for name, fields := range entries {
			if !keychain.ValidName(name) || fields == nil {
				return profilesError(p.Path, "The profiles file "+p.Path+" has a configuration name that is not letters, digits, '.', '_', '-', '@' and ':' (at most 256 bytes).")
			}
			if _, dup := p.profiles[name]; dup {
				return profilesError(p.Path, "The profiles file "+p.Path+" has "+quoteName(name)+" both as a configuration and as a signed-in configuration.")
			}
			var sp SignInProfile
			for k, dst := range map[string]*string{"cloud_name": &sp.CloudName, "account_id": &sp.AccountID, "upload_prefix": &sp.UploadPrefix, "api_proxy": &sp.APIProxy} {
				if v, ok := fields[k]; ok {
					if json.Unmarshal(v, dst) != nil {
						return malformed("signed-in configuration")
					}
					delete(fields, k)
				}
			}
			if sp.CloudName == "" || sp.AccountID == "" {
				return malformed("signed-in configuration")
			}
			for k := range fields {
				if strings.Contains(strings.ToLower(k), "token") || strings.EqualFold(k, "api_secret") {
					return profilesError(p.Path, "The profiles file "+p.Path+" has a token or secret in "+quoteName(name)+"; it never holds one.")
				}
			}
			if len(fields) > 0 {
				sp.extra = fields
			}
			p.signinProfiles[name] = sp
		}
	}
	delete(top, "signins")
	delete(top, "signin_profiles")
	return nil
}

// signInsJSON adds the sign-in members to top for Bytes, only when there are any, so a file
// without sign-ins keeps its bytes.
func (p *Profiles) signInsJSON(top map[string]any) {
	if len(p.signins) > 0 {
		out := map[string]map[string]any{}
		for acct, si := range p.signins {
			m := map[string]any{}
			for k, v := range si.extra {
				m[k] = v
			}
			m["client_id"] = si.ClientID
			m["issuer"] = si.Issuer
			m["store"] = si.Store
			for k, v := range map[string]string{"user_id": si.UserID, "scopes": si.Scopes, "expires_at": si.ExpiresAt, "signed_in_at": si.SignedInAt, "obtained_at": si.ObtainedAt} {
				if v != "" {
					m[k] = v
				}
			}
			out[acct] = m
		}
		top["signins"] = out
	}
	if len(p.signinProfiles) > 0 {
		out := map[string]map[string]any{}
		for name, sp := range p.signinProfiles {
			m := map[string]any{}
			for k, v := range sp.extra {
				m[k] = v
			}
			m["cloud_name"] = sp.CloudName
			m["account_id"] = sp.AccountID
			if sp.UploadPrefix != "" {
				m["upload_prefix"] = sp.UploadPrefix
			}
			if sp.APIProxy != "" {
				m["api_proxy"] = sp.APIProxy
			}
			out[name] = m
		}
		top["signin_profiles"] = out
	}
}

// SignIn returns the record of the sign-in for account.
func (p *Profiles) SignIn(account string) (SignIn, bool) {
	if p == nil {
		return SignIn{}, false
	}
	si, ok := p.signins[account]
	return si, ok
}

// SignInAccounts returns the signed-in accounts, sorted.
func (p *Profiles) SignInAccounts() []string {
	if p == nil {
		return nil
	}
	out := make([]string, 0, len(p.signins))
	for a := range p.signins {
		out = append(out, a)
	}
	slices.Sort(out)
	return out
}

// SetSignIn adds or replaces the record of si.AccountID, keeping members this version does not
// know.
func (p *Profiles) SetSignIn(si SignIn) error {
	if !ValidAccountID(si.AccountID) || si.ClientID == "" || si.Issuer == "" ||
		(si.Store != SignInStoreKeychain && si.Store != SignInStoreFile) {
		return clierr.New(clierr.Internal, "an incomplete sign-in record cannot go in "+ProfilesFileName+".")
	}
	if old, ok := p.signins[si.AccountID]; ok && si.extra == nil {
		si.extra = old.extra
	}
	p.signins[si.AccountID] = si
	return nil
}

// RemoveSignIn removes the record of account and every configuration that uses it (clearing
// the default when it named one). It returns the names removed, sorted.
func (p *Profiles) RemoveSignIn(account string) []string {
	delete(p.signins, account)
	names := p.SignInProfilesOf(account)
	for _, n := range names {
		p.RemoveProfile(n)
	}
	return names
}

// SignInProfile returns the signed-in configuration name.
func (p *Profiles) SignInProfile(name string) (SignInProfile, bool) {
	if p == nil {
		return SignInProfile{}, false
	}
	sp, ok := p.signinProfiles[name]
	return sp, ok
}

// SignInProfilesOf returns the names of the configurations that use the sign-in for account,
// sorted.
func (p *Profiles) SignInProfilesOf(account string) []string {
	if p == nil {
		return nil
	}
	var out []string
	for n, sp := range p.signinProfiles {
		if sp.AccountID == account {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return out
}

// SetSignInProfile adds or replaces the signed-in configuration name. A name that is a
// configuration saved in the keychain is refused (CONFLICT); nothing changes.
func (p *Profiles) SetSignInProfile(name string, sp SignInProfile) error {
	if !keychain.ValidName(name) || sp.CloudName == "" || !ValidAccountID(sp.AccountID) {
		return clierr.New(clierr.Internal, "an incomplete signed-in configuration cannot go in "+ProfilesFileName+".")
	}
	if _, ok := p.profiles[name]; ok {
		e := clierr.New(clierr.Conflict, "The name "+name+" is a saved configuration with an API key.")
		e.Fix = "Choose another name with --name, or remove that configuration first with cld config -rm " + name + "."
		return e
	}
	if old, ok := p.signinProfiles[name]; ok && sp.extra == nil {
		sp.extra = old.extra
	}
	p.signinProfiles[name] = sp
	return nil
}

// KeychainNames returns the names of the configurations saved in the keychain (API key and
// secret), sorted: Names without the signed-in configurations.
func (p *Profiles) KeychainNames() []string {
	if p == nil {
		return nil
	}
	names := make([]string, 0, len(p.profiles))
	for n := range p.profiles {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// signInCredentials are the credentials of the signed-in configuration name, from source.
// Their API host is the configuration's upload_prefix, else CLOUDINARY_UPLOAD_PREFIX, else the
// default; the transport refuses to send a token to any host but the default API host and the
// loopback address. Their proxy is the configuration's api_proxy, else CLOUDINARY_API_PROXY,
// as for cld login's check (ProvisioningCredentials); HTTPS_PROXY and the rest apply as for
// any configuration, and a loopback address is never proxied. A configuration whose sign-in
// has ended is AUTH_MISSING.
func signInCredentials(p *Profiles, name, source string, getenv func(string) string) (Credentials, error) {
	sp, _ := p.SignInProfile(name)
	if _, ok := p.SignIn(sp.AccountID); !ok {
		e := clierr.New(clierr.AuthMissing, "The saved configuration "+name+" uses a sign-in that has ended.")
		e.Fix = "Sign in again with cld login --cloud " + sp.CloudName + ", or remove it with cld config -rm " + name + "."
		return Credentials{}, e
	}
	opts := map[string]string{}
	for key, own := range map[string]string{"upload_prefix": sp.UploadPrefix, "api_proxy": sp.APIProxy} {
		if v := strings.TrimSpace(own); v != "" {
			opts[key] = v
		} else if getenv != nil {
			if v := strings.TrimSpace(getenv("CLOUDINARY_" + strings.ToUpper(key))); v != "" {
				opts[key] = v
			}
		}
	}
	c := Credentials{CloudName: sp.CloudName, Source: source, SignIn: sp.AccountID, Options: opts}
	c.applyOptions()
	return c, nil
}

// TokensFileName is the file of sign-in tokens used when no keychain is: cld's own, beside
// config.json, mode 0600. The old CLI never reads it.
const TokensFileName = "cld-tokens.json"

// TokensPath returns the tokens file beside the config file at configPath, or "".
func TokensPath(configPath string) string {
	if configPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(configPath), TokensFileName)
}

// TokensPath returns the tokens file beside the store's config file.
func (s *Store) TokensPath() string { return TokensPath(s.Path) }

// Tokens are the sign-in tokens of the tokens file, by account.
type Tokens struct {
	// Path is the file read.
	Path   string
	tokens map[string]TokenPair
}

// TokenPair is what is stored for one sign-in: the access token (may be empty, when it was too
// long for the keychain) and the refresh token.
type TokenPair struct {
	Access  string `json:"access_token,omitempty"`
	Refresh string `json:"refresh_token"`
}

// LoadTokens reads the tokens file at path: no lock, no write. A missing file is empty. A file
// that cannot be read or parsed is IO naming the file; no error contains a token.
func LoadTokens(path string) (*Tokens, error) {
	t := &Tokens{Path: path, tokens: map[string]TokenPair{}}
	if path == "" {
		return t, nil
	}
	fh, err := openRegular(path)
	if errors.Is(err, fs.ErrNotExist) {
		return t, nil
	}
	bad := func() error {
		e := clierr.New(clierr.IO, "The sign-in tokens file "+path+" could not be read.")
		e.Fix = "Remove " + path + " and sign in again with cld login; cld did not change it."
		return e
	}
	if err != nil {
		return nil, bad()
	}
	defer func() { _ = fh.Close() }()
	data, err := io.ReadAll(io.LimitReader(fh, MaxFileBytes+1))
	if err != nil || len(data) > MaxFileBytes {
		return nil, bad()
	}
	var doc struct {
		Version int                  `json:"version"`
		Tokens  map[string]TokenPair `json:"tokens"`
	}
	if json.Unmarshal(data, &doc) != nil || doc.Version != 1 {
		return nil, bad()
	}
	for k, v := range doc.Tokens {
		t.tokens[k] = v
	}
	return t, nil
}

// Get returns the tokens of account.
func (t *Tokens) Get(account string) (TokenPair, bool) {
	v, ok := t.tokens[account]
	return v, ok
}

// Set stores the tokens of account.
func (t *Tokens) Set(account string, pair TokenPair) { t.tokens[account] = pair }

// Delete removes the tokens of account and reports whether there were any.
func (t *Tokens) Delete(account string) bool {
	_, ok := t.tokens[account]
	delete(t.tokens, account)
	return ok
}

// Len is the number of accounts with tokens.
func (t *Tokens) Len() int { return len(t.tokens) }

// Bytes returns the file's content: sorted keys, two-space indentation, trailing newline.
func (t *Tokens) Bytes() []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(map[string]any{"version": 1, "tokens": t.tokens})
	return buf.Bytes()
}

// Locked gives access to the config directory's files while the config lock is held
// (Store.Locked). Its reads see what other processes wrote before the lock was taken.
type Locked struct {
	s   *Store
	dir string
}

// ReadDoc re-reads the old config file.
func (l *Locked) ReadDoc() (*Doc, error) { return l.s.read() }

// ReadProfiles re-reads cld-profiles.json.
func (l *Locked) ReadProfiles() (*Profiles, error) { return LoadProfiles(l.s.ProfilesPath()) }

// ReadTokens re-reads cld-tokens.json.
func (l *Locked) ReadTokens() (*Tokens, error) { return LoadTokens(l.s.TokensPath()) }

// WriteProfiles replaces cld-profiles.json atomically (mode 0600).
func (l *Locked) WriteProfiles(p *Profiles) error {
	return l.s.write(l.dir, l.s.ProfilesPath(), p.Bytes())
}

// WriteTokens replaces cld-tokens.json atomically (mode 0600), or removes it when it holds no
// tokens.
func (l *Locked) WriteTokens(t *Tokens) error {
	if t.Len() == 0 {
		if err := removeIfExists(l.s.TokensPath()); err != nil {
			return writeError(l.s.TokensPath(), "Could not remove "+l.s.TokensPath()+".")
		}
		return nil
	}
	return l.s.write(l.dir, l.s.TokensPath(), t.Bytes())
}

// Locked takes the config lock (the lock of config.json, which every write of either CLI
// takes), waiting up to LockTimeout, runs fn and releases it on every path.
func (s *Store) Locked(ctx context.Context, fn func(l *Locked) error) error {
	return s.locked(ctx, func(dir string) error { return fn(&Locked{s: s, dir: dir}) })
}

// removeIfExists removes path; a path that does not exist is not an error.
func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// SignInLockPath is the lock file that serialises the refreshes of the sign-in for account:
// cld-signin-<account_id>.lock beside config.json. It is not the config lock, so the config
// lock is held only for the short reads and writes around a refresh, never across its network
// call.
func (s *Store) SignInLockPath(account string) string {
	return filepath.Join(filepath.Dir(s.Path), "cld-signin-"+account+".lock")
}

// LockSignIn takes the sign-in lock of account (SignInLockPath), waiting up to timeout, runs
// fn and releases it on every path. Lock order: a holder of the sign-in lock may take the
// config lock; a holder of the config lock never takes a sign-in lock.
func (s *Store) LockSignIn(ctx context.Context, account string, timeout time.Duration, fn func() error) error {
	if s.Path == "" || !ValidAccountID(account) {
		return clierr.New(clierr.Internal, "no sign-in lock for this account")
	}
	sleep := s.sleep
	if sleep == nil {
		sleep = sleepCtx(ctx)
	}
	release, err := acquireLock(ctx, s.SignInLockPath(account), timeout, sleep)
	if err != nil {
		var ce *clierr.Error
		if errors.As(err, &ce) && ce.Code == clierr.IO {
			e := clierr.New(clierr.IO, "Another CLI process is refreshing or changing the sign-in for account "+account+", and it did not finish in time.")
			e.Fix = "Run the same command again."
			return e
		}
		return err
	}
	defer func() { _ = release() }()
	return fn()
}

// RemoveSignInLock removes the sign-in lock file of account. It is called with that lock held,
// once no sign-in for the account remains. That is safe with the locking primitive: a process
// waiting on the file it opened finds, once it gets the lock, that the file at the path is not
// that file (acquireLock checks), and locks a new one. On Windows an open, locked file cannot be
// removed; the error is ignored, and the release removes it there anyway.
func (s *Store) RemoveSignInLock(account string) {
	if s.Path != "" && ValidAccountID(account) {
		_ = os.Remove(s.SignInLockPath(account))
	}
}

// AllowedIssuer reports whether raw may be an authorization server cld sends a token to:
// https://oauth.cloudinary.com or https://oauth-<letters>.cloudinary.com on the default port,
// or http or https on a loopback address (tests), with no user information, path, query or
// fragment.
func AllowedIssuer(raw string) bool {
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Host == "" || u.Opaque != "" || (u.Path != "" && u.Path != "/") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if loopbackHost(host) {
		return u.Scheme == "http" || u.Scheme == "https"
	}
	if u.Scheme != "https" || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	if host == "oauth.cloudinary.com" {
		return true
	}
	region, ok := strings.CutSuffix(host, ".cloudinary.com")
	if !ok {
		return false
	}
	letters, ok := strings.CutPrefix(region, "oauth-")
	if !ok || letters == "" {
		return false
	}
	for _, c := range letters {
		if c < 'a' || c > 'z' {
			return false
		}
	}
	return true
}

// loopbackHost reports whether host is localhost or a loopback IP address.
func loopbackHost(host string) bool {
	host = strings.Trim(strings.ToLower(host), "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// CheckSignIn returns nil when the sign-in record si may be used: its issuer, where its tokens
// are sent, is one cld signs in with (AllowedIssuer). Otherwise it is AUTH_MISSING naming cld
// login, and nothing may be sent for it.
func CheckSignIn(si SignIn) error {
	if AllowedIssuer(si.Issuer) {
		return nil
	}
	e := clierr.New(clierr.AuthMissing, "The sign-in for account "+si.AccountID+" in "+ProfilesFileName+" names an authorization server cld does not sign in with; it cannot be used, and nothing was sent.")
	e.Fix = "Sign in again with cld login (cld logout " + si.AccountID + " removes this one)."
	return e
}
