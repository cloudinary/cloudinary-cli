package configcmd

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// The two stores of saved configurations: the old config
// file (config.Doc), whose entries hold the whole address, and cld-profiles.json
// (config.Profiles), whose entries hold the address without its secret, the secret being in the
// keychain. A name found in both (only by editing the files by hand) is the keychain one, as
// credential resolution reads it.

// view is the two files as one run read them.
type view struct {
	d *config.Doc
	// p is nil when cld-profiles.json could not be read on a read-only action; every read of
	// a nil *config.Profiles is empty.
	p *config.Profiles
	// warning says why p is nil.
	warning string
}

// readView reads both files without a lock. The old config file failing is its error. For a
// read-only action (lenient) cld-profiles.json failing is a warning and an empty set, so the
// old file's configurations can still be listed; for a write it is the error, because the
// write cannot know where a name is.
func readView(s *config.Store, lenient bool) (view, error) {
	d, err := s.Read()
	if err != nil {
		return view{}, err
	}
	p, err := s.ReadProfiles()
	if err != nil {
		if !lenient {
			return view{}, err
		}
		return view{d: d, warning: config.ProfilesSkipped(err)}, nil
	}
	return view{d: d, p: p}, nil
}

// warnings is the view's warning as a result's warnings.
func (v view) warnings() []string {
	if v.warning == "" {
		return nil
	}
	return []string{v.warning}
}

// storeOf returns where the saved configuration name is: StoreKeychain, StoreFile, or "" when
// it is in neither. A file member whose value is not text counts (it can be shown and removed).
func storeOf(d *config.Doc, p *config.Profiles, name string) string {
	if _, ok := p.Get(name); ok {
		return StoreKeychain
	}
	if _, ok := p.SignInProfile(name); ok {
		return storeSignIn
	}
	if _, ok := savedMember(d, name); ok {
		return StoreFile
	}
	return ""
}

// effectiveDefault returns the default a command that names no configuration uses: the one in
// cld-profiles.json, else the old config file's.
func effectiveDefault(d *config.Doc, p *config.Profiles) string {
	if name := p.Default(); name != "" {
		return name
	}
	return d.Default()
}

// defaultStore returns the store of the effective default: StoreKeychain when it comes from
// cld-profiles.json, or from the old file naming a configuration that cld-profiles.json also
// holds (a name in both is the keychain one, as credential resolution reads it), StoreFile for
// the old file's other default, "" when there is none.
func defaultStore(d *config.Doc, p *config.Profiles) string {
	if def := p.Default(); def != "" {
		if _, ok := p.SignInProfile(def); ok {
			return storeSignIn
		}
		return StoreKeychain
	}
	if def := d.Default(); def != "" {
		if _, ok := p.Get(def); ok {
			return StoreKeychain
		}
		return StoreFile
	}
	return ""
}

// allNames returns every saved name: the old file's in file order, then cld-profiles.json's
// sorted, each once.
func allNames(d *config.Doc, p *config.Profiles) []string {
	names := d.Names()
	seen := make(map[string]bool, len(names))
	for _, n := range names {
		seen[n] = true
	}
	for _, n := range p.Names() {
		if !seen[n] {
			names = append(names, n)
		}
	}
	return names
}

// storeSignIn is where storeOf finds a configuration made by cld login: cld-profiles.json's
// signed-in configurations, whose tokens are in the sign-in's own store (shownStore).
const storeSignIn = "signin"

// shownStore is the store field shown for a configuration found in store: a signed-in one shows
// where its sign-in's tokens are (keychain or file).
func shownStore(p *config.Profiles, name, store string) string {
	if store != storeSignIn {
		return store
	}
	sp, _ := p.SignInProfile(name)
	si, _ := p.SignIn(sp.AccountID)
	return si.Store
}

// signInEntry is the entry of a signed-in configuration: type oauth, its cloud, and as options
// the account and when the access token stored last expires (never a token).
func signInEntry(p *config.Profiles, name string) entry {
	sp, _ := p.SignInProfile(name)
	opts := map[string]string{FieldAccountID: sp.AccountID}
	if sp.UploadPrefix != "" {
		opts["upload_prefix"] = sp.UploadPrefix
	}
	si, ok := p.SignIn(sp.AccountID)
	switch {
	case !ok:
		opts[FieldSignIn] = SignInEnded
	case si.ExpiresAt != "":
		opts[FieldAccessExpiresAt] = si.ExpiresAt
		opts[FieldSignIn] = SignInActive
	default:
		opts[FieldSignIn] = SignInActive
	}
	return entry{typ: TypeOAuth, cloud: sp.CloudName, opts: opts, signIn: true}
}

// keychainEntry is the entry of a profile from cld-profiles.json, read from its address
// without the secret; the keychain is not called.
func keychainEntry(name string, prof config.Profile) entry {
	c, err := config.ParseKeychainAddress(prof.Address, "", name)
	if err != nil {
		return entry{typ: TypeUnusable}
	}
	return fromCredentials(c)
}

// keychainLimits checks a name and secret against what the keychain store accepts, before anything
// is called. Only the keychain store has these limits.
func keychainLimits(name, secret string) error {
	if !keychain.ValidName(name) {
		return usage("The name "+name+" cannot name a keychain entry.",
			"Use 1 to 256 bytes of letters, digits, '.', '_', '-', '@' and ':', or pass --store file to save in the config file.")
	}
	if len(secret) > keychain.MaxSecretBytes {
		return usage("The API secret is longer than 2,048 bytes, the most the keychain store accepts.",
			"Check the address, or pass --store file to save it in the config file.")
	}
	return nil
}

// fallbackWarning is the warning of a save that went to the old config file because no
// keychain was usable and none was asked for. dryRun gives the
// same sentence for a save that was only planned.
func fallbackWarning(path string, dryRun bool) string {
	verb := "was saved"
	if dryRun {
		verb = "would be saved"
	}
	return "No keychain is available here, so the secret " + verb + " in " + path +
		". Pass --store file to choose that, or --store keychain to require the keychain."
}

// fallbackWarningFor is the warning of a save that went to the old config file because the
// keychain failed when asked: the contract's sentence when it was unavailable, else one that
// says it could not be used and why, with no text from the system.
func fallbackWarningFor(err error, timedOut bool, path string) string {
	if errors.Is(err, keychain.ErrUnavailable) {
		return fallbackWarning(path, false)
	}
	why := "it refused or failed"
	if timedOut {
		why = "it did not answer"
	}
	return "The keychain could not be used (" + why + "), so the secret was saved in " + path +
		". Pass --store file to choose that, or --store keychain to require the keychain."
}

// mayRemain is the warning that a keychain entry may exist that no file records, and why. It
// names the entry's real account in the run's config directory (rc.KeychainAccount).
func mayRemain(rc *runctx.Context, name, why string) string {
	return "The secret of " + name + " may remain in a keychain: " + why +
		". Delete the entry for service \"" + keychain.Service + "\", account \"" + rc.KeychainAccount(name) + "\" with the system's keychain tool."
}

// secretOptionsWarning is the warning for a keychain save whose address has options other than
// the API secret that look secret (a token, a proxy password): they are recorded as given in
// cld-profiles.json, not in the keychain. It names the options, never their values.
func secretOptionsWarning(address, profilesPath string) []string {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil {
		return nil
	}
	var keys []string
	for k, vs := range u.Query() {
		if strings.EqualFold(k, "api_secret") {
			continue
		}
		hidden := secretOption(k)
		for _, v := range vs {
			if pu, err := url.Parse(v); err == nil && pu.User != nil {
				if _, has := pu.User.Password(); has {
					hidden = true
				}
			}
		}
		if hidden {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	slices.Sort(keys)
	return []string{"The address's options " + strings.Join(keys, ", ") + " hold values that look secret; they are recorded as given in " +
		profilesPath + ", not in the keychain."}
}

// fallsBack reports whether a failed keychain save may fall back to the file when no store
// was asked for: the keychain is absent, locked or silent. A read-back that
// differs (ErrMismatch) never falls back: it is a failure of a keychain that answered.
func fallsBack(err error) bool {
	return errors.Is(err, keychain.ErrUnavailable) || errors.Is(err, keychain.ErrTimeout) || errors.Is(err, keychain.ErrFailed)
}

// keychainSaveError is the error of a failed keychain save, decided
// by sentinel only: the text of err, which may come from the system, is never used. Nothing was
// recorded. A cancelled run returns the context's error.
func keychainSaveError(ctx context.Context, path string, err error) error {
	switch {
	case ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)):
		return ctx.Err()
	case errors.Is(err, keychain.ErrUnavailable):
		e := clierr.New(clierr.IO, "No keychain is available here; nothing was saved.")
		e.Fix = "Pass --store file to save the secret in " + path + "."
		return e
	case errors.Is(err, keychain.ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		e := clierr.New(clierr.Timeout, "The keychain did not answer within "+keychain.Limit.String()+"; nothing was saved.")
		e.Fix = "Unlock the keychain and run again, or pass --store file."
		return e
	case errors.Is(err, keychain.ErrMismatch):
		e := clierr.New(clierr.IO, "The secret read back from the keychain differs from the one saved; nothing was saved.")
		e.Fix = "Run again, or pass --store file."
		return e
	case errors.Is(err, keychain.ErrInvalidName), errors.Is(err, keychain.ErrSecretTooLong), errors.Is(err, keychain.ErrEmptySecret):
		e := clierr.New(clierr.Usage, "The keychain does not accept this name or secret; nothing was saved.")
		e.Fix = "Use a name of letters, digits, '.', '_', '-', '@' and ':' and a secret of at most 2,048 bytes, or pass --store file."
		return e
	}
	e := clierr.New(clierr.IO, "The keychain refused to save the secret; nothing was saved.")
	e.Fix = "Unlock the keychain and run again, or pass --store file."
	return e
}

// deleteSecret deletes the keychain entry of name, by its exact name, and returns a
// warning when it may remain: no entry is not a failure. It is called after the record was
// removed, so the configuration is gone whatever the keychain does. After a keychain timeout in
// the run it calls nothing (the run's keychain fails at once) and warns.
func deleteSecret(rc *runctx.Context, name string) []string {
	err := rc.KeychainStore().Delete(rc.Context(), name)
	if err == nil || errors.Is(err, keychain.ErrNotFound) {
		return nil
	}
	why := "the keychain refused to delete it"
	switch {
	case errors.Is(err, keychain.ErrUnavailable):
		why = "no keychain is available here"
	case errors.Is(err, keychain.ErrTimeout):
		why = "the keychain did not answer"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		why = "the run was cancelled"
	}
	return []string{mayRemain(rc, name, why)}
}
