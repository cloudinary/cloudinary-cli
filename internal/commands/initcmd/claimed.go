package initcmd

import (
	"errors"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/configcmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
)

// markClaimed is cld init --mark-claimed: a person says the claimable cloud of the configuration in
// use (the default, or the one named with --profile) has been claimed, and cld records it the
// way its own check after ClaimedAfter does, with configcmd.MarkClaimed (claimed=true added to
// the saved address, in whichever store holds it; nothing else changes). From then on no
// command warns about it and cld whoami shows claimed: true.
//
// cld cannot ask the service whether the cloud was claimed, so it takes the person's word. It
// creates nothing, asks nothing, and sends nothing that changes the cloud: unless --no-check
// (or --dry-run), it first checks the credentials with one ping, as cld whoami does, so a
// cloud the service has already removed (its own 401 past the expiry) is not recorded as
// claimed, which would hide it from cld init's replacement. Credentials from the environment
// or -c are never changed (USAGE: claimed=true goes in the address itself); credentials that
// are not a claimable cloud are USAGE; a claim already recorded succeeds and says so.
func (o *Options) markClaimed(rc *runctx.Context) (output.Result, error) {
	creds, err := rc.Credentials()
	if err != nil {
		return output.Result{}, claimedCredsError(rc.GOOSName(), err)
	}
	name, saved := config.SavedName(creds.Source)
	dry := rc.Options.DryRun
	r := rec{name: name, cloud: creds.CloudName, action: ActionMarkedClaimed, source: creds.Source}
	if saved {
		r.store, r.dflt = savedPlace(creds, name)
	}
	switch {
	case creds.SignIn != "" || !creds.Claimable():
		label := creds.CloudName + " (from " + creds.Source + ")"
		if saved {
			label = name
		}
		return output.Result{}, usage(label+" is not a claimable cloud, so there is no claim to record; nothing was changed.",
			"Name the claimable cloud's configuration with --profile <name> (cld config lists them), or leave out --mark-claimed.")
	case creds.Claimed():
		// Already recorded, in a saved configuration or in the address itself: nothing to do.
		where := "in " + name
		if !saved {
			where = "in the address from " + creds.Source
		}
		res := output.Object(o.record(r))
		res.DryRun = dry
		res.Outcome = "A claim of " + creds.CloudName + " is already recorded " + where + " (" + config.ClaimedOption +
			"=true); nothing was sent or written."
		return res, nil
	case !saved:
		return output.Result{}, usage("The credentials come from "+creds.Source+", which cld does not change, so the claim cannot be recorded there.",
			"Add the query option "+config.ClaimedOption+"=true to the address itself (?"+config.ClaimedOption+"=true, or &"+config.ClaimedOption+
				"=true after other options), or save it with cld config -n <name> <address> and run cld init --mark-claimed --profile <name>.")
	}
	if dry {
		r.action = ActionWouldMarkClaimed
		res := output.Object(o.record(r))
		res.DryRun = true
		res.Outcome = "Would record in " + name + " that " + creds.CloudName + " has been claimed (" + config.ClaimedOption +
			"=true in its saved address); nothing was sent or written."
		return res, nil
	}
	now := now(rc)
	var warnings []string
	if !o.NoCheck {
		qualifying, err := o.checkCreds(rc, creds)
		if err != nil {
			return output.Result{}, goneError(err, qualifying && creds.Expired(now), creds)
		}
	} else if creds.Expired(now) {
		warnings = append(warnings, "The credentials were not checked (--no-check), and the expiry the service gave, "+creds.ExpiresAt+
			", has passed: unless the cloud was claimed, it has been removed and its credentials no longer work.")
	}
	changed, err := configcmd.MarkClaimed(rc, name)
	if err != nil {
		return output.Result{}, err
	}
	if !changed {
		// Nothing written: another run recorded it meanwhile, or the configuration changed.
		rc.ResetLazy()
		again, err := rc.Credentials()
		if err != nil || savedName(again) != name || !again.Claimed() {
			e := clierr.New(clierr.Conflict, name+" changed while cld init --mark-claimed ran, so nothing was recorded.")
			e.Fix = "Run cld init --mark-claimed again; cld whoami shows which configuration is in use."
			return output.Result{}, e
		}
	}
	res := output.Object(o.record(r))
	res.Outcome = "Recorded that " + creds.CloudName + " has been claimed: " + config.ClaimedOption + "=true was added to " + name +
		"'s saved address, locally only; nothing was sent to change the cloud. Commands no longer warn that it may be removed, " +
		"and cld whoami shows claimed: true."
	tip := "cld cannot confirm a claim: if " + creds.CloudName + " was not in fact claimed, the service still removes it at its expiry"
	switch t, known := creds.Expiry(); {
	case known && !now.Before(t):
		tip = "cld cannot confirm a claim: if " + creds.CloudName + " was not in fact claimed, its expiry (" + creds.ExpiresAt +
			") has passed and the service removes it, so its credentials stop working."
	case creds.ExpiresAt != "":
		tip += " (" + creds.ExpiresAt + "), and its credentials then stop working."
	default:
		tip += ", and its credentials then stop working."
	}
	res.Tips = []string{tip}
	res.Warnings = warnings
	res.NextActions = []output.NextAction{
		{Command: "cld whoami", Kind: output.ActionRun, Description: "Check which credentials are in use."},
	}
	return res, nil
}

// claimedCredsError is the error of --mark-claimed when no credentials resolve: nothing set up, or
// saved configurations with none chosen, are USAGE (it creates nothing, so there is nothing to
// record); any other credentials error is returned as it is.
//
// The names in its fix are written for goos (shellword); when one cannot be written safely there,
// the fix points to cld config -ls instead of listing them.
func claimedCredsError(goos string, err error) error {
	if config.NothingConfigured(err) {
		return usage("No credentials are set up, so there is no claimable cloud to record as claimed; cld init --mark-claimed creates nothing.",
			"Run cld init to set up credentials; once a person has claimed the cloud it creates, run cld init --mark-claimed.")
	}
	if names, ok := config.SavedWithoutDefault(err); ok {
		if len(names) > 3 {
			names = names[:3]
		}
		listed := "cld config -ls lists them"
		if q, ok := quoted(goos, names); ok {
			listed = strings.Join(q, ", ")
		}
		return usage("Configurations are saved, but none is the default, so cld init --mark-claimed cannot tell which one to record.",
			"Name it: cld init --mark-claimed --profile <name> ("+listed+").")
	}
	return err
}

// quoted returns names, each shell-quoted for goos, as a new slice; false when one cannot be
// written safely there (shellword).
func quoted(goos string, names []string) ([]string, bool) {
	out := make([]string, len(names))
	for i, n := range names {
		var ok bool
		if out[i], ok = shellword.Quote(goos, n); !ok {
			return nil, false
		}
	}
	return out, true
}

// goneError is the check's error for --mark-claimed. When gone (the service's own 401 past the
// expiry) the cloud was most likely removed, and the fix says so and that nothing was recorded;
// any other failure is returned as it is.
func goneError(err error, gone bool, creds config.Credentials) error {
	var e *clierr.Error
	if !gone || !errors.As(err, &e) {
		return err
	}
	c := *e
	c.Fix = "The service rejects " + creds.CloudName + " after its expiry (" + creds.ExpiresAt + "): it was most likely not claimed and has been removed, " +
		"so nothing was recorded. If it was claimed, its current credentials are in the Cloudinary console; otherwise run cld init for a new claimable cloud."
	return &c
}

// savedPlace is the store and default columns of the saved configuration name that creds come
// from, as cld init reports an existing one.
func savedPlace(creds config.Credentials, name string) (store, dflt string) {
	store = configcmd.StoreFile
	if creds.Keychain != "" {
		store = configcmd.StoreKeychain
	}
	dflt = configcmd.DefaultNo
	if creds.Source == config.DefaultSource(name) {
		dflt = configcmd.DefaultAlready
	}
	return store, dflt
}

// recordClaimTip is the tip of cld init on a claimable cloud with no record of a claim: how a
// person who has claimed it records that, so commands stop warning.
func recordClaimTip(goos string, creds config.Credentials) string {
	return "cld cannot tell whether this cloud has been claimed. Once a person has claimed it, " + assets.RecordClaimHint(goos, creds) +
		" to record that; commands then stop warning that it may be removed."
}
