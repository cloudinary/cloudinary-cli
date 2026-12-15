package configcmd

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/interact"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Writing: each action decides first from an unlocked read of both files (so a no-op takes no
// lock and a dry run changes nothing), then writes through Store.UpdateBoth, deciding
// again against the files as re-read under the lock.

// writeStore returns the run's Store with --lock-timeout, clamped to 0..MaxLockTimeoutSeconds
// (check refuses anything else first) so the duration cannot overflow.
func (o *Options) writeStore(rc *runctx.Context) *config.Store {
	s := store(rc)
	secs := min(max(o.LockTimeout, 0), MaxLockTimeoutSeconds)
	s.LockTimeout = time.Duration(secs) * time.Second
	if o.storeHook != nil {
		o.storeHook(s)
	}
	return s
}

// saveDecision is what a save would do to the file as read.
type saveDecision int

const (
	decideNew saveDecision = iota
	decideSame
	decideReplace
	decideBrowserLogin
)

func decideSave(d *config.Doc, name, address string) saveDecision {
	m, ok := d.Get(name)
	switch {
	case !ok:
		return decideNew
	case m.IsString && m.Str == address:
		return decideSame
	case m.IsString && classify(m.Str).typ == TypeOAuth:
		return decideBrowserLogin
	}
	return decideReplace
}

// signInConflict is CONFLICT for a save under the name of a configuration made by cld login:
// an address does not replace a sign-in.
func signInConflict(p *config.Profiles, name string) error {
	if _, ok := p.SignInProfile(name); !ok {
		return nil
	}
	e := clierr.New(clierr.Conflict, "The saved configuration "+name+" is signed in with cld login; cld does not replace it with an address.")
	e.Fix = "Save under another name, or remove it first with cld config -rm " + name + "."
	return e
}

func browserLoginConflict(name string) *clierr.Error {
	e := clierr.New(clierr.Conflict, "The saved configuration "+name+" is a browser sign-in; cld does not replace it.")
	e.Fix = "Save under another name."
	return e
}

func defaultWord(r config.DefaultResult) string {
	switch r {
	case config.DefaultMade:
		return DefaultMade
	case config.DefaultAlready:
		return DefaultAlready
	}
	return DefaultNo
}

func saveRecord(name, cloud, action, dflt, store string) output.Record {
	return output.NewRecord(FieldName,
		output.Field{Name: FieldName, Value: name},
		output.Field{Name: FieldCloudName, Value: cloud},
		output.Field{Name: FieldAction, Value: action},
		output.Field{Name: FieldDefault, Value: dflt},
		output.Field{Name: FieldStore, Value: store},
	)
}

// defaultResult says what a write did to the default, from the effective default before and
// after it (effectiveDefault).
func defaultResult(before, after, name string) config.DefaultResult {
	switch {
	case after != name:
		return config.DefaultNo
	case before == name:
		return config.DefaultAlready
	}
	return config.DefaultMade
}

// saveJob is one save: the configuration, where it is going, and the run.
type saveJob struct {
	o       *Options
	rc      *runctx.Context
	s       *config.Store
	name    string
	address string
	creds   config.Credentials
	env     bool // the environment configures credentials (the old CLI's default rule)
	claim   string
}

// fileAddress is the address a save to the old config file writes: the address, with the
// claim link as its claim_url option for a claimable cloud (as the old CLI saves one).
func (j *saveJob) fileAddress() string {
	if j.claim == "" {
		return j.address
	}
	return withOption(j.address, "claim_url", j.claim)
}

// withOption returns address with the option key set to value, the query re-encoded. An
// address that does not parse is returned unchanged (parseAddress accepted it already).
func withOption(address, key, value string) string {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil {
		return address
	}
	q := u.Query()
	q.Set(key, value)
	u.RawQuery = q.Encode()
	return u.String()
}

// prior is what a save already did before it changed its store: a keychain save that falls
// back to the file has already asked for confirmation and checked the credentials.
type prior struct{ confirmed, checked bool }

// save is -n NAME ADDRESS and -url ADDRESS. The store is --store; with none, a name already
// saved stays in its store (moving one is an explicit --store, spec Assumptions), and a new name
// goes to the keychain when one is usable (rc.KeychainUsable, which never calls it) and to the
// old config file otherwise, with the fallback warning.
func (o *Options) save(rc *runctx.Context, args []string) (output.Result, error) {
	name, address := "", o.FromURL
	if o.NewSet {
		name, address = o.splitNew(args)
		if address == "" {
			return output.Result{}, usage("-n needs a name and an address.",
				"Pass both: cld config -n <name> "+config.URLShape+".")
		}
		if err := config.ValidNewName(name); err != nil {
			return output.Result{}, err
		}
	}
	creds, err := parseAddress(address)
	if err != nil {
		return output.Result{}, err
	}
	rc.DeclareSecret(creds.APISecret)
	rc.DeclareSecret(base64.StdEncoding.EncodeToString([]byte(creds.APIKey + ":" + creds.APISecret)))
	if name == "" {
		name = creds.CloudName
		if err := config.ValidNewName(name); err != nil {
			return output.Result{}, err
		}
	}
	j := &saveJob{o: o, rc: rc, s: o.writeStore(rc), name: name, address: address, creds: creds,
		env: config.EnvConfigured(rc.Getenv), claim: o.claim}
	v, err := readView(j.s, false)
	if err != nil {
		return output.Result{}, err
	}
	if err := signInConflict(v.p, name); err != nil {
		return output.Result{}, err
	}
	where := storeOf(v.d, v.p, name)
	target, isNew := o.Store, where == ""
	switch {
	case o.StoreSet:
	case !isNew:
		target = where
	case rc.KeychainUsable():
		target = StoreKeychain
	default:
		target = StoreFile
	}
	if target == StoreKeychain {
		if err := keychainLimits(name, creds.APISecret); err != nil {
			return output.Result{}, err
		}
		if o.claim != "" {
			if err := keychainLimits(config.ClaimEntry(name), o.claim); err != nil {
				return output.Result{}, err
			}
		}
		if !rc.KeychainUsable() {
			// Asked for (--store keychain), or the name is a keychain configuration already:
			// saving it in the file would move it, which needs --store file.
			return output.Result{}, keychainSaveError(rc.Context(), j.s.Path, keychain.ErrUnavailable)
		}
		return j.toKeychain(!o.StoreSet && isNew)
	}
	var warnings []string
	if !o.StoreSet && isNew {
		warnings = []string{fallbackWarning(j.s.Path, rc.Options.DryRun)}
	}
	return j.toFile(warnings, prior{})
}

// toFile saves the whole address in the old config file, as the old CLI does. A configuration
// of the same name saved in the keychain is moved: its record is removed in the same locked
// write, and its keychain entry is deleted after it.
func (j *saveJob) toFile(warnings []string, done prior) (output.Result, error) {
	o, rc, s, name, address, cloud := j.o, j.rc, j.s, j.name, j.fileAddress(), j.creds.CloudName
	v, err := readView(s, false)
	if err != nil {
		return output.Result{}, err
	}
	d, p := v.d, v.p
	_, inKeychain := p.Get(name)
	decision := decideSave(d, name, address)
	switch {
	case decision == decideBrowserLogin:
		return output.Result{}, browserLoginConflict(name)
	case decision == decideSame && !inKeychain:
		// Nothing is saved, so there is no fallback to report: the secret was already there.
		return o.saveSame(rc, s, d, p, name, cloud, address)
	}
	replace := decision != decideNew || inKeychain
	if rc.Options.DryRun {
		before := effectiveDefault(d, p)
		applyFileSave(d, p, name, address, o.SetDefault, j.env) // d and p are never written
		dflt := defaultResult(before, effectiveDefault(d, p), name)
		action := ActionWouldSave
		if replace {
			action = ActionWouldReplace
		}
		res := output.Object(saveRecord(name, cloud, action, defaultWord(dflt), StoreFile))
		res.DryRun = true
		res.Outcome = saveOutcome(name, cloud, action, dflt, StoreFile)
		res.Warnings = warnings
		return res, nil
	}
	if replace && !done.confirmed {
		ok, err := interact.Confirm(rc, "Replace the saved configuration "+name+"?")
		if err != nil {
			return output.Result{}, err
		}
		if !ok {
			res := output.Object(saveRecord(name, cloud, ActionUnchanged, currentDefault(d, p, name), storeOf(d, p, name)))
			res.Outcome = "Nothing saved; " + name + " was left as it was."
			return res, nil
		}
	}
	if !o.NoCheck && !done.checked {
		if err := check(rc, j.creds); err != nil {
			return output.Result{}, err
		}
	}
	if o.beforeWrite != nil && !done.checked {
		o.beforeWrite()
	}
	action, dflt, moved := ActionSaved, config.DefaultNo, false
	err = s.UpdateBoth(rc.Context(), func(d *config.Doc, p *config.Profiles) (bool, bool, error) {
		if err := signInConflict(p, name); err != nil {
			return false, false, err
		}
		_, inK := p.Get(name)
		before := effectiveDefault(d, p)
		switch dec := decideSave(d, name, address); {
		case dec == decideBrowserLogin:
			return false, false, browserLoginConflict(name)
		case dec == decideSame && !inK:
			action, dflt = ActionUnchanged, defaultResult(before, before, name)
			if o.SetDefault && before != name {
				dflt = config.DefaultMade
				return setFileDefault(d, p, name)
			}
			return false, false, nil
		case (dec == decideReplace || inK) && !replace && (!rc.Options.Yes || o.newOnly):
			// The name appeared, in either store, after the unlocked read. --yes is consent to
			// replace it; without --yes nobody was asked, so nothing is written.
			e := clierr.New(clierr.Usage, "Another process saved "+name+", with another address, while this one was being checked; nothing was written.")
			e.Fix = "Run the command again: it asks before replacing " + name + "; off a terminal, pass --yes to replace it."
			return false, false, e
		case dec == decideReplace || inK:
			action = ActionReplaced
		default:
			action = ActionSaved
		}
		profChanged := applyFileSave(d, p, name, address, o.SetDefault, j.env)
		moved = inK
		dflt = defaultResult(before, effectiveDefault(d, p), name)
		return true, profChanged, nil
	})
	if err != nil {
		return output.Result{}, err
	}
	if moved {
		warnings = append(warnings, deleteSecret(rc, name)...)
	}
	res := output.Object(saveRecord(name, cloud, action, defaultWord(dflt), StoreFile))
	res.Outcome = saveOutcome(name, cloud, action, dflt, StoreFile)
	if action != ActionUnchanged {
		res.Warnings = warnings
	}
	if dflt == config.DefaultNo && action != ActionUnchanged {
		res.Tips = []string{"Use it with --profile " + name + ", or make it the default with cld config -d " + name + "."}
	}
	return res, nil
}

// applyFileSave saves name with address in the old config file d, removing a record of the
// same name from p, with the default rules: --set-default makes it the
// old file's default and clears p's; a configuration that was the default stays the default
// in its new place; and the old CLI's rule (the only configuration, no default, nothing in the
// environment) applies with the keychain configurations counted as configurations, and never to
// a move. It reports whether p changed.
func applyFileSave(d *config.Doc, p *config.Profiles, name, address string, setDefault, env bool) (profChanged bool) {
	if p.Default() == name {
		setDefault = true
	}
	moved := p.RemoveProfile(name)
	profChanged = moved
	others := len(p.Names()) > 0
	d.SaveConfig(name, address, setDefault, env || others || moved)
	if setDefault && p.ClearDefault() {
		profChanged = true
	}
	return profChanged
}

// setFileDefault makes the old file's configuration name the default: the old file's default
// set, cld-profiles.json's cleared. It reports which changed.
func setFileDefault(d *config.Doc, p *config.Profiles, name string) (docChanged, profChanged bool, err error) {
	profChanged = p.ClearDefault()
	if d.Default() != name {
		d.SetDefault(name)
		docChanged = true
	}
	return docChanged, profChanged, nil
}

// keychainOutcome is what happened to the keychain during a save, for undoing it.
type keychainOutcome struct {
	set       bool   // Set was called (whatever it returned)
	setErr    error  // what Set returned
	wasRecord bool   // cld-profiles.json named the name, read under the lock: a replacement
	hadOld    bool   // the name held a secret before, read under the lock
	old       string // that secret
	claimSet  bool   // the claim link's entry was set (whatever it returned)
}

// toKeychain saves the secret in the keychain and records the name and the address without its
// secret in cld-profiles.json, all under the config lock: both files are re-read under it, the
// secret already stored under the name (if the name is a keychain configuration) is read, the
// new one is stored and read back (Guard), then the files are written. A configuration of the
// same name in the old config file is moved: removed from it in the same locked write.
//
// Every keychain call of the command shares one deadline of keychain.Limit (rc.KeychainStore),
// so a save never waits on the keychain longer than that. When anything fails after the new
// secret may have been stored and before cld-profiles.json named it, a cancelled run included,
// the keychain is put back as it was: the previous secret restored, or the new entry deleted
// when there was none (undoKeychain). Once cld-profiles.json names it, the entry is never
// deleted. When fallback is set (no --store, a new name), a keychain that is absent, fails
// or does not answer makes the save go to the old file instead, with a warning.
//
// The same secret-less address and the same secret, read once and compared in constant time, is
// a save that changes nothing: no confirmation, no write.
func (j *saveJob) toKeychain(fallback bool) (output.Result, error) {
	o, rc, s, name, cloud := j.o, j.rc, j.s, j.name, j.creds.CloudName
	secretless, ok := config.SecretlessAddress(j.address)
	if !ok {
		return output.Result{}, usage("The address to save is not a cloudinary:// address with an API key and secret.",
			"Pass the address in the form "+config.URLShape+", from the console's API Keys page.")
	}
	v, err := readView(s, false)
	if err != nil {
		return output.Result{}, err
	}
	d, p := v.d, v.p
	if fileBrowserLogin(d, name) {
		return output.Result{}, browserLoginConflict(name)
	}
	where := storeOf(d, p, name)
	replace := where != ""
	if prof, inK := p.Get(name); inK && prof.Address == secretless && !rc.Options.DryRun {
		same, err := j.sameSecret()
		if err != nil {
			return output.Result{}, err
		}
		if same {
			return j.keychainSame(d, p, secretless)
		}
	}
	if rc.Options.DryRun {
		before := effectiveDefault(d, p)
		if _, err := applyKeychainSave(d, p, name, secretless, o.SetDefault, j.env); err != nil { // never written
			return output.Result{}, err
		}
		dflt := defaultResult(before, effectiveDefault(d, p), name)
		action := ActionWouldSave
		if replace {
			action = ActionWouldReplace
		}
		res := output.Object(saveRecord(name, cloud, action, defaultWord(dflt), StoreKeychain))
		res.DryRun = true
		res.Outcome = saveOutcome(name, cloud, action, dflt, StoreKeychain)
		res.Warnings = secretOptionsWarning(j.address, s.ProfilesPath())
		return res, nil
	}
	if replace {
		ok, err := interact.Confirm(rc, "Replace the saved configuration "+name+"?")
		if err != nil {
			return output.Result{}, err
		}
		if !ok {
			res := output.Object(saveRecord(name, cloud, ActionUnchanged, currentDefault(d, p, name), where))
			res.Outcome = "Nothing saved; " + name + " was left as it was."
			return res, nil
		}
	}
	if !o.NoCheck {
		if err := check(rc, j.creds); err != nil {
			return output.Result{}, err
		}
	}
	if o.beforeWrite != nil {
		o.beforeWrite()
	}

	store := rc.KeychainStore()
	var out keychainOutcome
	errSetFailed := errors.New("set failed")
	action, dflt := ActionSaved, config.DefaultNo
	written, err := s.UpdateBothWritten(rc.Context(), func(d *config.Doc, p *config.Profiles) (bool, bool, error) {
		if fileBrowserLogin(d, name) {
			return false, false, browserLoginConflict(name)
		}
		if err := signInConflict(p, name); err != nil {
			return false, false, err
		}
		now := storeOf(d, p, name)
		if now != "" {
			if !replace && (!rc.Options.Yes || o.newOnly) {
				e := clierr.New(clierr.Usage, "Another process saved "+name+" while this one was being checked; nothing was written.")
				e.Fix = "Run the command again: it asks before replacing " + name + "; off a terminal, pass --yes to replace it."
				return false, false, e
			}
			action = ActionReplaced
		}
		if now == StoreKeychain {
			out.wasRecord = true
			old, err := store.Get(rc.Context(), name)
			switch {
			case err == nil:
				rc.DeclareSecret(old)
				out.hadOld, out.old = true, old
			case errors.Is(err, keychain.ErrNotFound):
			default:
				// The secret there cannot be read, so it could not be put back: change nothing.
				return false, false, keychainSaveError(rc.Context(), s.Path, err)
			}
		}
		out.set = true
		if out.setErr = store.Set(rc.Context(), name, j.creds.APISecret); out.setErr != nil {
			return false, false, errSetFailed
		}
		if j.claim != "" {
			// The claim link goes beside the secret, under the same lock and deadline. When it
			// cannot be stored, the secret is put back at once and the save fails as a failed
			// Set does: it may then fall back to the file, which holds both.
			out.claimSet = true
			if err := store.Set(rc.Context(), config.ClaimEntry(name), j.claim); err != nil {
				j.undoKeychain(out)
				out.set, out.claimSet, out.setErr = false, false, err
				return false, false, errSetFailed
			}
		}
		before := effectiveDefault(d, p)
		docChanged, err := applyKeychainSave(d, p, name, secretless, o.SetDefault, j.env)
		if err != nil {
			return false, false, err
		}
		dflt = defaultResult(before, effectiveDefault(d, p), name)
		return docChanged, true, nil
	})
	if errors.Is(err, errSetFailed) {
		return j.keychainSetFailed(out, fallback)
	}
	if err != nil {
		if out.set && !written.Profiles {
			// cld-profiles.json does not name the new secret: put the keychain back.
			err = withNote(rc.Context(), err, j.undoKeychain(out))
		}
		return output.Result{}, err
	}
	res := output.Object(saveRecord(name, cloud, action, defaultWord(dflt), StoreKeychain))
	res.Outcome = saveOutcome(name, cloud, action, dflt, StoreKeychain)
	res.Warnings = secretOptionsWarning(j.address, s.ProfilesPath())
	if dflt == config.DefaultNo {
		res.Tips = []string{"Use it with --profile " + name + ", or make it the default with cld config -d " + name + "."}
	}
	return res, nil
}

// sameSecret reports whether the keychain holds this save's secret under its name: one Get,
// compared in constant time. A keychain that cannot say is not the same, except one that does
// not answer, which is TIMEOUT: nothing could be saved there either.
func (j *saveJob) sameSecret() (bool, error) {
	got, err := j.rc.KeychainStore().Get(j.rc.Context(), j.name)
	if err == nil {
		j.rc.DeclareSecret(got)
		return subtle.ConstantTimeCompare([]byte(got), []byte(j.creds.APISecret)) == 1, nil
	}
	if j.rc.KeychainTimedOut() || j.rc.Context().Err() != nil {
		return false, keychainSaveError(j.rc.Context(), j.s.Path, keychain.ErrTimeout)
	}
	return false, nil
}

// keychainSame is a save to the keychain of what a keychain configuration already holds:
// nothing to check or write, unless --set-default makes it the default.
func (j *saveJob) keychainSame(d *config.Doc, p *config.Profiles, secretless string) (output.Result, error) {
	o, rc, name, cloud := j.o, j.rc, j.name, j.creds.CloudName
	before := effectiveDefault(d, p)
	dflt := defaultResult(before, before, name)
	if o.SetDefault && dflt != config.DefaultAlready {
		dflt = config.DefaultMade
		err := j.s.UpdateProfiles(rc.Context(), func(p *config.Profiles) (bool, error) {
			if prof, ok := p.Get(name); !ok || prof.Address != secretless {
				e := clierr.New(clierr.Usage, "The saved configuration "+name+" was changed by another process; nothing was written.")
				e.Fix = "Run the command again."
				return false, e
			}
			if p.Default() == name {
				dflt = config.DefaultAlready
				return false, nil
			}
			return p.SetDefault(name), nil
		})
		if err != nil {
			return output.Result{}, err
		}
	}
	res := output.Object(saveRecord(name, cloud, ActionUnchanged, defaultWord(dflt), StoreKeychain))
	res.Outcome = saveOutcome(name, cloud, ActionUnchanged, dflt, StoreKeychain)
	return res, nil
}

// keychainSetFailed ends a save whose Set failed, under the lock, with no file written. A
// read-back that differs leaves a wrong value, and a run cancelled during Set may have left the
// new one: both are undone. A new name with no --store falls back to the file when the keychain
// is absent, failed or did not answer. A replacement that timed out may or may not have
// replaced the secret, which only saving it again settles.
func (j *saveJob) keychainSetFailed(out keychainOutcome, fallback bool) (output.Result, error) {
	rc, s, name := j.rc, j.s, j.name
	err := out.setErr
	if rc.Context().Err() != nil {
		return output.Result{}, withNote(rc.Context(), rc.Context().Err(), j.undoKeychain(out))
	}
	timedOut := errors.Is(err, keychain.ErrTimeout) || errors.Is(err, context.DeadlineExceeded)
	if errors.Is(err, keychain.ErrMismatch) {
		e := clierr.New(clierr.IO, "The secret read back from the keychain differs from the one saved; nothing was saved.")
		if note := j.undoKeychain(out); note != "" {
			e.Message += " " + note
		}
		e.Fix = "Run again, or pass --store file."
		return output.Result{}, e
	}
	if fallback && (timedOut || fallsBack(err)) {
		warnings := []string{fallbackWarningFor(err, timedOut, s.Path)}
		if timedOut {
			warnings = append(warnings, mayRemain(rc, name, "the keychain did not answer, and may still store it"))
		}
		return j.toFile(warnings, prior{confirmed: true, checked: true})
	}
	if timedOut && out.wasRecord {
		// cld-profiles.json names the entry: it may hold the new secret or the old one, and
		// deleting it would break a configuration that may still work.
		e := clierr.New(clierr.Timeout, "The keychain did not answer within "+keychain.Limit.String()+
			"; the secret of "+name+" may or may not have been replaced.")
		e.Fix = "Unlock the keychain, then save " + name + " again (cld config -n " + name + " <address> --yes) to be sure."
		return output.Result{}, e
	}
	if timedOut {
		err = keychain.ErrTimeout
	}
	e := keychainSaveError(rc.Context(), s.Path, err)
	var ce *clierr.Error
	if timedOut && errors.As(e, &ce) {
		ce.Message += " " + mayRemain(rc, name, "the keychain may still store it")
	}
	return output.Result{}, e
}

// undoKeychain puts the keychain back as it was before this save stored a secret: the previous
// secret restored, or the entry deleted when there was none. It returns a sentence saying what
// the keychain now holds: that the previous secret was put back, or what it may still hold
// when the undo failed; "" when a new entry was deleted (or never made).
//
// The undo runs even when the run was cancelled: under context.WithoutCancel, with a limit of
// keychain.Limit of its own (and within the command's shared keychain deadline). After a
// timeout in the run the keychain fails at once (rc.KeychainStore), so nothing is called and
// nothing waits.
func (j *saveJob) undoKeychain(out keychainOutcome) string {
	rc, name := j.rc, j.name
	ctx := rc.Context()
	if ctx.Err() != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), keychain.Limit)
		defer cancel()
	}
	if out.claimSet {
		// A claim link left behind gives nothing a working configuration depends on, so a
		// failure to delete it is not reported (the link itself is sensitive: whoever opens
		// it can take the cloud).
		_ = rc.KeychainStore().Delete(ctx, config.ClaimEntry(name))
	}
	var err error
	if out.hadOld {
		err = rc.KeychainStore().Set(ctx, name, out.old)
	} else if err = rc.KeychainStore().Delete(ctx, name); errors.Is(err, keychain.ErrNotFound) {
		err = nil
	}
	switch {
	case err == nil && out.hadOld:
		return "The previous secret of " + name + " was put back."
	case err == nil:
		return ""
	case out.hadOld:
		return "The previous secret of " + name + " may not have been put back in the keychain: save " + name +
			" again (cld config -n " + name + " <address> --yes)."
	}
	why := "it could not be deleted"
	if errors.Is(err, keychain.ErrTimeout) || errors.Is(err, context.DeadlineExceeded) {
		why = "the keychain did not answer"
	}
	return mayRemain(rc, name, why)
}

// withNote adds note, what undoKeychain said, to the error of a failed save, whatever its kind:
// a *clierr.Error gets it in its message; a cancelled run becomes CANCELLED carrying it; any
// other error becomes the INTERNAL error the runner would make of it, carrying it.
func withNote(ctx context.Context, err error, note string) error {
	var e *clierr.Error
	if errors.As(err, &e) {
		if note != "" {
			e.Message += " " + note
		}
		return err
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		msg := "The run was cancelled; nothing was saved."
		if note != "" {
			msg += " " + note
		}
		return clierr.New(clierr.Cancelled, msg)
	}
	msg := err.Error()
	if note != "" {
		msg += " " + note
	}
	return clierr.New(clierr.Internal, msg)
}

// applyKeychainSave records name with the address without its secret in p, removing a
// configuration of the same name from the old config file d, with the default rules:
// --set-default makes it p's default and leaves the old file's as it is; a
// configuration that was the default stays the default in its new place (the old file's
// default, when it named it, is cleared); and the first configuration saved, with none of either
// kind, no default and nothing in the environment, becomes the default (never on a move or a
// replacement). It reports whether d changed.
func applyKeychainSave(d *config.Doc, p *config.Profiles, name, secretless string, setDefault, env bool) (docChanged bool, err error) {
	wasDefault := effectiveDefault(d, p) == name
	_, existed := p.Get(name)
	if _, ok := savedMember(d, name); ok {
		if stored, set := d.StoredDefault(); set && stored == name {
			d.ClearDefault()
		}
		d.Remove(name)
		docChanged, existed = true, true
	}
	if err := p.SetProfile(name, config.Profile{Address: secretless, Store: config.StoreKeychain}); err != nil {
		return false, err
	}
	first := !existed && p.Default() == "" && d.Default() == "" && len(d.Names()) == 0 && len(p.Names()) == 1 && !env
	if setDefault || wasDefault || first {
		p.SetDefault(name)
	}
	return docChanged, nil
}

// fileBrowserLogin reports whether the old config file holds name as a browser sign-in, which
// cld does not replace.
func fileBrowserLogin(d *config.Doc, name string) bool {
	m, ok := savedMember(d, name)
	return ok && m.IsString && classify(m.Str).typ == TypeOAuth
}

// saveSame is a save to the file of the address a name already holds there: nothing to check
// or write, unless --set-default makes it the default.
func (o *Options) saveSame(rc *runctx.Context, s *config.Store, d *config.Doc, p *config.Profiles, name, cloud, address string) (output.Result, error) {
	before := effectiveDefault(d, p)
	dflt := defaultResult(before, before, name)
	if o.SetDefault && dflt != config.DefaultAlready {
		dflt = config.DefaultMade
		if !rc.Options.DryRun {
			err := s.UpdateBoth(rc.Context(), func(d *config.Doc, p *config.Profiles) (bool, bool, error) {
				_, inK := p.Get(name)
				switch decideSave(d, name, address) {
				case decideNew, decideReplace:
					inK = true
				case decideBrowserLogin:
					return false, false, browserLoginConflict(name)
				}
				if inK {
					e := clierr.New(clierr.Usage, "The saved configuration "+name+" was changed by another process; nothing was written.")
					e.Fix = "Run the command again."
					return false, false, e
				}
				if effectiveDefault(d, p) == name {
					dflt = config.DefaultAlready
					return false, false, nil
				}
				return setFileDefault(d, p, name)
			})
			if err != nil {
				return output.Result{}, err
			}
		}
	}
	res := output.Object(saveRecord(name, cloud, ActionUnchanged, defaultWord(dflt), StoreFile))
	res.DryRun = rc.Options.DryRun
	res.Outcome = saveOutcome(name, cloud, ActionUnchanged, dflt, StoreFile)
	return res, nil
}

// currentDefault is the default field of a save that changed nothing.
func currentDefault(d *config.Doc, p *config.Profiles, name string) string {
	before := effectiveDefault(d, p)
	return defaultWord(defaultResult(before, before, name))
}

func saveOutcome(name, cloud, action string, dflt config.DefaultResult, store string) string {
	where := ""
	if store == StoreKeychain {
		where = ", with the secret in the keychain"
	}
	var head string
	switch action {
	case ActionSaved:
		head = "Saved " + cloud + " as " + name + where
	case ActionReplaced:
		head = "Replaced " + name + " with " + cloud + where
	case ActionWouldSave:
		head = "Would save " + cloud + " as " + name + where
	case ActionWouldReplace:
		head = "Would replace " + name + " with " + cloud + where
	default:
		head = name + " already holds this address"
	}
	would := action == ActionWouldSave || action == ActionWouldReplace
	switch {
	case dflt == config.DefaultMade && would:
		return head + "; it would become the default; nothing was written."
	case dflt == config.DefaultMade:
		return head + "; it is now the default."
	case dflt == config.DefaultAlready:
		if would {
			return head + "; it would stay the default; nothing was written."
		}
		return head + "; it is the default."
	case would:
		return head + "; nothing was written."
	case action == ActionUnchanged:
		return head + "; nothing changed."
	}
	return head + "."
}

// parseAddress reads the address to save: a cloudinary:// address with a key and a secret. Any
// other value is USAGE, never echoing it.
func parseAddress(address string) (config.Credentials, error) {
	creds, err := config.ParseURL(address, "")
	if err == nil {
		return creds, nil
	}
	var e *clierr.Error
	if errors.As(err, &e) && e.Code == clierr.Usage {
		e.Message = "The address to save is not a cloudinary:// address with an API key and secret."
		e.Fix = "Pass the address in the form " + config.URLShape + ", from the console's API Keys page."
		return config.Credentials{}, e
	}
	if errors.As(err, &e) && e.Code == clierr.AuthMissing {
		// A browser sign-in address: cld cannot use or save one yet.
		u := clierr.New(clierr.Usage, "The address to save is a browser sign-in, which cld cannot save; it saves API-key addresses only.")
		u.Fix = "Pass an address in the form " + config.URLShape + "."
		return config.Credentials{}, u
	}
	return config.Credentials{}, err
}

// check asks the service whether it accepts creds: one GET /v1_1/<cloud>/ping with the new
// address's key pair, at its own API host, through a client for creds that carries the run's
// options (runctx.ClientFor). The client's warnings (a rate-limit wait) are the run's: the
// runner adds them to the summary line.
func check(rc *runctx.Context, creds config.Credentials) error {
	cl, err := rc.ClientFor(creds)
	if err != nil {
		return err
	}
	seg, err := transport.PathSegment(creds.CloudName, false)
	if err != nil {
		return err
	}
	resp, err := cl.Do(rc.Context(), transport.Request{
		Method:     http.MethodGet,
		Path:       "/v1_1/" + seg + "/ping",
		Auth:       transport.AuthBasic,
		Write:      false,
		Idempotent: true,
	})
	var e *clierr.Error
	if errors.As(err, &e) {
		switch e.Code {
		case clierr.AuthInvalid:
			e.Fix = "Check the API key and secret, or pass --no-check to save without checking."
		case clierr.Network, clierr.Timeout:
			e.Fix += " Or pass --no-check to save without checking."
		}
	}
	if err != nil {
		return err
	}
	var answer struct {
		Status *string `json:"status"`
	}
	if json.Unmarshal(resp.Body, &answer) != nil || answer.Status == nil || *answer.Status != "ok" {
		e := transport.NotJSON(resp.Status)
		if json.Valid(resp.Body) {
			e.Message = fmt.Sprintf("The service answered HTTP %d, but not with {\"status\": \"ok\"}.", resp.Status)
		}
		e.Fix += " Or pass --no-check to save without checking."
		return e
	}
	return nil
}

func removeRecord(name, action, dflt string) output.Record {
	return output.NewRecord(FieldName,
		output.Field{Name: FieldName, Value: name},
		output.Field{Name: FieldAction, Value: action},
		output.Field{Name: FieldDefault, Value: dflt},
	)
}

// removeDefault says what removing name did to the default: before is the default before.
func removeDefault(before, after, name string) string {
	switch {
	case before != name:
		return DefaultUnchangedResult
	case after != "":
		return DefaultMovedPrefix + after
	}
	return DefaultCleared
}

// remove is -rm NAME, in either store. A configuration saved in the keychain loses its record
// first, under the lock, then its keychain entry, by its exact name; an entry that is not there
// is not a failure, and one that cannot be deleted is a warning.
func (o *Options) remove(rc *runctx.Context) (output.Result, error) {
	name := o.Remove
	s := o.writeStore(rc)
	v, err := readView(s, false)
	if err != nil {
		return output.Result{}, err
	}
	d, p := v.d, v.p
	declareMembers(rc, d)
	if storeOf(d, p, name) == "" {
		return output.Result{}, notFound(name, v)
	}
	envConfigured := config.EnvConfigured(rc.Getenv)
	if rc.Options.DryRun {
		before := effectiveDefault(d, p)
		applyRemove(d, p, name, envConfigured) // d and p are never written
		dflt := removeDefault(before, effectiveDefault(d, p), name)
		res := output.Object(removeRecord(name, ActionWouldRemove, dflt))
		res.DryRun = true
		res.Outcome = removeOutcome(name, ActionWouldRemove, dflt)
		return res, nil
	}
	ok, err := interact.Confirm(rc, "Remove the saved configuration "+name+"?")
	if err != nil {
		return output.Result{}, err
	}
	if !ok {
		res := output.Object(removeRecord(name, ActionUnchanged, DefaultUnchangedResult))
		res.Outcome = "Nothing removed; " + name + " was kept."
		return res, nil
	}
	var dflt string
	inKeychain, claimable := false, false
	signedIn, lastOf := false, ""
	err = s.UpdateBoth(rc.Context(), func(d *config.Doc, p *config.Profiles) (bool, bool, error) {
		if storeOf(d, p, name) == "" {
			return false, false, notFound(name, view{d: d, p: p})
		}
		if sp, ok := p.SignInProfile(name); ok {
			// Only this configuration goes; its sign-in stays (cld logout ends it).
			signedIn = true
			_, active := p.SignIn(sp.AccountID)
			if active && len(p.SignInProfilesOf(sp.AccountID)) == 1 {
				lastOf = sp.AccountID
			}
			before := effectiveDefault(d, p)
			p.RemoveProfile(name)
			dflt = removeDefault(before, effectiveDefault(d, p), name)
			return false, true, nil
		}
		if prof, ok := p.Get(name); ok {
			c, err := config.ParseKeychainAddress(prof.Address, "", name)
			// A configuration actually named <name>:claim (saved before such names were
			// refused) owns that entry: it is left alone.
			_, owned := p.Get(config.ClaimEntry(name))
			claimable = err == nil && c.Claimable() && !owned
		}
		before := effectiveDefault(d, p)
		docChanged, profChanged := applyRemove(d, p, name, envConfigured)
		inKeychain = profChanged
		dflt = removeDefault(before, effectiveDefault(d, p), name)
		return docChanged, profChanged, nil
	})
	if err != nil {
		return output.Result{}, err
	}
	res := output.Object(removeRecord(name, ActionRemoved, dflt))
	res.Outcome = removeOutcome(name, ActionRemoved, dflt)
	if signedIn {
		if lastOf != "" {
			res.Warnings = []string{"The sign-in for account " + lastOf + " remains, with its tokens, though no configuration uses it now; end it with cld logout " + lastOf + "."}
		}
		return res, nil
	}
	if inKeychain {
		res.Warnings = deleteSecret(rc, name)
		if claimable {
			// A claimable cloud's claim link (cld init) goes with it. An entry that cannot be
			// deleted is not reported: nothing depends on it.
			_ = rc.KeychainStore().Delete(rc.Context(), config.ClaimEntry(name))
		}
	}
	return res, nil
}

// applyRemove removes name from both stores: from cld-profiles.json (clearing its default when
// it named it) and from the old config file with the old CLI's rules (Doc.RemoveConfig). It
// reports which changed.
func applyRemove(d *config.Doc, p *config.Profiles, name string, envConfigured bool) (docChanged, profChanged bool) {
	profChanged = p.RemoveProfile(name)
	if _, ok := savedMember(d, name); ok {
		docChanged = d.RemoveConfig(name, envConfigured)
	}
	return docChanged, profChanged
}

func removeOutcome(name, action, dflt string) string {
	head := "Removed " + name
	if action == ActionWouldRemove {
		head = "Would remove " + name
	}
	switch {
	case dflt == DefaultCleared && action == ActionWouldRemove:
		head += "; the default would be cleared"
	case dflt == DefaultCleared:
		head += "; the default is cleared"
	case dflt != DefaultUnchangedResult && action == ActionWouldRemove:
		head += "; " + dflt[len(DefaultMovedPrefix):] + " would become the default"
	case dflt != DefaultUnchangedResult:
		head += "; " + dflt[len(DefaultMovedPrefix):] + " is now the default"
	}
	if action == ActionWouldRemove {
		head += "; nothing was written"
	}
	return head + "."
}

func defaultRecord(name, action string) output.Record {
	return output.NewRecord(FieldName,
		output.Field{Name: FieldName, Value: name},
		output.Field{Name: FieldAction, Value: action},
	)
}

// setDefault is -d NAME, in either store: a keychain configuration becomes cld-profiles.json's
// default, leaving the old file's as it is; an old-file configuration becomes the old file's
// default, and cld-profiles.json's is cleared.
func (o *Options) setDefault(rc *runctx.Context) (output.Result, error) {
	name := o.Default
	s := o.writeStore(rc)
	v, err := readView(s, false)
	if err != nil {
		return output.Result{}, err
	}
	d, p := v.d, v.p
	where := storeOf(d, p, name)
	if where == "" {
		return output.Result{}, notFound(name, v)
	}
	if effectiveDefault(d, p) == name && defaultStore(d, p) == where {
		res := output.Object(defaultRecord(name, ActionUnchanged))
		res.DryRun = rc.Options.DryRun
		res.Outcome = name + " is already the default; nothing changed."
		return res, nil
	}
	if rc.Options.DryRun {
		res := output.Object(defaultRecord(name, ActionWouldSetDefault))
		res.DryRun = true
		res.Outcome = "Would make " + name + " the default; nothing was written."
		return res, nil
	}
	action := ActionDefaultSet
	err = s.UpdateBoth(rc.Context(), func(d *config.Doc, p *config.Profiles) (bool, bool, error) {
		where := storeOf(d, p, name)
		switch {
		case where == "":
			return false, false, notFound(name, view{d: d, p: p})
		case effectiveDefault(d, p) == name && defaultStore(d, p) == where:
			action = ActionUnchanged
			return false, false, nil
		case where == StoreKeychain, where == storeSignIn:
			p.SetDefault(name)
			return false, true, nil
		}
		return setFileDefault(d, p, name)
	})
	if err != nil {
		return output.Result{}, err
	}
	res := output.Object(defaultRecord(name, action))
	if action == ActionUnchanged {
		res.Outcome = name + " is already the default; nothing changed."
	} else {
		res.Outcome = name + " is now the default."
	}
	return res, nil
}

// unsetDefault is -ud: it clears both defaults. In the old config file it removes __default__
// whatever it holds, as the old CLI's clear_default_config does: a default naming a
// configuration, one naming a reserved-looking key that exists, and a dangling one naming
// nothing (clearing the default is exactly a write that changes it). A null __default__, or
// none, is no default there. The record's name, its ID, is the default that was (or would be)
// cleared, cld-profiles.json's first, "" when there was none.
func (o *Options) unsetDefault(rc *runctx.Context) (output.Result, error) {
	s := o.writeStore(rc)
	v, err := readView(s, false)
	if err != nil {
		return output.Result{}, err
	}
	cleared := func(d *config.Doc, p *config.Profiles) (string, bool) {
		if name := p.Default(); name != "" {
			return name, true
		}
		return d.StoredDefault()
	}
	before, set := cleared(v.d, v.p)
	if !set {
		res := output.Object(unsetRecord("", ActionUnchanged))
		res.DryRun = rc.Options.DryRun
		res.Outcome = "No default is set; nothing changed."
		return res, nil
	}
	if rc.Options.DryRun {
		res := output.Object(unsetRecord(before, ActionWouldClearDflt))
		res.DryRun = true
		res.Outcome = "Would clear the default, " + before + "; nothing was written."
		return res, nil
	}
	action := ActionDefaultCleared
	err = s.UpdateBoth(rc.Context(), func(d *config.Doc, p *config.Profiles) (bool, bool, error) {
		before, set = cleared(d, p)
		if !set {
			action = ActionUnchanged
			return false, false, nil
		}
		_, docSet := d.StoredDefault()
		profChanged := p.ClearDefault()
		docChanged := docSet && d.ClearDefault()
		return docChanged, profChanged, nil
	})
	if err != nil {
		return output.Result{}, err
	}
	if action == ActionUnchanged {
		res := output.Object(unsetRecord("", action))
		res.Outcome = "No default is set; nothing changed."
		return res, nil
	}
	res := output.Object(unsetRecord(before, action))
	res.Outcome = "Cleared the default, " + before + "; commands now use the environment or --profile."
	return res, nil
}

// unsetRecord is -ud's record: name (its ID) and action.
func unsetRecord(name, action string) output.Record {
	return output.NewRecord(FieldName,
		output.Field{Name: FieldName, Value: name},
		output.Field{Name: FieldAction, Value: action},
	)
}
