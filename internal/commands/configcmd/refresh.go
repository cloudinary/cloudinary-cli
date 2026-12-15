package configcmd

import (
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/signin"
)

// The old token refresh flags, for the sign-ins of cld login:
//
//   - -r/--refresh [NAME] refreshes the sign-in of the configuration NAME (without NAME, the
//     configuration in use) unless its access token is still fresh;
//   - -ra/--refresh-all does it for every sign-in;
//   - -f/--force, with one of them, refreshes a fresh token too.
//
// That is the old CLI's meaning (refresh_config: a fresh token is kept unless --force). The
// refresh goes through the run's sign-in token source (signin.Source.RefreshNow): the same
// sign-in lock, token store and record as a refresh before a request, and a token another
// process stored since is adopted rather than refreshed again. A configuration with an API key
// has nothing to refresh (USAGE); an old CLI sign-in in config.json is refused as everywhere
// (AUTH_MISSING, naming cld login). --dry-run refreshes nothing.

// Refresh actions.
const (
	ActionRefreshed      = "refreshed"
	ActionFresh          = "fresh"
	ActionWouldRefresh   = "would refresh"
	ActionAdopted        = "adopted"
	FieldConfigurations  = "configurations"
	refreshNothingToDoFx = "Only a configuration saved by cld login has a token to refresh; cld config -ls shows each one's type."
)

// refreshFields are the fields of a refresh record, in order.
func refreshFields() []string {
	return []string{FieldName, FieldAccountID, FieldAction, FieldAccessExpiresAt}
}

// refreshAllFields are the fields of each -ra item: the batch's (id is the account), then
// the configurations that use the sign-in, the action and the expiry.
func refreshAllFields() []string {
	return append(output.BatchFields(), FieldConfigurations, FieldAction, FieldAccessExpiresAt)
}

// refreshName resolves the name -r refreshes: the one given, else the saved configuration in
// use.
func (o *Options) refreshName(rc *runctx.Context, v view, args []string) (string, error) {
	if o.RefreshName != "" {
		return o.RefreshName, nil
	}
	if len(args) == 1 {
		return args[0], nil
	}
	sel := selected(rc, v)
	if sel.source != SourceSaved || sel.name == "" {
		return "", usage("No saved configuration is in use, so -r has no sign-in to refresh.",
			"Name one: cld config -r <name>; cld config -ls lists them.")
	}
	return sel.name, nil
}

// refresh is -r [NAME].
func (o *Options) refresh(rc *runctx.Context, args []string) (output.Result, error) {
	v, err := readView(store(rc), true)
	if err != nil {
		return output.Result{}, err
	}
	declareMembers(rc, v.d)
	name, err := o.refreshName(rc, v, args)
	if err != nil {
		return output.Result{}, err
	}
	switch storeOf(v.d, v.p, name) {
	case "":
		return output.Result{}, notFound(name, v)
	case StoreKeychain:
		return output.Result{}, nothingToRefresh(name)
	case StoreFile:
		m, _ := savedMember(v.d, name)
		if memberEntry(m).typ == TypeOAuth {
			return output.Result{}, oldSignIn(name)
		}
		return output.Result{}, nothingToRefresh(name)
	}
	sp, _ := v.p.SignInProfile(name)
	if _, ok := v.p.SignIn(sp.AccountID); !ok {
		e := clierr.New(clierr.AuthMissing, "The sign-in of "+name+" (account "+sp.AccountID+") has ended.")
		e.Fix = "Sign in again with cld login --cloud " + sp.CloudName + "."
		return output.Result{}, e
	}
	action, exp, err := o.refreshAccount(rc, sp)
	if err != nil {
		return output.Result{}, err
	}
	res := output.Object(output.NewRecord(FieldName,
		output.Field{Name: FieldName, Value: name},
		output.Field{Name: FieldAccountID, Value: sp.AccountID},
		output.Field{Name: FieldAction, Value: action},
		output.Field{Name: FieldAccessExpiresAt, Value: exp},
	))
	res.Outcome = refreshOutcome(name, action, exp)
	res.DryRun = rc.Options.DryRun
	res.Warnings = v.warnings()
	return res, nil
}

// refreshAll is -ra: every sign-in, once each, in account order.
func (o *Options) refreshAll(rc *runctx.Context) (output.Result, error) {
	v, err := readView(store(rc), false)
	if err != nil {
		return output.Result{}, err
	}
	var items []output.ItemOutcome
	for _, acct := range v.p.SignInAccounts() {
		names := v.p.SignInProfilesOf(acct)
		sp := config.SignInProfile{AccountID: acct}
		if len(names) > 0 {
			sp, _ = v.p.SignInProfile(names[0])
		}
		action, exp, err := o.refreshAccount(rc, sp)
		item := output.ItemOutcome{ID: acct, OK: err == nil, Fields: []output.Field{
			{Name: FieldConfigurations, Value: strings.Join(names, ",")},
			{Name: FieldAction, Value: action},
			{Name: FieldAccessExpiresAt, Value: exp},
		}}
		if err != nil {
			item.Error = assets.ItemError(err)
		}
		items = append(items, item)
	}
	res := output.Batch(items...)
	res.DryRun = rc.Options.DryRun
	res.Warnings = v.warnings()
	declareMembers(rc, v.d)
	var old []string
	for _, n := range v.d.Names() {
		if m, ok := savedMember(v.d, n); ok && memberEntry(m).typ == TypeOAuth {
			old = append(old, n)
		}
	}
	if len(old) > 0 {
		res.Warnings = append(res.Warnings, "Passed over the old CLI's sign-ins ("+strings.Join(old, ", ")+
			"): cld cannot use or refresh them; sign in again with cld login.")
	}
	switch {
	case len(items) == 0:
		res.Outcome = "No sign-ins to refresh: cld login makes one."
	case rc.Options.DryRun:
		res.Outcome = "Nothing was refreshed."
	case o.Force:
		res.Outcome = "Refreshed every sign-in (-f)."
	default:
		res.Outcome = "Refreshed the sign-ins whose tokens needed it; fresh ones were kept."
	}
	return res, nil
}

// refreshAccount refreshes the sign-in sp uses, or on a dry run says it would.
func (o *Options) refreshAccount(rc *runctx.Context, sp config.SignInProfile) (action, expires string, err error) {
	if rc.Options.DryRun {
		return ActionWouldRefresh, "", nil
	}
	src := rc.SignInSource(config.Credentials{SignIn: sp.AccountID, CloudName: sp.CloudName, APIProxy: sp.APIProxy})
	exp, what, err := src.RefreshNow(rc.Context(), o.Force)
	if err != nil {
		return "", "", err
	}
	switch what {
	case signin.RefreshKept:
		action = ActionFresh
	case signin.RefreshAdopted:
		action = ActionAdopted
	default:
		action = ActionRefreshed
	}
	if !exp.IsZero() {
		expires = exp.UTC().Format(time.RFC3339)
	}
	return action, expires, nil
}

func refreshOutcome(name, action, exp string) string {
	switch action {
	case ActionWouldRefresh:
		return "The sign-in of " + name + " was not refreshed."
	case ActionFresh:
		return "The access token of " + name + " is still fresh (until " + exp + "); nothing was refreshed. -f refreshes it anyway."
	case ActionAdopted:
		return "Another process had just refreshed the sign-in of " + name + "; its token expires at " + exp + "."
	}
	return "Refreshed the sign-in of " + name + "; the new access token expires at " + exp + "."
}

// nothingToRefresh is the error for a configuration with an API key.
func nothingToRefresh(name string) *clierr.Error {
	return usage("The configuration "+name+" uses an API key, not a sign-in; there is no token to refresh.", refreshNothingToDoFx)
}

// oldSignIn is the error for an old CLI sign-in in config.json, which cld cannot use.
func oldSignIn(name string) *clierr.Error {
	e := clierr.New(clierr.AuthMissing, "The configuration "+name+" is a sign-in of the old CLI, which cld cannot use or refresh.")
	e.Fix = "Sign in again with cld login, which saves the clouds of the account as new configurations."
	return e
}
