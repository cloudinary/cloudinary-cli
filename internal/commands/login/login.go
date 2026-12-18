// Package login is `cld login` and `cld logout`: signing
// in with a browser for a whole account, saving the chosen clouds as configurations that use
// that one sign-in, and ending a sign-in.
//
// The commands never write to a stream: the sign-in address goes out as the progress event
// login.url, prompts go through internal/core/interact, and the result goes to the runner.
package login

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/whoami"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/interact"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/signin"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Use is the command's name.
const Use = "login"

// Short is the command's one-line summary.
const Short = "Sign in with a browser and save clouds of the account as configurations."

// Long is the text help shown after the summary.
const Long = `A person approves the sign-in in a browser, and the command waits for the browser to
come back to 127.0.0.1 (port 49421, or $CLOUDINARY_OAUTH_REDIRECT_PORT). Each cloud is checked
with the service, then saved as a configuration named after it that uses this one sign-in. The
tokens go to the system keychain when one is usable, else (or with --store file) to
cld-tokens.json in the config directory, never to the old CLI's config.json.

Which clouds: --cloud <name> (repeatable) names them. Without it, the account's environments
are listed after the sign-in: --all saves every one; at a terminal the only one is saved, or
you pick from the list (an arrow-key picker; CLD_PLAIN_PROMPTS=1 asks with a typed prompt
instead). Off a terminal pass --cloud or --all. When every cloud is saved the result is one
sentence; --json prints the saved configurations as data.

Sign-in works with no setup, through Cloudinary's official sign-in client, built in
(CLOUDINARY_OAUTH_CLIENT_ID overrides it).

Off a terminal, cld login never waits unless --no-browser is given: it then prints the sign-in
address (with --json as the event {"event":"login.url","url":...} on stderr) and waits for a
person at this machine to open it. An agent with no person present uses an API key instead:
cld init, or cld config -n <name> <address>.`

// Examples returns example command lines for help, as a new slice.
func Examples() []string {
	// Every example is a dry run: examples are run by the tests, and a real sign-in would open
	// an address on the real authorization server. Long shows the real forms.
	return []string{"cld login --cloud my-cloud --no-browser --dry-run --json", "cld login --all --dry-run", "cld login --cloud prod --cloud dev --dry-run"}
}

// The fields of a login record, in declared order. name is the ID.
const (
	FieldName      = "name"
	FieldCloudName = "cloud_name"
	FieldAccountID = "account_id"
	FieldAction    = "action"
	FieldDefault   = "default"
	FieldStore     = "store"
	FieldExpiresAt = "access_expires_at"
)

// Fields returns the field names of login's records, in order, as a new slice.
func Fields() []string {
	return append(output.BatchFields(), FieldCloudName, FieldAccountID, FieldAction, FieldDefault, FieldStore, FieldExpiresAt)
}

// Actions and default results.
const (
	ActionSaved     = "saved"
	ActionReplaced  = "replaced"
	ActionWouldSave = "would save"
	ActionNotSaved  = "not saved"
	DefaultMade     = "made"
	DefaultAlready  = "already"
	DefaultNo       = "no"
)

// Store names, as --store takes them.
const (
	StoreKeychain = config.SignInStoreKeychain
	StoreFile     = config.SignInStoreFile
)

// Options are the command's own flags.
type Options struct {
	// Clouds is --cloud, repeatable: the clouds to save.
	Clouds []string
	// All is --all: save every environment the account's listing returns.
	All bool
	// Name is --name: the configuration's name, with exactly one --cloud.
	Name string
	// SetDefault is --set-default: make the (first) saved configuration the default.
	SetDefault bool
	// NoBrowser is --no-browser: print the address and wait, without opening a browser. Off a
	// terminal it is what allows the wait at all.
	NoBrowser bool
	// Store is --store: keychain or file.
	Store string
	// StoreSet reports whether --store was given.
	StoreSet bool
	// Wait is --wait, in seconds: how long to wait for the browser.
	Wait int

	// launch opens the address in a browser; nil uses the platform's opener. Tests replace it.
	launch func(url string) error
	// shown, when set, receives the address when it is shown (tests).
	shown func(url string)
	// storeHook, when set, is given the store before it is used (tests: to make a write fail).
	storeHook func(*config.Store)
	// prepare, when set, is SetPrepare's hook.
	prepare func(rc *runctx.Context, good []Target) ([]Target, string, error)
	// defaultName, set by prepare, is the configuration to make the default ("" keeps the rule).
	defaultName string
}

// BindFlags adds the command's flags to fs, bound to o.
func BindFlags(fs *pflag.FlagSet, o *Options) {
	fs.StringArrayVar(&o.Clouds, "cloud", nil, "Save this `cloud` of the account as a configuration; repeatable")
	fs.BoolVar(&o.All, "all", false, "Save every environment of the account (listed after the sign-in)")
	fs.StringVar(&o.Name, "name", "", "Save the configuration under this `name` (with exactly one --cloud)")
	fs.BoolVar(&o.SetDefault, "set-default", false, "Make the saved configuration the default")
	fs.BoolVar(&o.NoBrowser, "no-browser", false, "Print the sign-in address and wait, without opening a browser (allows the wait off a terminal)")
	fs.Var(&storeValue{o: o}, "store", "Where the tokens go: keychain or file (default: keychain when usable)")
	fs.IntVar(&o.Wait, "wait", int(signin.DefaultWait/time.Second), "Wait up to this many `seconds` for the browser to come back")
}

// storeValue is --store, recording that it was given.
type storeValue struct{ o *Options }

func (v *storeValue) String() string { return v.o.Store }
func (v *storeValue) Type() string   { return "where" }
func (v *storeValue) Set(s string) error {
	v.o.Store, v.o.StoreSet = s, true
	return nil
}

// SetLaunch replaces the browser opener (tests in other packages).
func (o *Options) SetLaunch(fn func(string) error) { o.launch = fn }

// SetShown sets a function that receives the sign-in address when it is shown (tests).
func (o *Options) SetShown(fn func(string)) { o.shown = fn }

// usage is a USAGE error with its fix.
func usage(msg, fix string) *clierr.Error {
	e := clierr.New(clierr.Usage, msg)
	e.Fix = fix
	return e
}

// noPersonFix is the fix for a sign-in that cannot wait here.
const noPersonFix = "With a person at this machine to approve it, pass --no-browser: the command prints the sign-in address and waits. Without one, use an API key: cld init, cld config -n <name> <address>, or CLOUDINARY_URL."

// check validates the flags before any work.
func (o *Options) check() error {
	if o.StoreSet && o.Store != StoreKeychain && o.Store != StoreFile {
		return usage("--store takes keychain or file.", "Pass --store keychain or --store file.")
	}
	if o.All && len(o.Clouds) > 0 {
		return usage("--all and --cloud both choose the clouds to save.", "Pass --cloud <name> (once per cloud), or --all, not both.")
	}
	if o.Name != "" && len(o.Clouds) != 1 {
		return usage("--name names one configuration, so it needs exactly one --cloud.", "Pass one --cloud with --name, or leave --name out to name each configuration after its cloud.")
	}
	if o.Wait <= 0 || o.Wait > 3600 {
		return usage("--wait takes a number of seconds from 1 to 3600.", "Pass --wait 300, or leave it out.")
	}
	seen := map[string]bool{}
	for _, c := range o.Clouds {
		if err := checkCloud(c); err != nil {
			return err
		}
		if seen[c] {
			return usage("The cloud "+c+" is named twice.", "Pass each --cloud once.")
		}
		seen[c] = true
	}
	if o.Name != "" {
		if err := checkName(o.Name); err != nil {
			return err
		}
	}
	return nil
}

// checkCloud accepts a cloud name that can also name a configuration.
func checkCloud(cloud string) error {
	if cloud == "." || cloud == ".." {
		return usage("The cloud name "+quote(cloud)+" is not a cloud name.", "Pass the cloud name as the Console shows it: letters, digits, '-' and '_'.")
	}
	if !keychain.ValidName(cloud) || strings.ContainsAny(cloud, ":@") {
		return usage("The cloud name "+quote(cloud)+" is not a cloud name.", "Pass the cloud name as the Console shows it: letters, digits, '-' and '_'.")
	}
	return checkName(cloud)
}

// checkName accepts a name a signed-in configuration may have.
func checkName(name string) error {
	if err := config.ValidNewName(name); err != nil {
		return err
	}
	if !keychain.ValidName(name) {
		return usage("The name "+quote(name)+" cannot name a configuration in cld-profiles.json.", "Use 1 to 256 bytes of letters, digits, '.', '_', '-', '@' and ':'.")
	}
	return nil
}

func quote(s string) string { return fmt.Sprintf("%q", s) }

// target is one configuration login saves.
type target struct {
	name, cloud string
}

// Target is one configuration a sign-in saves: its name and the cloud it uses. It is what a
// prepare hook (SetPrepare) is given and returns.
type Target struct {
	Name, Cloud string
}

// SignedIn is what a sign-in did, for the command that ran it to report: cld login's batch, or
// cld init's one record.
type SignedIn struct {
	// Account is the account signed in to.
	Account string
	// Items are the clouds the sign-in tried to save, in order: Err is set for one that was not
	// saved (its check failed, or its name was taken). Empty when nothing was chosen.
	Items []SignedItem
	// Saved are the configurations written, in the order they were saved.
	Saved []SavedConfig
	// Store is where the tokens are (StoreKeychain or StoreFile); TokensPath is the tokens file.
	Store, TokensPath string
	// AccessExpiresAt is the access token's expiry (RFC 3339), or "".
	AccessExpiresAt string
	// Warnings are the run's warnings, for the result.
	Warnings []string
	// NoDefault is true when, after the save, nothing is the default and the environment
	// configures nothing.
	NoDefault bool
}

// SignedItem is one cloud a sign-in tried to save.
type SignedItem struct {
	Name, Cloud string
	Err         error
}

// SavedConfig is one configuration a sign-in wrote: Action is ActionSaved or ActionReplaced,
// Default is DefaultMade, DefaultAlready or DefaultNo.
type SavedConfig struct {
	Name, Cloud, Action, Default string
}

// SetPrepare sets a hook that a sign-in calls after the clouds' checks and before anything is
// saved, with the clouds that passed, in order. It returns them, in the same order (a name may
// change), and the name of the one to make the default, whatever the first-save rule says (""
// keeps the rule). An error ends the sign-in: the grant is revoked and nothing is saved. No
// clouds and no error is a cancelled choice: the grant is revoked, nothing is saved, and
// SignIn returns no items, as when nothing is picked. cld init
// uses it to ask which configuration becomes the default and to apply --name.
func (o *Options) SetPrepare(fn func(rc *runctx.Context, good []Target) ([]Target, string, error)) {
	o.prepare = fn
}

// CheckName reports whether name may name a signed-in configuration (USAGE when not).
func CheckName(name string) error { return checkName(name) }

// plan is what a sign-in will do, worked out before anything is opened or sent.
type plan struct {
	issuer, clientID, gateway string
	base                      config.Credentials
	interactive, listing      bool
	targets                   []target
	s                         *config.Store
	storeName                 string
	fallback                  bool
}

// Run signs in. It returns one record per saved configuration.
func (o *Options) Run(rc *runctx.Context, _ []string) (output.Result, error) {
	p, err := o.plan(rc)
	if err != nil {
		return output.Result{}, err
	}
	if rc.Options.DryRun {
		return o.planDryRun(p)
	}
	out, err := o.signIn(rc, p)
	if err != nil {
		return output.Result{}, err
	}
	return result(out), nil
}

// SignIn runs the sign-in as Run does and returns what it did as data, for another command
// (cld init) to report. It is never a dry run: a dry run is refused (INTERNAL).
func (o *Options) SignIn(rc *runctx.Context) (SignedIn, error) {
	if rc.Options.DryRun {
		return SignedIn{}, clierr.New(clierr.Internal, "a dry run does not sign in")
	}
	p, err := o.plan(rc)
	if err != nil {
		return SignedIn{}, err
	}
	return o.signIn(rc, p)
}

// plan checks the flags and the setting and works out the clouds and the store. Nothing is
// opened, sent or written.
func (o *Options) plan(rc *runctx.Context) (plan, error) {
	var p plan
	if err := o.check(); err != nil {
		return p, err
	}
	issuer, err := signin.Issuer(rc.Getenv)
	if err != nil {
		return p, err
	}
	p.issuer = issuer
	p.base = config.ProvisioningCredentials(rc.Getenv) // the API host and proxy, no key
	if err := transport.BearerHostAllowed(p.base.APIHost); err != nil {
		return p, err
	}
	p.clientID = signin.ClientID(rc.Getenv)
	if p.clientID == "" && !rc.Options.DryRun {
		// Only an empty built-in value could get here: kept as a typed error all the same.
		e := clierr.New(clierr.AuthMissing, "Signing in needs the client ID of cld's sign-in client, and this build has none.")
		e.Fix = "Set " + signin.ClientIDEnv + " to a sign-in client ID, or use an API key: cld init, or cld config -n <name> <address>."
		return p, e
	}
	p.interactive = interact.Interactive(rc)
	if !p.interactive && !o.NoBrowser && !rc.Options.DryRun {
		e := usage("cld login needs a person to approve the sign-in in a browser, and this run cannot open one or wait.", noPersonFix)
		return p, e
	}
	clouds := o.Clouds
	p.listing = len(clouds) == 0 // the clouds come from the account's listing (--all, or asked)
	if p.listing {
		if !o.All && !p.interactive && !rc.Options.DryRun {
			// Before the browser step, so an approved sign-in is never wasted.
			return p, usage("cld login needs the clouds to save, and off a terminal it cannot ask which.",
				"Pass --cloud <name> (once per cloud), or --all to save every environment of the account.")
		}
		if p.gateway, err = signin.GatewayHost(rc.Getenv); err != nil {
			return p, err
		}
	}
	p.targets = make([]target, 0, len(clouds))
	for _, c := range clouds {
		name := c
		if o.Name != "" {
			name = o.Name
		}
		p.targets = append(p.targets, target{name: name, cloud: c})
	}
	p.s = config.NewStore(rc.Getenv, rc.HomeDir)
	if o.storeHook != nil {
		o.storeHook(p.s)
	}
	if err := preflight(p.s, p.targets); err != nil {
		return p, err
	}
	p.storeName = o.Store
	if !o.StoreSet {
		p.storeName = StoreFile
		if rc.KeychainUsable() {
			p.storeName = StoreKeychain
		} else {
			p.fallback = true
		}
	}
	if o.StoreSet && o.Store == StoreKeychain && !rc.KeychainUsable() {
		e := clierr.New(clierr.IO, "No keychain is available here; nothing was signed in.")
		e.Fix = "Pass --store file to keep the tokens in " + p.s.TokensPath() + "."
		return p, e
	}
	return p, nil
}

// planDryRun is Run's dry run: the plan, with the warnings a real run would earn.
func (o *Options) planDryRun(p plan) (output.Result, error) {
	res, err := o.dryRun(p.targets, p.storeName, p.fallback, p.s)
	if p.listing {
		what := "ask which to save"
		if o.All {
			what = "save every one"
		}
		res.Outcome = "Would sign in with a browser, list the account's environments and " + what + "; nothing was opened, sent or written."
		res.Text = []byte{}
		res.TextDefaultOnly = true
		if !o.All && !p.interactive {
			res.Warnings = append(res.Warnings, "Off a terminal a real run fails without --cloud or --all: it cannot ask which clouds to save.")
		}
	}
	if !p.interactive && !o.NoBrowser {
		res.Warnings = append(res.Warnings, "Off a terminal a real run fails without --no-browser: it needs a person to approve the sign-in.")
	}
	return res, err
}

// signIn runs the browser step, chooses and checks the clouds, and saves them with the tokens.
// Every way out after the grant exists stores it or revokes it.
func (o *Options) signIn(rc *runctx.Context, p plan) (SignedIn, error) {
	s, targets := p.s, p.targets
	oauthHTTP, err := rc.OAuthHTTP(p.base.APIProxy)
	if err != nil {
		return SignedIn{}, err
	}
	oc := &signin.Client{Issuer: p.issuer, ClientID: p.clientID, UserAgent: transport.UserAgent(rc.Version), HTTP: oauthHTTP, Declare: rc.DeclareSecret}
	grant, err := o.authorize(rc, oc, p.interactive)
	if err != nil {
		return SignedIn{}, err
	}
	obtainedAt := now(rc)
	// From here a grant exists: every way out stores it or revokes it.
	if err := rc.Context().Err(); err != nil {
		revokeOrWarn(rc, oc, grant.Refresh)
		return SignedIn{}, revokedOnInterrupt()
	}
	claims, _ := signin.ReadClaims(grant.Access)
	account := claims.AccountID
	if !config.ValidAccountID(account) {
		revokeOrWarn(rc, oc, grant.Refresh)
		e := clierr.New(clierr.AuthInvalid, "The sign-in's token names no account this CLI can use; nothing was saved.")
		e.Fix = "Sign in with an account-level client (" + signin.ClientIDEnv + "), or use an API key: cld init, or cld config -n <name> <address>."
		return SignedIn{}, e
	}

	var listWarnings []string
	if p.listing {
		lister := &signin.GatewayLister{Host: p.gateway, HTTP: oauthHTTP, UserAgent: oc.UserAgent, Mask: rc.Mask}
		check := func(cloud string) error { return pingCloud(rc, p.base, cloud, grant.Access) }
		chosen, warns, err := o.chooseListed(rc, lister, grant.Access, p.interactive, check)
		listWarnings = warns
		if err != nil {
			revokeOrWarn(rc, oc, grant.Refresh)
			for _, w := range warns {
				rc.Warn(w)
			}
			if errors.Is(err, context.Canceled) || rc.Context().Err() != nil {
				return SignedIn{}, revokedOnInterrupt()
			}
			return SignedIn{}, err
		}
		if len(chosen) == 0 {
			revokeOrWarn(rc, oc, grant.Refresh)
			return SignedIn{Account: account, Warnings: warns}, nil
		}
		targets = chosen
	}

	// Check each cloud with the new token; nothing is saved for a cloud that fails. A listed
	// cloud whose name is taken by another configuration fails here too (a typed one was
	// refused before the browser step).
	var good []target
	failed := map[string]error{}
	var firstErr error
	d0, _ := s.Read()
	p0, _ := s.ReadProfiles()
	for _, t := range targets {
		if p.listing && d0 != nil && p0 != nil {
			if taken := nameFree(d0, p0, t.name, account, s.Path); taken != nil {
				if firstErr == nil {
					firstErr = taken
				}
				failed[t.name] = taken
				continue
			}
		}
		if err := pingCloud(rc, p.base, t.cloud, grant.Access); err != nil {
			if cerr := rc.Context().Err(); cerr != nil {
				revokeOrWarn(rc, oc, grant.Refresh)
				return SignedIn{}, revokedOnInterrupt()
			}
			if firstErr == nil {
				firstErr = err
			}
			failed[t.name] = err
			continue
		}
		good = append(good, t)
	}
	if len(good) == 0 {
		revokeOrWarn(rc, oc, grant.Refresh)
		return SignedIn{}, firstErr
	}

	// The items in order, each failed one with its error. A prepare hook may rename the good
	// ones; they keep their places.
	if o.prepare != nil {
		in := make([]Target, len(good))
		for i, t := range good {
			in[i] = Target{Name: t.name, Cloud: t.cloud}
		}
		out, def, err := o.prepare(rc, in)
		if err == nil && len(out) == 0 {
			// The hook's question was cancelled: nothing is chosen, as an empty pick.
			revokeOrWarn(rc, oc, grant.Refresh)
			return SignedIn{Account: account, Warnings: listWarnings}, nil
		}
		if err == nil && len(out) != len(good) {
			err = clierr.New(clierr.Internal, "the sign-in's prepare hook changed the number of clouds")
		}
		if err != nil {
			revokeOrWarn(rc, oc, grant.Refresh)
			if errors.Is(err, context.Canceled) || rc.Context().Err() != nil {
				return SignedIn{}, revokedOnInterrupt()
			}
			return SignedIn{}, err
		}
		for i, t := range out {
			good[i] = target{name: t.Name, cloud: t.Cloud}
		}
		o.defaultName = def
	}
	items := make([]SignedItem, 0, len(targets))
	next := 0
	for _, t := range targets {
		if err := failed[t.name]; err != nil {
			items = append(items, SignedItem{Name: t.name, Cloud: t.cloud, Err: err})
			continue
		}
		items = append(items, SignedItem{Name: good[next].name, Cloud: good[next].cloud})
		next++
	}

	exp := signin.Expiry(grant.Access, config.SignIn{})
	if exp.IsZero() && grant.ExpiresIn > 0 {
		exp = now(rc).Add(time.Duration(grant.ExpiresIn) * time.Second)
	}
	scopes := grant.Scope
	if scopes == "" {
		scopes = claims.Scopes
	}
	rec := config.SignIn{AccountID: account, UserID: claims.UserID, ClientID: p.clientID, Issuer: p.issuer,
		Scopes: scopes, SignedInAt: now(rc).UTC().Format(time.RFC3339), ObtainedAt: obtainedAt.UTC().Format(time.RFC3339)}
	if !exp.IsZero() {
		rec.ExpiresAt = exp.UTC().Format(time.RFC3339)
	}
	// The save runs to its end whatever the run's context does: the grant is stored, or it is
	// revoked; an interrupt is acted on after.
	sctx, cancel := context.WithTimeout(context.WithoutCancel(rc.Context()), signin.RefreshLockTimeout+signin.SaveTimeout)
	saved, err := o.save(rc, sctx, s, rec, good, config.TokenPair{Access: grant.Access, Refresh: grant.Refresh}, p.storeName, !o.StoreSet)
	cancel()
	if err != nil {
		revokeOrWarn(rc, oc, grant.Refresh)
		return SignedIn{}, err
	}
	warnings := append(listWarnings, saved.warnings...)
	if saved.oldRefresh != "" && saved.oldRefresh != grant.Refresh {
		old := &signin.Client{Issuer: saved.oldIssuer, ClientID: saved.oldClient, UserAgent: oc.UserAgent, HTTP: oc.HTTP, Declare: oc.Declare}
		if err := revoke(rc, old, saved.oldRefresh); err != nil {
			warnings = append(warnings, "The earlier sign-in for account "+account+" could not be revoked at the server, which may still honour it until it expires.")
		}
	}
	out := SignedIn{Account: account, Items: items, Store: saved.store, TokensPath: s.TokensPath(),
		AccessExpiresAt: rec.ExpiresAt, Warnings: warnings, NoDefault: saved.noDefault}
	for _, r := range saved.rows {
		out.Saved = append(out.Saved, SavedConfig{Name: r.name, Cloud: r.cloud, Action: r.action, Default: r.dflt})
	}
	if err := rc.Context().Err(); err != nil {
		for _, w := range warnings {
			rc.Warn(w)
		}
		rc.Warn("The sign-in for account " + account + " was saved before the interrupt was acted on; cld logout ends it.")
		return out, fmt.Errorf("sign-in stopped after it was saved: %w", err)
	}
	return out, nil
}

// Where says where the tokens are, for a sentence: the system keychain, or the tokens file.
func (out SignedIn) Where() string {
	if out.Store == StoreFile {
		return fileWhere(out.TokensPath)
	}
	return "the system keychain"
}

// fileWhere names the tokens file for a sentence, saying what the keychain would not need said:
// the tokens are not encrypted there, and only the file's mode keeps them from other users.
func fileWhere(path string) string {
	return "plain text in " + path + ", readable only by you"
}

// Plural writes n and noun, adding an s when n is not 1.
func Plural(n int, noun string) string { return plural(n, noun) }

// result is cld login's batch for what a sign-in did: one item per cloud, in order.
func result(out SignedIn) output.Result {
	if len(out.Items) == 0 {
		res := output.Batch()
		res.Warnings = out.Warnings
		res.Outcome = "Nothing was chosen, so nothing was saved; the new sign-in was revoked."
		return res
	}
	rows := map[string]SavedConfig{}
	for _, r := range out.Saved {
		rows[r.Name] = r
	}
	items := make([]output.ItemOutcome, 0, len(out.Items))
	var names []string
	failed := 0
	for _, t := range out.Items {
		if t.Err != nil {
			failed++
			items = append(items, output.ItemOutcome{ID: t.Name, Error: itemError(t.Err),
				Fields: fields(t.Cloud, out.Account, ActionNotSaved, DefaultNo, "", "")})
			continue
		}
		r := rows[t.Name]
		names = append(names, r.Name)
		items = append(items, output.ItemOutcome{ID: t.Name, OK: true,
			Fields: fields(r.Cloud, out.Account, r.Action, r.Default, out.Store, out.AccessExpiresAt)})
	}
	res := output.Batch(items...)
	if failed == 0 {
		// Every item succeeded: the default view is the outcome sentence alone, which names
		// everything the records hold for a person. The machine modes and --fields still print
		// the records (output.Result.Text). A partial result keeps its table: it is the only
		// place that says which cloud failed and why.
		res.Text = []byte{}
		res.TextDefaultOnly = true
	}
	res.Warnings = out.Warnings
	shown := savedNames(out.Saved)
	res.Outcome = fmt.Sprintf("Signed in to account %s and saved %s: %s. The tokens are in %s.", out.Account, plural(len(names), "configuration"), strings.Join(shown, ", "), out.Where())
	if failed > 0 {
		res.Outcome = fmt.Sprintf("Signed in to account %s and saved %s: %s; %d not saved (see each error). The tokens are in %s.", out.Account, plural(len(names), "configuration"), strings.Join(shown, ", "), failed, out.Where())
	}
	switch {
	case len(out.Saved) > 0 && out.Saved[0].Default == DefaultNo && out.NoDefault:
		// Configurations saved before were not the first, so none became the default (the
		// first-save rule): say what that means for the next command, not only what to run.
		res.Tips = []string{"No configuration is the default yet. Make this one the default with cld config -d " + names[0] +
			", or use it for one command with --profile " + names[0] + ". Next time, cld login --set-default does it at sign-in."}
	case len(out.Saved) > 0 && out.Saved[0].Default == DefaultNo:
		res.Tips = []string{"Use it with --profile " + names[0] + ", or make it the default with cld config -d " + names[0] + "."}
	}
	return res
}

// savedNames are the saved configurations' names for a sentence, the one that became the
// default marked "(now the default)".
func savedNames(saved []SavedConfig) []string {
	shown := make([]string, 0, len(saved))
	for _, r := range saved {
		if r.Default == DefaultMade {
			shown = append(shown, r.Name+" (now the default)")
		} else {
			shown = append(shown, r.Name)
		}
	}
	return shown
}

// SavedNames is savedNames for another command's sentence.
func SavedNames(saved []SavedConfig) []string { return savedNames(saved) }

// chooseListed lists the account's environments and returns the ones to save: every one with
// --all, the only one with no question, or those the person picks. A listing that fails is,
// with --all, the error (naming --cloud); at a terminal it is a warning, and the person types
// one cloud name as before. Listed names are data from a server: one that is not a cloud name
// cld can use is left out (counted in a warning, never shown). Environments whose status is
// not "active" are marked, not left out: the description declares no values for status.
func (o *Options) chooseListed(rc *runctx.Context, lister signin.Lister, access string, interactive bool, check func(string) error) ([]target, []string, error) {
	var warnings []string
	listing, err := lister.List(rc.Context(), access, "")
	if err != nil {
		var ce *clierr.Error
		if !errors.As(err, &ce) {
			return nil, nil, err
		}
		if o.All || !interactive {
			e := clierr.New(ce.Code, "The account's environments could not be listed, so --all has nothing to save; the new sign-in was revoked: "+ce.Message)
			e.Fix = "Pass the clouds to save with --cloud <name>, once per cloud."
			e.HTTPStatus, e.RequestID = ce.HTTPStatus, ce.RequestID
			return nil, nil, e
		}
		rc.Warn("The account's environments could not be listed (" + strings.TrimSuffix(ce.Message, ".") + "); the cloud to save was asked for instead.")
		question := "The account's environments could not be listed. Which cloud (product environment) should this sign-in save?"
		// A name that is not usable, or that the service does not accept for this sign-in, is
		// asked again, saying why, up to three answers: an approved sign-in is not thrown away
		// for a typo. An empty answer cancels.
		for attempt := 1; ; attempt++ {
			answer, err := interact.Ask(rc, question, "--cloud")
			if err != nil && !errors.Is(err, io.EOF) {
				return nil, nil, err
			}
			answer = strings.TrimSpace(answer)
			if answer == "" {
				return nil, nil, nil
			}
			why := checkCloud(answer)
			if why == nil {
				why = check(answer)
			}
			if why == nil {
				return []target{{name: answer, cloud: answer}}, nil, nil
			}
			if attempt == 3 || rc.Context().Err() != nil {
				return nil, nil, why
			}
			question = "The cloud " + strconv.Quote(answer) + " cannot be saved: " + strings.TrimSuffix(errorMessage(why), ".") + ". Which cloud should this sign-in save?"
		}
	}
	var envs []signin.Environment
	seen := map[string]bool{}
	bad := listing.Skipped
	for _, e := range listing.Environments {
		if checkCloud(e.CloudName) != nil || seen[e.CloudName] {
			if !seen[e.CloudName] {
				bad++
			}
			continue
		}
		seen[e.CloudName] = true
		envs = append(envs, e)
	}
	if bad > 0 {
		warnings = append(warnings, fmt.Sprintf("%s listed for the account %s a name that is not a usable cloud name, and %s left out.",
			plural(bad, "environment"), map[bool]string{true: "has", false: "have"}[bad == 1], map[bool]string{true: "was", false: "were"}[bad == 1]))
	}
	if listing.Incomplete {
		warnings = append(warnings, "The account's listing could not be read to its end, so it may be incomplete; pass --cloud <name> for a cloud it does not show.")
	}
	if len(envs) == 0 {
		e := clierr.New(clierr.NotFound, "The account's listing has no environment this sign-in can save; the new sign-in was revoked.")
		e.Fix = "Pass the cloud to save with --cloud <name>."
		return nil, warnings, e
	}
	toTarget := func(e signin.Environment) target { return target{name: e.CloudName, cloud: e.CloudName} }
	if o.All || len(envs) == 1 {
		out := make([]target, 0, len(envs))
		for _, e := range envs {
			out = append(out, toTarget(e))
		}
		return out, warnings, nil
	}
	options := make([]interact.Option, 0, len(envs))
	for _, e := range envs {
		detail := ""
		if e.DisplayName != "" && e.DisplayName != e.CloudName {
			detail = e.DisplayName
		}
		if e.Status != "" && !strings.EqualFold(e.Status, "active") {
			detail = strings.TrimSpace(detail + " [" + e.Status + "]")
		}
		options = append(options, interact.Option{Value: e.CloudName, Label: e.CloudName, Detail: detail})
	}
	picked, err := interact.ChooseMany(rc, "Which environments should this sign-in save?", options, "--cloud or --all")
	if err != nil {
		return nil, warnings, err
	}
	out := make([]target, 0, len(picked))
	for _, i := range picked {
		out = append(out, toTarget(envs[i]))
	}
	return out, warnings, nil
}

// revokedOnInterrupt is CANCELLED for a login interrupted after its grant existed: the grant
// was revoked, and the message says so.
func revokedOnInterrupt() error {
	e := clierr.New(clierr.Cancelled, "Interrupted by the user; the new sign-in was revoked and nothing was saved.")
	e.Fix = "Run cld login again."
	return e
}

// itemError is a failed cloud's error for its batch item.
func itemError(err error) *output.ItemError {
	var ce *clierr.Error
	if errors.As(err, &ce) {
		return &output.ItemError{Code: string(ce.Code), Message: strings.TrimSuffix(ce.Message, ".") + ". " + ce.Fix}
	}
	return &output.ItemError{Code: string(clierr.Internal), Message: "The cloud could not be checked."}
}

// revokeOrWarn revokes a grant the run will not keep, detached from the run's cancellation; a
// failure is a warning.
func revokeOrWarn(rc *runctx.Context, oc *signin.Client, token string) {
	if err := revoke(rc, oc, token); err != nil {
		rc.Warn("The new sign-in could not be revoked at the server, which may still honour it until it expires.")
	}
}

// plural writes n and noun, adding an s when n is not 1.
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// fields are a login item's fields after id, ok and error.
func fields(cloud, account, action, dflt, store, expires string) []output.Field {
	return []output.Field{
		{Name: FieldCloudName, Value: cloud},
		{Name: FieldAccountID, Value: account},
		{Name: FieldAction, Value: action},
		{Name: FieldDefault, Value: dflt},
		{Name: FieldStore, Value: store},
		{Name: FieldExpiresAt, Value: expires},
	}
}

// now is the run's clock.
func now(rc *runctx.Context) time.Time {
	if rc.Now != nil {
		return rc.Now()
	}
	return time.Now()
}

// preflight refuses, before the browser opens, a name taken by an API-key configuration in
// either file (CONFLICT). A name already signed in is checked again under the lock, where its
// account is known.
func preflight(s *config.Store, targets []target) error {
	d, err := s.Read()
	if err != nil {
		return err
	}
	p, err := s.ReadProfiles()
	if err != nil {
		return err
	}
	for _, t := range targets {
		if err := nameFree(d, p, t.name, "", s.Path); err != nil {
			return err
		}
	}
	return nil
}

// nameFree returns CONFLICT when name is a configuration that this sign-in cannot replace: one
// with an API key in either file, or (account not "") one signed in to another account.
func nameFree(d *config.Doc, p *config.Profiles, name, account, docPath string) error {
	conflict := func(what string) error {
		e := clierr.New(clierr.Conflict, "The name "+name+" is already "+what+"; nothing was saved.")
		e.Fix = "Pass --name with another name (with one --cloud), or remove it first with cld config -rm " + name + "."
		return e
	}
	if _, ok := d.Get(name); ok && !config.Reserved(name) {
		return conflict("a saved configuration in " + docPath)
	}
	if _, ok := p.Get(name); ok {
		return conflict("a saved configuration with an API key")
	}
	if sp, ok := p.SignInProfile(name); ok && account != "" && sp.AccountID != account {
		return conflict("a configuration signed in to account " + sp.AccountID)
	}
	return nil
}

// authorize runs the browser step: the listener, the address, the wait and the code exchange.
func (o *Options) authorize(rc *runctx.Context, oc *signin.Client, interactive bool) (signin.Grant, error) {
	port, err := signin.Port(rc.Getenv)
	if err != nil {
		return signin.Grant{}, err
	}
	verifier, err := signin.NewVerifier()
	if err != nil {
		return signin.Grant{}, clierr.New(clierr.Internal, "could not make a random value for the sign-in")
	}
	state, err := signin.NewState()
	if err != nil {
		return signin.Grant{}, clierr.New(clierr.Internal, "could not make a random value for the sign-in")
	}
	rc.DeclareSecret(verifier)
	ln, err := signin.Listen(port)
	if err != nil {
		return signin.Grant{}, err
	}
	defer func() { _ = ln.Close() }()
	addr := oc.AuthURL(ln.Redirect(), state, signin.Challenge(verifier))
	// Shown even with --quiet: it is what the caller needs to go on. A person reads sentences;
	// --json keeps the event.
	opening := interactive && !o.NoBrowser
	text := []string{"Open this address to sign in:", addr}
	if opening {
		text = []string{"Opening your browser to sign in. If it does not open, go to:", addr}
	}
	text = append(text, "Waiting up to "+waitText(o.Wait)+" for you to approve.")
	rc.Notice("login.url", text, output.Field{Name: "url", Value: addr}, output.Field{Name: "wait_seconds", Value: o.Wait})
	if o.shown != nil {
		o.shown(addr)
	}
	if opening {
		if err := o.opener(rc)(addr); err != nil {
			rc.Warn("Could not open a browser; open the sign-in address shown above.")
		}
	}
	code, err := ln.Wait(rc.Context(), state, time.Duration(o.Wait)*time.Second, rc.DeclareSecret)
	if err != nil {
		return signin.Grant{}, err
	}
	// Once the code is sent the exchange runs to its end (with its own limit), whatever the
	// run's context does: a grant the person just approved is then stored or revoked.
	return oc.Exchange(context.WithoutCancel(rc.Context()), code, verifier, ln.Redirect())
}

// waitText is a wait in seconds for a sentence: "5 minutes", "90 seconds", "1 minute".
func waitText(seconds int) string {
	switch {
	case seconds == 60:
		return "1 minute"
	case seconds%60 == 0:
		return fmt.Sprintf("%d minutes", seconds/60)
	case seconds == 1:
		return "1 second"
	}
	return fmt.Sprintf("%d seconds", seconds)
}

// opener returns the function that opens the address in a browser: the test's, else the
// run's (rc.OpenURL, which only main sets), else none.
func (o *Options) opener(rc *runctx.Context) func(string) error {
	if o.launch != nil {
		return o.launch
	}
	if rc.OpenURL != nil {
		return rc.OpenURL
	}
	return func(string) error { return errors.New("no browser opener in this run") }
}

// pingCloud checks cloud with one GET /v1_1/<cloud>/ping carrying the new access token.
func pingCloud(rc *runctx.Context, base config.Credentials, cloud, access string) error {
	creds := base
	creds.CloudName = cloud
	cl, err := rc.ClientFor(creds)
	if err != nil {
		return err
	}
	cl.Bearer = signin.Static(access)
	err = whoami.PingWith(rc, cl, cloud)
	var ce *clierr.Error
	if errors.As(err, &ce) && ce.Code == clierr.AuthInvalid {
		ce.Fix = "Check that " + cloud + " is a cloud of the account you signed in to, then run cld login again."
	}
	return err
}

// revoke revokes token at the server, detached from the run's cancellation (the client's own
// limit applies); "" does nothing.
func revoke(rc *runctx.Context, oc *signin.Client, token string) error {
	if token == "" {
		return nil
	}
	return oc.Revoke(context.WithoutCancel(rc.Context()), token)
}

// dryRun is the plan: the configurations that would be saved. Nothing is opened, sent or
// written.
func (o *Options) dryRun(targets []target, storeName string, fallback bool, s *config.Store) (output.Result, error) {
	items := make([]output.ItemOutcome, 0, len(targets))
	for _, t := range targets {
		items = append(items, output.ItemOutcome{ID: t.name, OK: true, Fields: fields(t.cloud, "", ActionWouldSave, DefaultNo, storeName, "")})
	}
	res := output.Batch(items...)
	res.Text = []byte{}
	res.TextDefaultOnly = true // the sentence names the plan; the machine modes print the records
	res.DryRun = true
	names := make([]string, 0, len(targets))
	for _, t := range targets {
		names = append(names, t.name)
	}
	where := "the system keychain"
	if storeName == StoreFile {
		where = fileWhere(s.TokensPath())
	}
	res.Outcome = "Would sign in with a browser and save " + plural(len(targets), "configuration") + ": " + strings.Join(names, ", ") +
		", with the tokens in " + where + "; nothing was opened, sent or written."
	if fallback {
		res.Warnings = []string{fallbackWarning(s.TokensPath(), true)}
	}
	return res, nil
}

// fallbackWarning is the warning of tokens that went to the tokens file because no keychain
// was usable and none was asked for (cld config's wording).
func fallbackWarning(path string, dryRun bool) string {
	verb := "were saved"
	if dryRun {
		verb = "would be saved"
	}
	return "No keychain is available here, so the tokens " + verb + " in " + path +
		". Pass --store file to choose that, or --store keychain to require the keychain."
}

// savedRow is one configuration a save wrote.
type savedRow struct {
	name, cloud, action, dflt string
}

// saveResult is what a save wrote.
type saveResult struct {
	rows     []savedRow
	store    string
	warnings []string
	// noDefault is true when, after the save, no configuration is the default and the
	// environment configures nothing: commands that name none find no credentials.
	noDefault bool
	// oldRefresh, oldIssuer and oldClient are an earlier sign-in's refresh token and client,
	// to revoke once the new one is stored.
	oldRefresh, oldIssuer, oldClient string
}

// save stores the tokens and writes the records, under the sign-in lock of the account (so no
// refresh runs meanwhile) and then the config lock: the tokens in the keychain (falling back to
// the tokens file, with a warning, when no store was asked for and the keychain fails) or the
// file, then the sign-in record and one configuration per target in cld-profiles.json. Until
// that write succeeds an earlier sign-in of the account stays stored and usable: on any
// failure what was stored before is put back exactly (the earlier pair written again, or the
// new one deleted), and the earlier store's tokens are deleted only after the write.
func (o *Options) save(rc *runctx.Context, ctx context.Context, s *config.Store, rec config.SignIn, targets []target, pair config.TokenPair, storeName string, mayFallBack bool) (saveResult, error) {
	var out saveResult
	envSet := config.EnvConfigured(rc.Getenv)
	// tokens runs f on the token store name: the tokens file under a short hold of the config
	// lock (it is shared by every account), the keychain with no file lock held, so the config
	// lock is never held across a keychain call.
	tokens := func(name string, f func(st signin.TokenStore, l *config.Locked) error) error {
		st := rc.SignInTokens(name)
		if name == StoreFile {
			return s.Locked(ctx, func(l *config.Locked) error { return f(st, l) })
		}
		return f(st, nil)
	}
	// checkNames reads both files and refuses a name another configuration holds.
	checkNames := func(l *config.Locked) (*config.Doc, *config.Profiles, error) {
		d, err := l.ReadDoc()
		if err != nil {
			return nil, nil, err
		}
		p, err := l.ReadProfiles()
		if err != nil {
			return nil, nil, err
		}
		for _, t := range targets {
			if err := nameFree(d, p, t.name, rec.AccountID, s.Path); err != nil {
				return nil, nil, err
			}
		}
		return d, p, nil
	}
	// The sign-in lock of the account is held throughout: no refresh, login or logout of this
	// account runs meanwhile.
	err := s.LockSignIn(ctx, rec.AccountID, signin.RefreshLockTimeout, func() error {
		var old config.SignIn
		var had bool
		if err := s.Locked(ctx, func(l *config.Locked) error {
			_, p, err := checkNames(l)
			if err != nil {
				return err
			}
			old, had = p.SignIn(rec.AccountID)
			return nil
		}); err != nil {
			return err
		}
		var prev config.TokenPair
		havePrev := false
		if had {
			_ = tokens(old.Store, func(st signin.TokenStore, l *config.Locked) error {
				pr, err := st.Load(ctx, l, rec.AccountID)
				if err == nil {
					rc.DeclareSecret(pr.Access)
					rc.DeclareSecret(pr.Refresh)
					prev, havePrev = pr, true
					if config.CheckSignIn(old) == nil {
						out.oldRefresh, out.oldIssuer, out.oldClient = pr.Refresh, old.Issuer, old.ClientID
					}
				}
				return nil
			})
		}
		// restore puts back what the store name held before this save wrote to it.
		restore := func(name string) {
			_ = tokens(name, func(st signin.TokenStore, l *config.Locked) error {
				if had && havePrev && old.Store == name {
					_, err := st.Save(ctx, l, rec.AccountID, prev)
					return err
				}
				return st.Delete(ctx, l, rec.AccountID)
			})
		}
		save := func(name string) error {
			return tokens(name, func(st signin.TokenStore, l *config.Locked) error {
				_, err := st.Save(ctx, l, rec.AccountID, pair)
				return err
			})
		}
		if err := save(storeName); err != nil {
			if !mayFallBack || storeName != StoreKeychain || !fallsBack(err) {
				return err
			}
			why := "it refused or failed"
			if rc.KeychainTimedOut() {
				why = "it did not answer"
			}
			out.warnings = append(out.warnings, "The keychain could not be used ("+why+"), so the tokens were saved in "+s.TokensPath()+
				". Pass --store file to choose that, or --store keychain to require the keychain.")
			storeName = StoreFile
			if err := save(storeName); err != nil {
				restore(StoreFile)
				return err
			}
		} else if mayFallBack && storeName == StoreFile {
			out.warnings = append(out.warnings, fallbackWarning(s.TokensPath(), false))
		}
		out.store = storeName
		rec.Store = storeName
		// The records, checked again against the files as they are now.
		err := s.Locked(ctx, func(l *config.Locked) error {
			d, p, err := checkNames(l)
			if err != nil {
				return err
			}
			first := p.Default() == "" && d.Default() == "" && len(d.Names()) == 0 && len(p.Names()) == 0 && !envSet
			before := p.Default()
			if before == "" {
				before = d.Default()
			}
			if err := p.SetSignIn(rec); err != nil {
				return err
			}
			out.rows = nil
			for i, t := range targets {
				action := ActionSaved
				if sp, ok := p.SignInProfile(t.name); ok && sp.AccountID == rec.AccountID {
					action = ActionReplaced
				}
				if err := p.SetSignInProfile(t.name, config.SignInProfile{CloudName: t.cloud, AccountID: rec.AccountID}); err != nil {
					return err
				}
				dflt := DefaultNo
				switch {
				case before == t.name:
					dflt = DefaultAlready
				case o.defaultName != "":
					if t.name == o.defaultName {
						p.SetDefault(t.name)
						dflt = DefaultMade
					}
				case i == 0 && (o.SetDefault || first):
					p.SetDefault(t.name)
					dflt = DefaultMade
				}
				out.rows = append(out.rows, savedRow{name: t.name, cloud: t.cloud, action: action, dflt: dflt})
			}
			out.noDefault = before == "" && p.Default() == "" && !envSet
			return l.WriteProfiles(p)
		})
		if err != nil {
			restore(storeName) // the earlier sign-in stays exactly as it was
			return err
		}
		if had && old.Store != storeName {
			// The earlier sign-in's tokens were in the other store: they go, now that nothing
			// refers to them.
			if err := tokens(old.Store, func(st signin.TokenStore, l *config.Locked) error { return st.Delete(ctx, l, rec.AccountID) }); err != nil {
				out.warnings = append(out.warnings, "The earlier tokens of account "+rec.AccountID+" may remain in the "+old.Store+" store.")
			}
		}
		return nil
	})
	if err != nil {
		var ce *clierr.Error
		if errors.As(err, &ce) && !strings.Contains(ce.Message, "nothing was") {
			ce.Message = strings.TrimSuffix(ce.Message, ".") + "; nothing was saved."
		}
		return saveResult{}, err
	}
	return out, nil
}

// fallsBack reports whether a failed keychain save may fall back to the tokens file when no
// store was asked for: the keychain is absent, locked or silent, as cld config decides.
func fallsBack(err error) bool {
	return errors.Is(err, keychain.ErrUnavailable) || errors.Is(err, keychain.ErrTimeout) || errors.Is(err, keychain.ErrFailed)
}
