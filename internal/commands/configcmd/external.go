package configcmd

import (
	"net/url"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// Saving for another command: Save runs the very path of
// `cld config -n NAME ADDRESS` (the store decision, the keychain under the config lock with the
// previous state put back on failure, the fallback warning, the default rules, the name checks),
// so a configuration saved by cld init is one cld config saved.

// SaveInput is one configuration to save.
type SaveInput struct {
	// Name is the configuration's name; "" uses the address's cloud name (as -url does).
	Name string
	// Address is the whole cloudinary:// address, secret included. Save declares it secret
	// before anything else.
	Address string
	// Store is --store: StoreKeychain, StoreFile, or "" for the default rule (the keychain when
	// usable, else the file with the fallback warning).
	Store string
	// SetDefault is --set-default.
	SetDefault bool
	// NoCheck is --no-check: save without asking the service.
	NoCheck bool
	// Claim is the claim link of a claimable cloud: kept beside the secret in the keychain
	// (config.ClaimEntry), or as the claim_url option of the address in the config file.
	Claim string
	// NewOnly refuses to replace a configuration of the same name, even one that appears
	// while the save runs and even with --yes: a cloud just created never replaces one.
	NewOnly bool
}

// Saved is what Save did, as the result of `cld config -n` says it.
type Saved struct {
	// Name and Cloud are the configuration saved and its cloud.
	Name, Cloud string
	// Action is ActionSaved, ActionReplaced or ActionUnchanged (or, nothing having been
	// saved, ActionUnchanged when a confirmation was declined).
	Action string
	// Default is DefaultMade, DefaultAlready or DefaultNo.
	Default string
	// Store is StoreKeychain or StoreFile.
	Store string
	// Warnings and Tips are the save's own (the fallback warning among them).
	Warnings, Tips []string
	// Outcome is the save's outcome sentence.
	Outcome string
}

// Save saves in as `cld config -n <name> <address>` with the given flags would, with the run's
// --dry-run, --yes and prompts. It never writes to a stream.
func Save(rc *runctx.Context, in SaveInput) (Saved, error) {
	declareAddress(rc, in.Address)
	o := &Options{
		Store: in.Store, StoreSet: in.Store != "",
		SetDefault: in.SetDefault, NoCheck: in.NoCheck,
		LockTimeout: DefaultLockTimeoutSeconds,
		claim:       in.Claim, newOnly: in.NewOnly,
	}
	if in.Name != "" {
		o.New, o.NewSet = in.Name+PairSeparator+in.Address, true
	} else {
		o.FromURL, o.FromURLSet = in.Address, true
	}
	if err := o.check(nil); err != nil {
		return Saved{}, err
	}
	name := in.Name
	if name == "" {
		creds, err := parseAddress(in.Address)
		if err != nil {
			return Saved{}, err
		}
		name = creds.CloudName
	}
	if err := claimOwnedError(rc, name); err != nil {
		return Saved{}, err
	}
	if in.NewOnly {
		if err := CheckNewName(rc, name, in.Store, in.Claim != ""); err != nil {
			return Saved{}, err
		}
	}
	res, err := o.save(rc, nil)
	if err != nil {
		return Saved{}, err
	}
	get := func(name string) string {
		v, _ := res.Object.Get(name)
		s, _ := v.(string)
		return s
	}
	return Saved{
		Name: get(FieldName), Cloud: get(FieldCloudName), Action: get(FieldAction),
		Default: get(FieldDefault), Store: get(FieldStore),
		Warnings: res.Warnings, Tips: res.Tips, Outcome: res.Outcome,
	}, nil
}

// CheckNewName checks, before anything is created, that name can be saved as a new
// configuration with the store asked for (StoreKeychain, StoreFile or "" for the default rule):
// a valid name (config.ValidName, USAGE), not saved in either store (CONFLICT), not refused by
// the keychain when the keychain will be used (its name rule, also for the claim link's entry
// when claim is set: USAGE), and, for --store keychain, a usable keychain (IO). Both files are
// read without a lock; the save decides again under it. The keychain is not called.
func CheckNewName(rc *runctx.Context, name, where string, claim bool) error {
	if err := config.ValidNewName(name); err != nil {
		return err
	}
	if where != "" && where != StoreKeychain && where != StoreFile {
		return usage("--store takes one of two values: keychain or file.", "Pass --store keychain or --store file.")
	}
	s := store(rc)
	v, err := readView(s, false)
	if err != nil {
		return err
	}
	if storeOf(v.d, v.p, name) != "" {
		e := clierr.New(clierr.Conflict, "A configuration named "+name+" is already saved.")
		e.Fix = "Pass --name with another name; cld config -ls lists the saved names."
		return e
	}
	if err := claimOwnedError(rc, name); err != nil {
		return err
	}
	keychainTarget := where == StoreKeychain || (where == "" && rc.KeychainUsable())
	if keychainTarget {
		if !keychain.ValidName(name) || (claim && !keychain.ValidName(config.ClaimEntry(name))) {
			return usage("The name "+name+" cannot name a keychain entry.",
				"Use a --name of letters, digits, '.', '_', '-', '@' and ':' (at most 250 bytes), or pass --store file.")
		}
	}
	return CheckStore(rc, where)
}

// CheckStore refuses --store keychain where no keychain is usable (IO), before anything is
// created. The keychain is not called.
func CheckStore(rc *runctx.Context, where string) error {
	if where == StoreKeychain && !rc.KeychainUsable() {
		e := clierr.New(clierr.IO, "No keychain is available here; nothing was created or saved.")
		e.Fix = "Pass --store file to save the secret in " + store(rc).Path + "."
		return e
	}
	return nil
}

// claimOwnedError refuses a name whose claim link entry belongs to a configuration saved under
// <name>:claim before such names were refused: saving would overwrite its keychain secret.
func claimOwnedError(rc *runctx.Context, name string) error {
	v, err := readView(store(rc), false)
	if err != nil {
		return err
	}
	if storeOf(v.d, v.p, config.ClaimEntry(name)) == "" {
		return nil
	}
	e := clierr.New(clierr.Conflict, "A configuration named "+config.ClaimEntry(name)+" is saved, and "+name+
		"'s claim link would take its keychain entry.")
	e.Fix = "Pass --name with another name, or remove " + config.ClaimEntry(name) + " with cld config -rm " + config.ClaimEntry(name) + "."
	return e
}

// MarkClaimed records in the saved configuration name that its claimable cloud was claimed: the
// option claimed=true is added to its address, in whichever store it is, under the config lock.
// Nothing else changes: the claim link, expires_at and delivery_ips stay, in the files and in
// the keychain. It reports whether it wrote anything (false when the name is gone, or already
// marked).
func MarkClaimed(rc *runctx.Context, name string) (bool, error) {
	s := store(rc)
	s.LockTimeout = DefaultLockTimeoutSeconds * time.Second
	changed := false
	err := s.UpdateBoth(rc.Context(), func(d *config.Doc, p *config.Profiles) (bool, bool, error) {
		if prof, ok := p.Get(name); ok {
			addr, did := withOption2(prof.Address, config.ClaimedOption, "true")
			if !did {
				return false, false, nil
			}
			if err := p.SetProfile(name, config.Profile{Address: addr, Store: config.StoreKeychain}); err != nil {
				return false, false, err
			}
			changed = true
			return false, true, nil
		}
		if m, ok := savedMember(d, name); ok && m.IsString {
			addr, did := withOption2(m.Str, config.ClaimedOption, "true")
			if !did {
				return false, false, nil
			}
			d.Set(name, addr)
			changed = true
			return true, false, nil
		}
		return false, false, nil
	})
	return changed, err
}

// withOption2 returns address with the option key set to value, keeping every other option as
// written, and whether it changed anything.
func withOption2(address, key, value string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil {
		return address, false
	}
	q := u.Query()
	if q.Get(key) == value {
		return address, false
	}
	add := url.QueryEscape(key) + "=" + url.QueryEscape(value)
	if q.Has(key) {
		q.Set(key, value)
		u.RawQuery = q.Encode()
		return u.String(), true
	}
	if u.RawQuery == "" {
		u.RawQuery = add
	} else {
		u.RawQuery += "&" + add
	}
	return u.String(), true
}

// EffectiveDefault is the name of the default configuration commands use (cld-profiles.json's,
// else config.json's), or "" when none is set; both files are read without a lock.
func EffectiveDefault(rc *runctx.Context) (string, error) {
	v, err := readView(store(rc), false)
	if err != nil {
		return "", err
	}
	return effectiveDefault(v.d, v.p), nil
}
