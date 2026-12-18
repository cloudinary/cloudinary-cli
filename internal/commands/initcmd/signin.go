package initcmd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/configcmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/login"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/interact"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/signin"
)

// DefaultQuestion asks which configuration a sign-in that saves several makes the default.
const DefaultQuestion = "Which of these should be the default configuration, used when a command names none?"

// SignInFix is the fix of every failed sign-in from cld init: the two other ways in.
const SignInFix = "Run cld init again to sign in again, or choose an API key there (the answer paste) to paste the account's " +
	"CLOUDINARY_URL instead; or run cld init --claimable for a temporary claimable cloud."

// signInWait is how long cld init waits for the browser: cld login's default.
var signInWait = signin.DefaultWait

// signIn connects an account by browser sign-in, running cld login's flow (login.Options.SignIn)
// with --store, and makes what it saves the default: the only configuration, or the one the
// person names when several are saved; --name names that one. Nothing is saved when the
// sign-in fails, and its error keeps its code with SignInFix. It is reached only at a terminal
// that can prompt, with nothing configured, never in a dry run.
func (o *Options) signIn(rc *runctx.Context) (output.Result, error) {
	if o.NameSet {
		if err := login.CheckName(o.Name); err != nil {
			return output.Result{}, err
		}
	}
	lo := &login.Options{Store: o.Store, StoreSet: o.StoreSet, Wait: int(signInWait / time.Second)}
	lo.SetPrepare(o.prepareSignIn)
	out, err := lo.SignIn(rc)
	if err != nil {
		if len(out.Saved) > 0 {
			// Interrupted after the sign-in was saved: cld login's error and warning stand.
			return output.Result{}, err
		}
		return output.Result{}, withSignInFix(err)
	}
	if len(out.Items) == 0 {
		res := output.Object(o.record(rec{action: ActionNone}))
		res.Warnings = out.Warnings
		res.Outcome = "Nothing was chosen, so nothing was saved; the new sign-in was revoked."
		res.Tips = []string{"Run cld init again to sign in or paste an account's CLOUDINARY_URL, or run cld init --claimable for a temporary cloud."}
		return res, nil
	}
	var dflt login.SavedConfig
	for _, s := range out.Saved {
		if s.Default == login.DefaultMade || s.Default == login.DefaultAlready {
			dflt = s
		}
	}
	if dflt.Name == "" && len(out.Saved) > 0 {
		dflt = out.Saved[0] // cannot happen: the prepare hook always names one
	}
	warnings := append([]string(nil), out.Warnings...)
	for _, it := range out.Items {
		if it.Err != nil {
			warnings = append(warnings, "The cloud "+it.Cloud+" was not saved: "+errorText(it.Err))
		}
	}
	r := rec{name: dflt.Name, cloud: dflt.Cloud, action: ActionSignedIn, store: out.Store, dflt: dflt.Default,
		source: config.DefaultSource(dflt.Name)}
	if dflt.Default != configcmd.DefaultMade && dflt.Default != configcmd.DefaultAlready {
		r.source = config.ProfileSource(dflt.Name)
	}
	res := output.Object(o.record(r))
	res.Outcome = fmt.Sprintf("Signed in to account %s and saved %s: %s. The tokens are in %s.", out.Account,
		login.Plural(len(out.Saved), "configuration"), strings.Join(login.SavedNames(out.Saved), ", "), out.Where())
	res.Warnings = warnings
	res.NextActions = nextActions()
	return res, nil
}

// prepareSignIn is the sign-in's prepare hook: it chooses the configuration to make the default
// (the only one, or the one the person picks, first row under the cursor) and gives it --name.
// A cancelled picker returns no clouds: the sign-in is revoked and nothing is saved.
func (o *Options) prepareSignIn(rc *runctx.Context, good []login.Target) ([]login.Target, string, error) {
	i := 0
	if len(good) > 1 {
		rows := make([]interact.Option, len(good))
		for j, t := range good {
			rows[j] = interact.Option{Value: t.Name, Label: t.Name}
		}
		choice, err := interact.Select(rc, interact.Selection{Question: DefaultQuestion, Options: rows, Typed: DefaultQuestion})
		if err != nil {
			return nil, "", err
		}
		if choice == "" {
			return nil, "", nil // the picker cancelled: nothing is saved, as nothing picked
		}
		for j, r := range rows {
			if r.Value == choice {
				i = j
			}
		}
	}
	if o.NameSet && o.Name != good[i].Name {
		for j, t := range good {
			if j != i && t.Name == o.Name {
				e := clierr.New(clierr.Conflict, "The name "+o.Name+" given with --name is also the name of the cloud "+t.Cloud+
					" chosen in this sign-in; nothing was saved.")
				e.Fix = "Pass another --name, or leave it out."
				return nil, "", e
			}
		}
		good[i].Name = o.Name
	}
	return good, good[i].Name, nil
}

// withSignInFix is a failed sign-in's error for cld init: its code and message as cld login has
// them, with SignInFix. An interrupt before anything was saved is CANCELLED.
func withSignInFix(err error) error {
	var ce *clierr.Error
	if !errors.As(err, &ce) {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			e := clierr.New(clierr.Cancelled, "Interrupted by the user; nothing was saved.")
			e.Fix = SignInFix
			return e
		}
		return err
	}
	e := *ce
	e.Fix = SignInFix
	return &e
}

// errorText is an error's message (and fix) for a warning.
func errorText(err error) string {
	var ce *clierr.Error
	if errors.As(err, &ce) {
		return strings.TrimSuffix(ce.Message, ".") + "."
	}
	return "it could not be checked."
}
