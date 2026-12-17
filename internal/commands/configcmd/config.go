// Package configcmd is the `cld config` command: it shows, lists, saves and removes the saved
// configurations of the old CLI's config file, and chooses the default.
//
// The old command's flags keep their meaning: -n/--new NAME ADDRESS, -ls/--ls, -j (the
// global --json), -s/--show NAME, -rm/--rm NAME, -url/--from_url ADDRESS, -d/--default NAME,
// --set-default, -ud/--unset-default, and the token refresh flags -r/--refresh [NAME],
// -ra/--refresh-all and -f/--force for the sign-ins of cld login (refresh.go). New flags:
// --no-check and
// --lock-timeout, and --store (where a save puts the secret). The flags pflag cannot
// declare (the multi-letter shorts and the two values of
// -n) are rewritten by the integration pre-pass: see OldShortFlags and OldTwoValueFlags.
//
// Configurations live in two stores: the old config file, which holds the
// whole address, and cld's own cld-profiles.json, which records a configuration whose secret is
// in the keychain. A name is in at most one of them; the command reads and changes both.
//
// One action per run. Reading (no action, -ls, -s) never locks, writes, creates anything, calls
// the network or calls the keychain. Writing goes through
// config.Store.UpdateBoth, which locks, re-reads both files and replaces what changed
// atomically; every write re-decides under the lock against the files as they are then. The
// keychain is called only to store, read back or delete the secret of the configuration being
// saved, moved or removed, never on a dry run. No secret, token or address user information appears
// in any result, outcome, tip or error: the API secret is always the literal ****, and so is any
// option whose name looks secret. Run never writes to a stream; confirmations go through
// internal/core/interact.
package configcmd

import (
	"fmt"
	"strings"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// Use is the command's usage line: the name, then the old forms, one action per command.
const Use = "config [-ls | -s <name> | -n <name> <address> | -url <address> | -rm <name> | -d <name> | -ud]"

// Short is the command's one-line summary.
const Short = "Show, list and save configurations, and choose the default."

// Long is the text help shown after the summary.
const Long = `One action per command:
  (none)                       Show the configuration in use; when configurations are saved
                               but none is the default, the error names them
  -ls                          List the saved configurations, the environment and -c
  -s <name>                    Show one saved configuration
  -n <name> <address>          Save an address under a name (checked with the service first)
  -url <address>               Save an address under its cloud name
                               --store keychain|file chooses where the secret goes
  -rm <name>                   Remove a saved configuration
  -d <name>                    Make a saved configuration the default
  -ud                          Clear the default
  -r [<name>]                  Refresh the token of a cld login sign-in, unless still fresh
  -ra                          The same for every sign-in; -f refreshes fresh tokens too

Secrets are always shown as ****. A new name's secret goes to the system keychain when one is
usable, and its name and address without the secret to cld-profiles.json; otherwise, or with
--store file, the whole address goes to the old CLI's config file
(~/.cloudinary-cli/config.json, or $CLOUDINARY_HOME/config.json), with a warning when that was
not asked for. A name already saved stays where it is; --store moves it. Both files are written
under the config file's lock.`

// MinArgs and MaxArgs bound the positional arguments: none, or the address of -n when the old
// two-token form "-n NAME ADDRESS" reached the command without the pre-pass joining it.
const (
	MinArgs = 0
	MaxArgs = 1
)

// HiddenSecret is what every secret field always holds.
const HiddenSecret = "****"

// DefaultLockTimeoutSeconds is --lock-timeout's default.
const DefaultLockTimeoutSeconds = 5

// MaxLockTimeoutSeconds is the largest --lock-timeout: 24 hours. A larger value is USAGE, so
// the conversion to a duration can never overflow.
const MaxLockTimeoutSeconds = 24 * 60 * 60

// PairSeparator joins the two values of the old "-n NAME ADDRESS" into the one value of --new:
// the separator of the old two-value flags, assets.OldPairSep. The integration pre-pass joins
// with assets.JoinOldPair (OldTwoValueFlags).
const PairSeparator = assets.OldPairSep

// Examples returns example command lines for help, as a new slice. Each one runs as written.
// None saves: help is masked like every output, so an example address would show as
// cloudinary://****@cloud and could not run as written; the usage line and Long show -n.
func Examples() []string {
	return []string{
		"cld config",
		"cld config -ls",
		"cld config -ls --json",
		"cld config -ls -j",
		"cld config -ud",
	}
}

// Field names. name is the ID of every record that has it.
const (
	FieldName      = "name"
	FieldType      = "type"
	FieldCloudName = "cloud_name"
	FieldAPIKey    = "api_key"
	FieldAPISecret = "api_secret"
	FieldSource    = "source"
	FieldDefault   = "default"
	FieldActive    = "active"
	FieldAction    = "action"
	FieldStore     = "store"
	// FieldAccountID, FieldAccessExpiresAt and FieldSignIn are shown for a configuration made
	// by cld login: its account, when its access token stored last expires (it is refreshed on
	// use) and whether its sign-in is active or has ended.
	FieldAccountID       = "account_id"
	FieldAccessExpiresAt = "access_expires_at"
	FieldSignIn          = "signin"
)

// Values of the signin field.
const (
	SignInActive = "active"
	SignInEnded  = "ended"
)

// Values of store: where a saved configuration's secret is. The environment and command-line
// rows have none ("").
const (
	StoreKeychain = "keychain"
	StoreFile     = "file"
)

// shownOptions are the address options the detail view commonly shows after the fixed fields;
// any other non-empty option is shown too, which is why --fields is lenient there.
var shownOptions = []string{
	"upload_prefix", "api_proxy", "secure_distribution", "cname", "private_cdn",
	"cdn_subdomain", "secure_cdn_subdomain", "secure", "signature_algorithm",
	FieldAccountID, FieldAccessExpiresAt, FieldSignIn,
}

// detailFields are the fixed fields of the detail view (bare config and -s), in order.
func detailFields() []string {
	return []string{FieldName, FieldType, FieldCloudName, FieldAPIKey, FieldAPISecret, FieldSource, FieldStore, FieldDefault, FieldActive}
}

// listFields are the fields of each -ls row.
func listFields() []string {
	return []string{FieldName, FieldCloudName, FieldType, FieldSource, FieldStore, FieldDefault, FieldActive}
}

// Fields returns every field name some form returns, for help: the detail view's fixed fields,
// action, then the common address options. ResultFields gives the fields of one run's form.
func Fields() []string {
	return append(append(detailFields(), FieldAction), shownOptions...)
}

// Values of type and source.
const (
	TypeAPIKey   = "api_key"
	TypeOAuth    = "oauth"
	TypeUnusable = "unusable"

	SourceSaved       = "saved"
	SourceEnvironment = "environment"
	SourceCommandLine = "command-line"

	RowEnvironment = "(environment)"
	RowCommandLine = "(command-line)"
)

// Values of action and of the write results' default field.
const (
	ActionSaved            = "saved"
	ActionReplaced         = "replaced"
	ActionUnchanged        = "unchanged"
	ActionWouldSave        = "would save"
	ActionWouldReplace     = "would replace"
	ActionRemoved          = "removed"
	ActionWouldRemove      = "would remove"
	ActionDefaultSet       = "default set"
	ActionWouldSetDefault  = "would set default"
	ActionDefaultCleared   = "default cleared"
	ActionWouldClearDflt   = "would clear default"
	DefaultMade            = "made"
	DefaultAlready         = "already"
	DefaultNo              = "no"
	DefaultCleared         = "cleared"
	DefaultMovedPrefix     = "moved to "
	DefaultUnchangedResult = "unchanged"
)

// OldShortFlags maps the old CLI's multi-letter short flags, which pflag cannot declare, to the
// long flags the integration pre-pass rewrites them to before parsing. -j is the old --json:
// the global --json does the same, so it is mapped there and no local --json is declared.
func OldShortFlags() map[string]string {
	return map[string]string{
		"-ls":  "--ls",
		"-rm":  "--rm",
		"-url": "--from-url",
		"-ud":  "--unset-default",
		"-ra":  "--refresh-all",
		"-j":   "--json",
	}
}

// OldTwoValueFlags maps the flags that took two values in the old CLI (-n/--new NAME ADDRESS) to
// the long flag they become. The integration pre-pass rewrites "<flag> NAME ADDRESS" to
// "--new NAME<PairSeparator>ADDRESS", and declares ADDRESS secret as it reads it.
func OldTwoValueFlags() map[string]string {
	return map[string]string{"-n": "--new", "--new": "--new"}
}

// Options are the command's own flags.
type Options struct {
	// New is -n, --new: NAME and ADDRESS joined with PairSeparator (or NAME alone, the address
	// then being the one positional argument).
	New    string
	NewSet bool
	// List is -ls, --ls.
	List bool
	// Show is -s, --show NAME.
	Show    string
	ShowSet bool
	// Remove is -rm, --rm NAME.
	Remove    string
	RemoveSet bool
	// FromURL is -url, --from-url (also --from_url) ADDRESS.
	FromURL    string
	FromURLSet bool
	// Default is -d, --default NAME.
	Default    string
	DefaultSet bool
	// SetDefault is --set-default: with -n or -url, make the saved configuration the default.
	SetDefault bool
	// UnsetDefault is -ud, --unset-default.
	UnsetDefault bool
	// Refresh is -r, --refresh [NAME]; RefreshName is NAME, "" for the configuration in use (or
	// the one positional argument: -r NAME). RefreshAll is -ra, --refresh-all; Force is -f,
	// --force, with one of them.
	Refresh     bool
	RefreshName string
	RefreshAll  bool
	Force       bool
	// refreshEmpty is true when -r was given an empty name.
	refreshEmpty bool
	// NoCheck is --no-check: save without asking the service.
	NoCheck bool
	// LockTimeout is --lock-timeout, in seconds (default 5, at least 0).
	LockTimeout int
	// Store is --store: keychain or file, for -n and -url. Not given: the keychain when one is
	// usable, else the file with a warning.
	Store    string
	StoreSet bool

	// claim is the claim link of a claimable cloud saved by Save: kept in the keychain as
	// config.ClaimEntry(name) beside the secret, or as the claim_url option of the address in
	// the config file, as the old CLI saves one.
	claim string
	// newOnly makes a save that finds the name taken under the lock fail even with --yes: Save
	// for a cloud that was just created never replaces a configuration.
	newOnly bool

	// beforeWrite, when set, runs after the unlocked read and the check and before the locked
	// write (tests: change the file in between).
	beforeWrite func()
	// storeHook, when set, is given the run's config.Store before it is used (tests: make a
	// write fail).
	storeHook func(*config.Store)
}

// textValue is a string flag that records whether it was given, even with an empty value.
type textValue struct {
	p   *string
	set *bool
}

func (v textValue) String() string     { return *v.p }
func (v textValue) Set(s string) error { *v.p, *v.set = s, true; return nil }
func (v textValue) Type() string       { return "string" }

// noName is the value -r takes when given without one (pflag needs a non-empty default).
const noName = "\x00"

// optionalName is the old -r/--refresh [NAME]: it records that it was given and the name, ""
// when none was attached (-r NAME, with the name as the next word, is read from the arguments).
type optionalName struct {
	name  *string
	set   *bool
	empty *bool // an empty name was given (-r "" or --refresh=)
}

func (v optionalName) String() string { return "" }
func (v optionalName) Set(s string) error {
	*v.set = true
	*v.empty = s == ""
	if s != noName {
		*v.name = s
	}
	return nil
}
func (v optionalName) Type() string { return "string" }

// BindFlags adds the command's flags to fs, bound to o.
func BindFlags(fs *pflag.FlagSet, o *Options) {
	text := func(p *string, set *bool, name, short, usage string) *pflag.Flag {
		return fs.VarPF(textValue{p, set}, name, short, usage)
	}
	text(&o.New, &o.NewSet, "new", "n", "Save `name address`: the old two-value form -n NAME ADDRESS")
	fs.BoolVar(&o.List, "ls", false, "List the saved configurations (old -ls)")
	text(&o.Show, &o.ShowSet, "show", "s", "Show the saved configuration `name`")
	text(&o.Remove, &o.RemoveSet, "rm", "", "Remove the saved configuration `name` (old -rm)")
	text(&o.FromURL, &o.FromURLSet, "from-url", "", "Save `address` under its cloud name (old -url)")
	alt := text(&o.FromURL, &o.FromURLSet, "from_url", "", "Save `address` under its cloud name")
	alt.Hidden = true
	text(&o.Default, &o.DefaultSet, "default", "d", "Make the saved configuration `name` the default")
	fs.BoolVar(&o.SetDefault, "set-default", false, "With -n or -url, make the saved configuration the default")
	fs.BoolVar(&o.UnsetDefault, "unset-default", false, "Clear the default (old -ud)")
	r := fs.VarPF(optionalName{&o.RefreshName, &o.Refresh, &o.refreshEmpty}, "refresh", "r", "Refresh the sign-in token of `name` (default: the one in use), unless still fresh")
	r.NoOptDefVal = noName
	fs.BoolVar(&o.RefreshAll, "refresh-all", false, "Refresh the token of every sign-in that needs it (old -ra)")
	fs.BoolVarP(&o.Force, "force", "f", false, "With -r or -ra, refresh tokens that are still fresh too")
	fs.BoolVar(&o.NoCheck, "no-check", false, "Save without checking the credentials with the service")
	o.LockTimeout = DefaultLockTimeoutSeconds
	fs.IntVar(&o.LockTimeout, "lock-timeout", DefaultLockTimeoutSeconds, "Wait up to this many `seconds` for another CLI process to release the file")
	text(&o.Store, &o.StoreSet, "store", "", "With -n or -url, `where` the secret goes: keychain or file (default: keychain when usable)")
}

// form is the action of one run.
type form int

const (
	formShowActive form = iota
	formList
	formShow
	formSave
	formRemove
	formDefault
	formUnsetDefault
	formRefresh
	formRefreshAll
)

// form returns the action the flags choose; it assumes check passed.
func (o *Options) form() form {
	switch {
	case o.NewSet || o.FromURLSet:
		return formSave
	case o.List:
		return formList
	case o.ShowSet:
		return formShow
	case o.RemoveSet:
		return formRemove
	case o.DefaultSet:
		return formDefault
	case o.UnsetDefault:
		return formUnsetDefault
	case o.Refresh:
		return formRefresh
	case o.RefreshAll:
		return formRefreshAll
	}
	return formShowActive
}

// ResultFields returns the field names of the data this run returns, for the runner's --fields
// check: the detail view's fixed fields (lenient: see LenientFields), the list row's fields, or
// the fields of the write result of the action chosen.
func (o *Options) ResultFields() []string {
	switch o.form() {
	case formList:
		return listFields()
	case formSave:
		return []string{FieldName, FieldCloudName, FieldAction, FieldDefault, FieldStore}
	case formRemove:
		return []string{FieldName, FieldAction, FieldDefault}
	case formDefault:
		return []string{FieldName, FieldAction}
	case formUnsetDefault:
		return []string{FieldName, FieldAction}
	case formRefresh:
		return refreshFields()
	case formRefreshAll:
		return refreshAllFields()
	}
	return detailFields()
}

// LenientFields reports whether --fields must not reject names before the run: true for the
// detail view, whose options depend on the address. The result's own fields are then checked.
func (o *Options) LenientFields() bool {
	f := o.form()
	return f == formShowActive || f == formShow
}

// usage is a USAGE error with its own fix.
func usage(msg, fix string) *clierr.Error { return assets.UsageError(msg, fix) }

// check rejects what no action can run: the refresh flags, a negative --lock-timeout, more than
// one action, --set-default without a save, and positional arguments other than -n's address.
func (o *Options) check(args []string) error {
	if o.Force && !o.Refresh && !o.RefreshAll {
		return usage("-f/--force only applies to -r/--refresh or -ra/--refresh-all.",
			"Pass -f with -r <name> or -ra, or leave it out.")
	}
	if o.LockTimeout < 0 {
		return usage(fmt.Sprintf("--lock-timeout must be 0 or more seconds, not %d.", o.LockTimeout),
			"Pass --lock-timeout <seconds>, such as --lock-timeout 10; 0 tries once.")
	}
	if o.LockTimeout > MaxLockTimeoutSeconds {
		return usage(fmt.Sprintf("--lock-timeout must be at most %d seconds (24 hours), not %d.", MaxLockTimeoutSeconds, o.LockTimeout),
			"Pass --lock-timeout <seconds> of 86400 or less, such as --lock-timeout 60.")
	}
	var actions []string
	for _, a := range []struct {
		on   bool
		flag string
	}{
		{o.NewSet, "-n"}, {o.FromURLSet, "-url"}, {o.List, "-ls"}, {o.ShowSet, "-s"},
		{o.RemoveSet, "-rm"}, {o.DefaultSet, "-d"}, {o.UnsetDefault, "-ud"},
		{o.Refresh, "-r"}, {o.RefreshAll, "-ra"},
	} {
		if a.on {
			actions = append(actions, a.flag)
		}
	}
	if len(actions) > 1 {
		return usage("One action per command: "+strings.Join(actions, " and ")+" were both given.",
			"Run cld config once for each action: -n, -url, -ls, -s, -rm, -d, -ud, -r or -ra.")
	}
	if o.StoreSet && o.Store != StoreKeychain && o.Store != StoreFile {
		// The value is not echoed: it may be a misplaced address.
		return usage("--store takes one of two values: keychain or file.",
			"Pass --store keychain or --store file.")
	}
	if o.StoreSet && !o.NewSet && !o.FromURLSet {
		return usage("--store needs -n or -url.",
			"Save with cld config -n <name> <address> --store keychain or --store file.")
	}
	if o.SetDefault && !o.NewSet && !o.FromURLSet {
		return usage("--set-default needs -n or -url.",
			"Save with cld config -n <name> <address> --set-default, or make a saved configuration the default with cld config -d <name>.")
	}
	if o.Refresh && (o.refreshEmpty || (o.RefreshName == "" && len(args) == 1 && args[0] == "")) {
		return usage("-r/--refresh was given an empty configuration name.",
			"Name a saved configuration: cld config -r <name>, or leave the name out for the one in use.")
	}
	if o.Refresh && len(args) > 0 && (o.RefreshName != "" || len(args) > 1) {
		return usage("cld config -r takes one configuration name.",
			"Run cld config -r <name> once for each name, or cld config -ra for every sign-in.")
	}
	if o.RefreshAll && len(args) > 0 {
		return usage("cld config -ra takes no name: it refreshes every sign-in.",
			"Run cld config -ra alone, or cld config -r <name> for one configuration.")
	}
	refreshArg := o.Refresh && o.RefreshName == "" && len(args) == 1
	if len(args) > 0 && !refreshArg && (!o.NewSet || strings.Contains(o.New, PairSeparator) || len(args) != 1) {
		return usage("cld config takes no arguments besides the name and address of -n.",
			"Pass the address with -n <name> <address> or -url <address>.")
	}
	return nil
}

// Run runs the action the flags choose and returns its data. It never writes to a stream.
func (o *Options) Run(rc *runctx.Context, args []string) (output.Result, error) {
	if o.NewSet {
		// The address must be masked before anything, an error included, can show it.
		_, address := o.splitNew(args)
		declareAddress(rc, address)
	}
	if o.FromURLSet {
		declareAddress(rc, o.FromURL)
	}
	if err := o.check(args); err != nil {
		return output.Result{}, err
	}
	switch o.form() {
	case formList:
		return list(rc)
	case formShow:
		return showSaved(rc, o.Show)
	case formSave:
		return o.save(rc, args)
	case formRemove:
		return o.remove(rc)
	case formDefault:
		return o.setDefault(rc)
	case formUnsetDefault:
		return o.unsetDefault(rc)
	case formRefresh:
		return o.refresh(rc, args)
	case formRefreshAll:
		return o.refreshAll(rc)
	}
	return showActive(rc)
}

// splitNew returns the name and address of -n: the two halves of its value, or its value and
// the one positional argument.
func (o *Options) splitNew(args []string) (name, address string) {
	if n, a, ok := strings.Cut(o.New, PairSeparator); ok {
		return n, a
	}
	if len(args) == 1 {
		return o.New, args[0]
	}
	return o.New, ""
}
