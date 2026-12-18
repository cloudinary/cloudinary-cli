// Package initcmd is the `cld init` command: it leaves a person or an agent
// with working credentials. When credentials resolve from any source it reports and checks them
// and changes nothing. When none are configured it creates a claimable cloud (off a terminal at
// once; on a terminal after asking, where connecting an account, by browser sign-in through cld
// login's flow or by pasting its CLOUDINARY_URL, are the other answers) and saves it as a
// configuration through `cld config`'s own save path (configcmd.Save). A credentials error other than "none configured" is returned as it is:
// cld init never provisions over a broken setup.
//
// Run never writes to a stream; prompts go through internal/core/interact. The API secret is
// declared secret the moment it is read and is in no field of the result.
package initcmd

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/configcmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/whoami"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/interact"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Use is the command's name.
const Use = "init"

// Short is the command's one-line summary.
const Short = "Set up credentials: connect an account, or get a temporary claimable cloud."

// Long is the text help shown after the summary.
const Long = `When credentials are already set up (cld whoami shows them), cld init checks them and
changes nothing. When none are, it creates a claimable cloud: a Cloudinary cloud that works at
once, delivers media only to the addresses it was created from, and is removed after about 24
hours unless a person claims it with the claim link in the result. Off a terminal it creates
one without asking; so it does at a terminal with --no-input (--non-interactive) or CI=true or
CI=1, which mean nobody is there to answer. At a terminal that can prompt it asks first, with an
arrow-key list (typed answers with CLD_PLAIN_PROMPTS=1), and also offers to connect an account
you have: by signing in with a browser (as cld login), or with an API key by pasting its
CLOUDINARY_URL (not shown as you type). What it connects becomes the default. --claimable
creates without asking.
Configurations saved with none the default are left alone unless --claimable is given; a partial
or broken setup is reported, never replaced.

The new cloud is saved as cld config -n saves one, and made the default: the secret and the
claim link in the system keychain when one is usable, otherwise in the config file with a
warning. --env-file also writes the CLOUDINARY_URL line, secret included, to that file (mode
0600, or appended to); a file that already sets CLOUDINARY_URL is refused before anything is
created. The request that creates a cloud is sent once and never retried. Several cld init
runs at the same moment create only one cloud between them. A saved claimable cloud past its
expiry is checked: still accepted more than 6 hours later, it is recorded as claimed; rejected
by the service, a new one is created beside it, and made the default only if the old one was
the default (or with --set-default). The old configuration stays saved (cld config -rm removes
it): cld init never removes a configuration.

cld cannot ask the service whether a claimable cloud has been claimed, so until it records a
claim, commands that hand out delivery URLs warn, and cld whoami shows claimed: unknown. Once a
person has claimed the cloud, cld init --mark-claimed records that in its saved configuration
(the default, or the one named with --profile): locally only, creating nothing and changing
nothing at the service; it checks the credentials first with one read, unless --no-check.

The default view leaves out advice and guidance, which are for agents: --json shows them, as do
--fields advice, --fields guidance and --fields all.`

// Examples returns example command lines for help, as a new slice. Each one runs as written.
func Examples() []string {
	return []string{"cld init --json", "cld init", "cld init --claimable --env-file .env"}
}

// Advice is the result's advice: where Cloudinary fits, and to ask before changing a
// project. Two sentences, stored once.
const Advice = "Cloudinary fits wherever this project uploads, stores, transforms or delivers images and video. " +
	"Look at how it handles media today, suggest where Cloudinary would help, and ask before changing anything."

// The record's field names, in order. name is the ID.
const (
	FieldName        = "name"
	FieldCloudName   = "cloud_name"
	FieldAction      = "action"
	FieldSource      = "source"
	FieldStore       = "store"
	FieldDefault     = "default"
	FieldClaimURL    = "claim_url"
	FieldExpiresAt   = "expires_at"
	FieldDeliveryIPs = "delivery_ips"
	FieldEnvFile     = "env_file"
	FieldAdvice      = "advice"
	FieldGuidance    = "guidance"
)

// Fields returns the record's field names, in order, as a new slice.
func Fields() []string {
	return append(DefaultFields(), FieldAdvice, FieldGuidance)
}

// DefaultFields returns the fields of the default view: every field but advice and guidance,
// which are for agents. --json (and --ndjson and --jq), --fields all, --fields advice and
// --fields guidance show them. This depends on the output mode only, never on who runs the
// command or whether a terminal is attached.
func DefaultFields() []string {
	return []string{FieldName, FieldCloudName, FieldAction, FieldSource, FieldStore, FieldDefault,
		FieldClaimURL, FieldExpiresAt, FieldDeliveryIPs, FieldEnvFile}
}

// Values of action.
const (
	ActionCreated   = "created"
	ActionConnected = "connected"
	// ActionSignedIn is an account connected by browser sign-in.
	ActionSignedIn    = "signed in"
	ActionExisting    = "existing"
	ActionWouldCreate = "would create"
	ActionWouldUse    = "would use"
	ActionNone        = ""
	// ActionMarkedClaimed is --mark-claimed's action, recorded in this run or before.
	ActionMarkedClaimed = "marked claimed"
	// ActionWouldMarkClaimed is --mark-claimed's action with --dry-run.
	ActionWouldMarkClaimed = "would mark claimed"
)

// The answers to the question asked on a terminal with nothing configured. ChoiceAccount is
// left out with --env-file (QuestionEnvFile).
const (
	// ChoiceAccount connects an account by browser sign-in (cld login's flow).
	ChoiceAccount = "account"
	// ChoicePaste connects an account by pasting its CLOUDINARY_URL.
	ChoicePaste     = "paste"
	ChoiceClaimable = "claimable"
	ChoiceNothing   = "nothing"
)

// Question is the question asked on a terminal with nothing configured.
const Question = "No Cloudinary credentials are set up. Connect an account you have, by signing in with a browser (account) " +
	"or by pasting its CLOUDINARY_URL (paste); create a temporary claimable cloud (claimable); or do nothing?"

// QuestionEnvFile is the question with --env-file: the file takes a CLOUDINARY_URL line with the
// API secret, which a browser sign-in does not give, so sign-in is not offered.
const QuestionEnvFile = "No Cloudinary credentials are set up. Connect an account you have by pasting its CLOUDINARY_URL " +
	"(paste; a browser sign-in gives no API secret for --env-file), create a temporary claimable cloud (claimable), or do nothing?"

// NothingTip is the tip after the answer nothing (or a cancelled selection): every way in.
const NothingTip = "Run cld init again to sign in with a browser (or cld login), run cld init --claimable for a temporary cloud, " +
	"or save an account's address with cld config -n <name> <address>."

// The selection drawn instead of Question (or QuestionEnvFile) where an arrow-key picker can be
// drawn: SelectQuestion, its lines split by "\n", then one row per answer (selectOptions), and
// SelectEnvFileNote under the question with --env-file.
const (
	SelectQuestion    = "No Cloudinary credentials are set up.\nHow do you want to connect?"
	SelectEnvFileNote = "Sign-in is not offered: --env-file needs an API secret, which a browser sign-in does not give."
)

// selectOptions are the selection's rows, in order: browser sign-in first (and so under the
// cursor at the start), a temporary cloud, an API key (the least safe way in: a secret pasted
// into a terminal, so last of the three), and nothing. With --env-file the sign-in row is left
// out. where is the store a pasted secret would go to (configcmd.StoreKeychain or StoreFile).
func selectOptions(envFile bool, where string) []interact.Option {
	kept := "kept in the keychain"
	if where == configcmd.StoreFile {
		kept = "kept in the config file"
	}
	rows := []interact.Option{
		{Value: ChoiceAccount, Label: "Sign in with a browser", Detail: "use a Cloudinary account you have"},
		{Value: ChoiceClaimable, Label: "Create a temporary cloud", Detail: "works at once; claim it within 24 hours to keep it"},
		{Value: ChoicePaste, Label: "Use an API key", Detail: "paste a CLOUDINARY_URL; not shown, " + kept},
		{Value: ChoiceNothing, Label: "Do nothing"},
	}
	if envFile {
		return rows[1:]
	}
	return rows
}

// selection is the question asked at a terminal with nothing configured: a single-select
// where the picker can be drawn, else the typed Question (QuestionEnvFile with --env-file)
// with the same answers.
func (o *Options) selection(rc *runctx.Context, envFile bool) interact.Selection {
	where := o.Store
	if where == "" {
		where = configcmd.StoreFile
		if rc.KeychainUsable() {
			where = configcmd.StoreKeychain
		}
	}
	// The typed prompt keeps its own wording and order of answers.
	s := interact.Selection{Question: SelectQuestion, Options: selectOptions(envFile, where), Typed: Question, Flag: "--claimable",
		TypedAnswers: []string{ChoiceAccount, ChoicePaste, ChoiceClaimable, ChoiceNothing}}
	if envFile {
		s.Note, s.Typed = SelectEnvFileNote, QuestionEnvFile
		s.TypedAnswers = []string{ChoicePaste, ChoiceClaimable, ChoiceNothing}
	}
	return s
}

// PasteQuestion asks for an account's address; the answer is not shown.
const PasteQuestion = "Paste the account's CLOUDINARY_URL (cloudinary://<api_key>:<api_secret>@<cloud_name>; not shown):"

// Limits on the flags.
const (
	MaxIPs     = 3
	MinGoalLen = 2
	MaxGoalLen = 300
)

// Options are the command's own flags.
type Options struct {
	// Claimable is --claimable: create a claimable cloud without asking.
	Claimable bool
	// Name is --name: the configuration's name; the cloud name when not given.
	Name    string
	NameSet bool
	// Store is --store keychain|file.
	Store    string
	StoreSet bool
	// SetDefault is --set-default.
	SetDefault bool
	// EnvFile is --env-file: where to write the CLOUDINARY_URL line.
	EnvFile string
	// IPs is --ip, repeatable: delivery addresses besides the request's own (up to three).
	IPs []string
	// Email is --email: pre-fills the claim page; not verified.
	Email string
	// Goal is --goal: what the agent is trying to do, sent as agent_goal.
	Goal string
	// NoCheck is --no-check: with credentials set up, do not check them with the service.
	NoCheck bool
	// MarkClaimed is --mark-claimed: record that the configuration's claimable cloud was claimed.
	MarkClaimed bool

	// waited is set once this run waited for the init lock, or replaced a cloud: credentials
	// found then are reported, never replaced again.
	waited bool
	// guidanceAsked is set when --fields names guidance: the record then keeps the field even
	// when the service sent none (empty), so the selection never fails after the run.
	guidanceAsked bool
}

// textValue is a string flag that records whether it was given, even with an empty value.
type textValue struct {
	p   *string
	set *bool
}

func (v textValue) String() string     { return *v.p }
func (v textValue) Set(s string) error { *v.p, *v.set = s, true; return nil }
func (v textValue) Type() string       { return "string" }

// BindFlags adds the command's flags to fs, bound to o.
func BindFlags(fs *pflag.FlagSet, o *Options) {
	fs.BoolVar(&o.Claimable, "claimable", false, "With nothing set up, create a claimable cloud without asking")
	fs.Var(textValue{&o.Name, &o.NameSet}, "name", "Save the new configuration as `name` (default: the cloud name)")
	fs.Var(textValue{&o.Store, &o.StoreSet}, "store", "`where` the new secret goes: keychain or file (default: keychain when usable)")
	fs.BoolVar(&o.SetDefault, "set-default", false, "Make a replacement for an expired claimable cloud the default (anything else cld init sets up always is)")
	fs.StringVar(&o.EnvFile, "env-file", "", "Also write the CLOUDINARY_URL line to this `file`")
	fs.StringArrayVar(&o.IPs, "ip", nil, "Also deliver media to this `address` until claimed (repeatable, up to 3)")
	fs.StringVar(&o.Email, "email", "", "Pre-fill the claim page with this email `address`")
	fs.StringVar(&o.Goal, "goal", "", "What you are trying to do, in a few `words` (2 to 300 characters)")
	fs.BoolVar(&o.NoCheck, "no-check", false, "With credentials set up, do not check them with the service")
	fs.BoolVar(&o.MarkClaimed, "mark-claimed", false, "Record that a person has claimed this claimable cloud (stored locally; creates nothing)")
}

// creatingFlags are the flags that apply only when a cloud is created or connected, by name.
func (o *Options) creatingFlags() []string {
	var out []string
	for _, f := range []struct {
		on   bool
		name string
	}{
		{o.Claimable, "--claimable"}, {o.NameSet, "--name"}, {o.StoreSet, "--store"},
		{o.SetDefault, "--set-default"}, {o.EnvFile != "", "--env-file"}, {len(o.IPs) > 0, "--ip"},
		{o.Email != "", "--email"}, {o.Goal != "", "--goal"},
	} {
		if f.on {
			out = append(out, f.name)
		}
	}
	return out
}

func usage(msg, fix string) *clierr.Error { return assets.UsageError(msg, fix) }

// check rejects flag values before anything else happens: nothing is resolved or sent.
func (o *Options) check() error {
	if o.StoreSet && o.Store != configcmd.StoreKeychain && o.Store != configcmd.StoreFile {
		return usage("--store takes one of two values: keychain or file.", "Pass --store keychain or --store file.")
	}
	if o.NameSet {
		if err := config.ValidNewName(o.Name); err != nil {
			return err
		}
	}
	if len(o.IPs) > MaxIPs {
		return usage(fmt.Sprintf("--ip was given %d times; at most %d delivery addresses are accepted.", len(o.IPs), MaxIPs),
			"Pass --ip up to three times; the address the request comes from is added by the service.")
	}
	for i := range o.IPs {
		o.IPs[i] = strings.TrimSpace(o.IPs[i])
	}
	for _, ip := range o.IPs {
		if ip != "requester_ip" && net.ParseIP(ip) == nil {
			return usage("--ip "+quote(ip)+" is not an IP address.",
				"Pass an IPv4 or IPv6 address, such as --ip 203.0.113.7; ranges are not accepted.")
		}
	}
	if o.Email != "" && (!strings.Contains(o.Email, "@") || strings.ContainsAny(o.Email, " \t\r\n")) {
		return usage("--email "+quote(o.Email)+" is not an email address.", "Pass an address such as --email you@example.com, or leave it out.")
	}
	if o.Goal != "" {
		if n := utf8.RuneCountInString(strings.TrimSpace(o.Goal)); n < MinGoalLen || n > MaxGoalLen {
			return usage(fmt.Sprintf("--goal is %d characters; it takes 2 to 300.", n),
				"Say in a few words what you are trying to do, such as --goal 'resize product photos'.")
		}
	}
	if o.EnvFile != "" && strings.TrimSpace(o.EnvFile) == "" {
		return usage("--env-file is blank.", "Name a file, such as --env-file .env.")
	}
	if flags := o.creatingFlags(); o.MarkClaimed && len(flags) > 0 {
		return usage("--mark-claimed records that an existing claimable cloud was claimed and creates nothing, so it cannot be given with "+
			strings.Join(flags, ", ")+".",
			"Run cld init --mark-claimed on its own (with --profile <name> for a configuration that is not the default).")
	}
	return nil
}

// quote quotes a value for a message.
func quote(s string) string { return fmt.Sprintf("%q", s) }

// Run sets up credentials and returns one record. It never writes to
// a stream.
func (o *Options) Run(rc *runctx.Context, _ []string) (output.Result, error) {
	if err := o.check(); err != nil {
		return output.Result{}, err
	}
	for _, f := range rc.Options.Fields {
		o.guidanceAsked = o.guidanceAsked || strings.TrimSpace(f) == FieldGuidance
	}
	if o.MarkClaimed {
		return o.markClaimed(rc)
	}
	creds, err := rc.Credentials()
	if err == nil {
		return o.existing(rc, creds)
	}
	if err := o.mayCreate(rc.GOOSName(), err); err != nil {
		return output.Result{}, err
	}
	target, err := o.precheck(rc)
	if err != nil {
		return output.Result{}, err
	}
	if rc.Options.DryRun {
		return o.wouldCreate(rc, target), nil
	}
	if !o.Claimable && interact.Interactive(rc) {
		choice, err := interact.Select(rc, o.selection(rc, target != nil))
		if err != nil {
			return output.Result{}, err
		}
		switch choice {
		case ChoiceAccount:
			return o.signIn(rc)
		case ChoicePaste:
			return o.connect(rc, target)
		case ChoiceNothing, "":
			// "" is the picker cancelled (Esc or q): as the answer nothing.
			res := output.Object(o.record(rec{action: ActionNone}))
			res.Outcome = "Nothing was created or saved."
			res.Tips = []string{NothingTip}
			return res, nil
		}
	}
	return o.createLocked(rc, target, "")
}

// mayCreate decides from a credentials error whether a cloud may be created: only when nothing
// is configured anywhere (config.NothingConfigured), or, with --claimable, when configurations
// are saved but none is chosen. Saved configurations with none chosen are USAGE without
// --claimable; any other error (a partial environment, a broken file, a keychain without the
// secret, a browser sign-in) is returned as it is: never provision over a broken setup.
func (o *Options) mayCreate(goos string, err error) error {
	if config.NothingConfigured(err) {
		return nil
	}
	names, ok := config.SavedWithoutDefault(err)
	if !ok {
		return err
	}
	if o.Claimable {
		return nil
	}
	listed, ok := config.NoDefaultNames(goos, names)
	if !ok {
		listed = "cld config -ls lists them"
	}
	e := clierr.New(clierr.Usage, "Configurations are saved, but none is the default, so cld init did not create a cloud.")
	e.Fix = "Make one the default with cld config -d <name> (" + listed +
		"), or run cld init --claimable to create a claimable cloud anyway."
	return e
}

// precheck refuses, before anything is created, what would make the new cloud unusable or
// wasted: an --env-file that cannot take the line, a taken or invalid --name, --store keychain
// with no keychain.
func (o *Options) precheck(rc *runctx.Context) (*envTarget, error) {
	var target *envTarget
	if o.EnvFile != "" {
		t, err := checkEnvFile(o.EnvFile, config.Path(rc.Getenv, rc.HomeDir))
		if err != nil {
			return nil, err
		}
		target = &t
	}
	if o.NameSet {
		if err := configcmd.CheckNewName(rc, o.Name, o.Store, true); err != nil {
			return nil, err
		}
	} else if err := configcmd.CheckStore(rc, o.Store); err != nil {
		// --store keychain with no keychain: refused before a cloud is created and wasted.
		return nil, err
	}
	return target, nil
}

// lockTimeout is how long a run waits for another cld init: --timeout, else the request
// default.
func lockTimeout(rc *runctx.Context) time.Duration {
	if rc.Options.TimeoutSet {
		return rc.Options.Timeout
	}
	return transport.DefaultTimeout
}

// createLocked creates a cloud under the init lock (config.InitLock), so runs in parallel create
// one between them: under the lock the credentials are resolved again, and a run that finds
// them (another run's cloud) reports them instead. replace, when set, is a saved claimable cloud
// the service no longer accepts: if it is still the one in use, a new cloud is created beside
// it, and made the default only when the replaced one was the default in effect, no default
// was set, or --set-default is given. Nothing is ever removed: the old configuration and its
// keychain entries stay exactly as they were, and a failure leaves everything as it was.
func (o *Options) createLocked(rc *runctx.Context, target *envTarget, replace string) (output.Result, error) {
	release, err := config.InitLock(rc.Context(), config.Path(rc.Getenv, rc.HomeDir), lockTimeout(rc))
	if err != nil {
		return output.Result{}, err
	}
	defer func() { _ = release() }()
	rc.ResetLazy()
	creds, err := rc.Credentials()
	switch {
	case err == nil && replace != "" && savedName(creds) == replace && creds.Expired(now(rc)):
		// Still the cloud that stopped working: a new one goes beside it.
	case err == nil:
		// Another run created or connected a cloud while this one waited.
		o.waited = true
		return o.existing(rc, creds)
	default:
		if err := o.mayCreate(rc.GOOSName(), err); err != nil {
			return output.Result{}, err
		}
	}
	makeDefault := true
	if replace != "" && !o.SetDefault {
		// The default moves only off the configuration being replaced, or onto nothing.
		def, err := configcmd.EffectiveDefault(rc)
		if err != nil {
			return output.Result{}, err
		}
		makeDefault = def == "" || def == replace
	}
	res, err := o.createCloud(rc, target, makeDefault)
	if err != nil {
		return output.Result{}, err
	}
	if replace != "" {
		res.Outcome = "The claimable cloud saved as " + replace + " no longer works: the service rejects its credentials after its expiry. " +
			"It is still saved, with its keychain entries. " + res.Outcome
		res.Tips = append(res.Tips, "Remove the old configuration when you no longer need it: cld config -rm "+replace)
	}
	return res, nil
}

// savedName is the saved configuration creds come from, or "".
func savedName(creds config.Credentials) string {
	name, _ := config.SavedName(creds.Source)
	return name
}

// ClaimedAfter is how long past its expiry a claimable cloud must still be accepted by the
// service before cld init records it as claimed: within it, a cloud the service has not yet
// disabled proves nothing.
const ClaimedAfter = 6 * time.Hour

// rec is the record's values.
type rec struct {
	name, cloud, action, source, store, dflt string
	claim, expires, envFile                  string
	// guidance is the service's guidance as it sent it: a string, or any other JSON value
	// unchanged; nil when it sent none.
	guidance any
	ips      []string
}

// record builds the result's record from r. guidance is left out when the service sent none
// (always so for credentials that already worked), unless --fields names it: an empty field
// says nothing, and the README promises it only when the service sends it.
func (o *Options) record(r rec) output.Record {
	ips := r.ips
	if ips == nil {
		ips = []string{}
	}
	rec := o.fullRecord(r, ips)
	if (r.guidance == nil || r.guidance == "") && !o.guidanceAsked {
		rec.Fields = rec.Fields[:len(rec.Fields)-1]
	}
	return rec
}

// fullRecord is the record with every field, guidance last.
func (o *Options) fullRecord(r rec, ips []string) output.Record {
	return output.NewRecord(FieldName,
		output.Field{Name: FieldName, Value: r.name},
		output.Field{Name: FieldCloudName, Value: r.cloud},
		output.Field{Name: FieldAction, Value: r.action},
		output.Field{Name: FieldSource, Value: r.source},
		output.Field{Name: FieldStore, Value: r.store},
		output.Field{Name: FieldDefault, Value: r.dflt},
		output.Field{Name: FieldClaimURL, Value: r.claim},
		output.Field{Name: FieldExpiresAt, Value: r.expires},
		output.Field{Name: FieldDeliveryIPs, Value: ips},
		output.Field{Name: FieldEnvFile, Value: r.envFile},
		output.Field{Name: FieldAdvice, Value: Advice},
		output.Field{Name: FieldGuidance, Value: r.guidance},
	)
}

// existing reports the credentials that resolve, checks them as cld whoami does unless
// --no-check (or --dry-run, which sends nothing), and creates nothing, with two exceptions for a
// saved configuration marked claimable (config.Credentials.MarkedClaimable) past its expiry:
//
//   - accepted more than ClaimedAfter past it, it was claimed: claimed=true is added to its saved
//     address (configcmd.MarkClaimed) and nothing else changes;
//   - rejected with HTTP 401 and the service's JSON error, it no longer works: a new claimable
//     cloud is created beside it (replaceExpired), the default only if the dead one was, after asking at a
//     terminal that can prompt.
//
// Any other failed check is the run's error, and nothing changes.
func (o *Options) existing(rc *runctx.Context, creds config.Credentials) (output.Result, error) {
	checked := !o.NoCheck && !rc.Options.DryRun
	name, saved := config.SavedName(creds.Source)
	now := now(rc)
	var notes []string
	if checked {
		qualifying, err := o.checkCreds(rc, creds)
		if err != nil {
			if saved && qualifying && creds.MarkedClaimable() && creds.Expired(now) && !o.waited {
				return o.replaceExpired(rc, name, creds, err)
			}
			// A recorded claim of a cloud the service has since removed: the fix says so.
			return output.Result{}, assets.WithRecordedClaimGoneFix(rc.GOOSName(), err, qualifying, creds, now)
		}
		if creds.Expired(now) {
			note, recorded, err := o.acceptedAfterExpiry(rc, creds, now)
			if err != nil {
				return output.Result{}, err
			}
			notes = append(notes, note)
			if recorded {
				creds.Options = withClaimed(creds.Options)
			}
		}
	}
	r := rec{cloud: creds.CloudName, action: ActionExisting, source: creds.Source}
	if rc.Options.DryRun {
		r.action = ActionWouldUse
	}
	if saved {
		r.name = name
		r.store, r.dflt = savedPlace(creds, name)
	}
	var warnings, tips []string
	if creds.Unclaimed() {
		r.expires, r.ips = creds.ExpiresAt, creds.DeliveryIPs
		if creds.Expired(now) {
			if !checked {
				warnings = append(warnings, assets.UnclaimedText(rc.GOOSName(), creds, now))
			}
		} else {
			link, err := rc.ClaimURL(creds)
			switch {
			case err != nil:
				warnings = append(warnings, assets.ClaimReadWarning(err))
			case link != "":
				r.claim = link
				tips = append(tips, claimTip(creds.ExpiresAt, now))
			}
		}
		tips = append(tips, recordClaimTip(rc.GOOSName(), creds))
	}
	if flags := o.creatingFlags(); len(flags) > 0 && !o.waited {
		warnings = append(warnings, "Credentials are already set up, so nothing was created and "+strings.Join(flags, ", ")+
			" had no effect: they apply only when cld init creates or connects a cloud.")
	}
	res := output.Object(o.record(r))
	res.DryRun = rc.Options.DryRun
	how := "the service accepts these credentials"
	if !checked {
		how = "not checked"
	}
	res.Outcome = fmt.Sprintf("Using %s from %s; %s; nothing was created.", creds.CloudName, creds.Source, how)
	if o.waited {
		res.Outcome = fmt.Sprintf("Another cld init set up %s while this one waited; using it from %s; nothing was created.", creds.CloudName, creds.Source)
	}
	if rc.Options.DryRun {
		res.Outcome = fmt.Sprintf("Would use %s from %s; nothing was sent or created.", creds.CloudName, creds.Source)
	}
	res.Outcome += strings.Join(notes, "")
	res.Warnings, res.Tips = warnings, tips
	res.NextActions = nextActions()
	return res, nil
}

// checkCreds checks creds with the service as cld whoami does (whoami.PingService), and reports
// whether a failure is the one that shows a cloud no longer works: HTTP 401 with a JSON body in
// the service's error shape ({"error":{"message": ...}}). A 403, a 401 from a gateway or a
// proxy's page, any other status and a network failure are not.
func (o *Options) checkCreds(rc *runctx.Context, creds config.Credentials) (bool, error) {
	cl, err := rc.ClientFor(creds)
	if err != nil {
		return false, err
	}
	return whoami.PingService(rc, cl, creds.CloudName)
}

// acceptedAfterExpiry is what a check that succeeded says about a claimable cloud past its
// expiry, as an outcome sentence, and records it when it is evidence enough: a saved
// configuration marked claimable, accepted more than ClaimedAfter past its expiry, was claimed,
// and claimed=true is added to its address. Within ClaimedAfter, from the environment or -c (never
// written), or not marked claimable, nothing is written and the sentence says why. recorded
// reports whether claimed=true was written in this run.
func (o *Options) acceptedAfterExpiry(rc *runctx.Context, creds config.Credentials, now time.Time) (note string, recorded bool, err error) {
	expiry, _ := creds.Expiry()
	past := now.Sub(expiry)
	name, saved := config.SavedName(creds.Source)
	switch {
	case !saved:
		return " The service still accepts it after its expiry (" + creds.ExpiresAt + "); credentials from " + creds.Source +
			" are never changed, so nothing was recorded.", false, nil
	case !creds.MarkedClaimable():
		return " The service still accepts it after its expiry (" + creds.ExpiresAt + "), but " + name +
			" is not marked as a claimable cloud, so nothing was recorded.", false, nil
	case past <= ClaimedAfter:
		return " The service still accepts it " + assets.TimeLeft(past) + " after its expiry; that proves nothing yet, so nothing was recorded. " +
			"Run cld init again after " + expiry.Add(ClaimedAfter).UTC().Format(time.RFC3339) + " to check it.", false, nil
	}
	if _, err := configcmd.MarkClaimed(rc, name); err != nil {
		return "", false, err
	}
	return claimedNote(name), true, nil
}

// claimedNote is the outcome sentence of a claim recorded in this run.
func claimedNote(name string) string {
	return " It was claimed: the service still accepts it more than 6 hours after its expiry, so claimed=true was recorded in " + name + "."
}

// withClaimed returns opts with claimed=true, as a new map.
func withClaimed(opts map[string]string) map[string]string {
	out := make(map[string]string, len(opts)+1)
	for k, v := range opts {
		out[k] = v
	}
	out[config.ClaimedOption] = "true"
	return out
}

// replaceExpired handles a saved claimable cloud past its expiry that the service rejects with
// its own 401: it no longer works. Off a terminal, at a terminal that cannot prompt, or with
// --claimable, a new claimable cloud is created under the init lock (the default when the dead one
// was the default in effect, none was, or --set-default is given); at a
// terminal that can prompt, after a yes. The old configuration is never touched. Declined, the
// check's error is the run's.
func (o *Options) replaceExpired(rc *runctx.Context, name string, creds config.Credentials, checkErr error) (output.Result, error) {
	if !o.Claimable && interact.Interactive(rc) {
		ok, err := interact.Confirm(rc, "The claimable cloud "+name+" expired on "+creds.ExpiresAt+
			" and the service no longer accepts it. Create a new claimable cloud and make it the default ("+name+" stays saved)?")
		if err != nil {
			return output.Result{}, err
		}
		if !ok {
			return output.Result{}, checkErr
		}
	}
	target, err := o.precheck(rc)
	if err != nil {
		return output.Result{}, err
	}
	o.waited = true // never replace twice in one run
	return o.createLocked(rc, target, name)
}

// wouldCreate is a dry run with nothing configured: nothing is asked, sent or saved.
func (o *Options) wouldCreate(rc *runctx.Context, target *envTarget) output.Result {
	r := rec{name: o.Name, action: ActionWouldCreate, store: o.Store}
	if r.store == "" {
		r.store = configcmd.StoreFile
		if rc.KeychainUsable() {
			r.store = configcmd.StoreKeychain
		}
	}
	if target != nil {
		r.envFile = target.path
	}
	res := output.Object(o.record(r))
	res.DryRun = true
	res.Outcome = "Would create a claimable cloud and save it; nothing was sent or saved."
	if !o.Claimable && interact.Interactive(rc) {
		res.Outcome = "Would ask whether to sign in with a browser, paste an account's CLOUDINARY_URL or create a claimable cloud; nothing was asked, opened, sent or saved."
	}
	return res
}

// createCloud creates a claimable cloud, saves it (the default when makeDefault), writes
// --env-file, and returns the result.
func (o *Options) createCloud(rc *runctx.Context, target *envTarget, makeDefault bool) (output.Result, error) {
	a, err := o.create(rc)
	if err != nil {
		return output.Result{}, err
	}
	host := config.ProvisioningCredentials(rc.Getenv).APIHost
	address := cloudAddress(a, host)
	rc.DeclareSecret(address)
	// A cloud created where nothing worked is made the default: otherwise,
	// with other configurations saved and none the default, the next cld init would find
	// nothing configured and create another cloud. A replacement for a dead cloud that
	// was not the default leaves the default alone (createLocked).
	saved, renamed, err := o.saveCreated(rc, a, address, makeDefault || o.SetDefault)
	if err != nil {
		return output.Result{}, o.unsavedError(rc, a, target, envAddress(a, host), err)
	}
	r := rec{
		name: saved.Name, cloud: a.CloudName, action: ActionCreated, store: saved.Store, dflt: saved.Default,
		source: savedSource(saved), claim: a.ClaimURL, expires: a.ExpiresAt, ips: a.DeliveryIPs, guidance: a.Guidance,
	}
	warnings := append([]string(nil), renamed...)
	warnings = append(warnings, saved.Warnings...)
	warnings = append(warnings, a.warnings...)
	warnings = append(warnings, o.writeEnv(rc, target, envAddress(a, host), &r)...)
	if w := ipv6Warning(a.DeliveryIPs, interfaceAddrs); w != "" {
		warnings = append(warnings, w)
	}
	res := output.Object(o.record(r))
	res.Outcome = "Created the claimable cloud " + a.CloudName + " and saved it as " + saved.Name + where(saved) + "."
	if a.ClaimURL != "" {
		res.Tips = append(res.Tips, claimTip(a.ExpiresAt, now(rc)))
	}
	if a.Guidance != nil && a.Guidance != "" {
		res.Tips = append(res.Tips, "--json shows the service's guidance and the advice for agents.")
	} else {
		res.Tips = append(res.Tips, "--json shows the advice for agents.")
	}
	if saved.Default == configcmd.DefaultNo {
		res.Tips = append(res.Tips, "Make it the default with cld config -d "+saved.Name+", or use it with --profile "+saved.Name+".")
	}
	res.Warnings = warnings
	res.NextActions = nextActions()
	return res, nil
}

// interfaceAddrs lists this machine's interface addresses (net.InterfaceAddrs: no network call);
// tests replace it.
var interfaceAddrs = net.InterfaceAddrs

// ipv6Warning is the warning after a cloud is created whose delivery addresses (ips) has no IPv6
// address while this machine has a public (global unicast, not unique-local) IPv6 address on an
// interface: it may then reach the delivery host over IPv6 from an address not in the list, and
// get 401 with x-cld-error: ACL deny. cld cannot know which address the service sees without
// asking a third party, so it only warns. "" when the list has an IPv6 address, or the machine
// has none, or its addresses cannot be read.
func ipv6Warning(ips []string, addrs func() ([]net.Addr, error)) string {
	for _, s := range ips {
		if ip := net.ParseIP(s); ip != nil && ip.To4() == nil {
			return ""
		}
	}
	list, err := addrs()
	if err != nil {
		return ""
	}
	public := false
	for _, a := range list {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if ip != nil && ip.To4() == nil && ip.IsGlobalUnicast() && !ip.IsPrivate() {
			public = true
			break
		}
	}
	if !public {
		return ""
	}
	to := "the addresses it was created for"
	if len(ips) > 0 {
		to = strings.Join(ips, ", ")
	}
	return "Media is delivered only to " + to + ", but this machine has a public IPv6 address and may reach Cloudinary over IPv6, " +
		"where delivery URLs then answer 401 with x-cld-error: ACL deny; claiming the cloud lifts the restriction " +
		"(a new cloud can also allow an IPv6 address with --ip)."
}

// connect asks for an account's address on the terminal, without showing it, and saves it as
// cld config -n would (checked with the service unless --no-check), always as the default: cld
// init never ends with configurations saved and none the default.
func (o *Options) connect(rc *runctx.Context, target *envTarget) (output.Result, error) {
	answer, err := interact.AskHidden(rc, PasteQuestion, "cld config -n <name> <address>")
	// Declared before anything else, an error included, can show it.
	declarePasted(rc, answer)
	if err != nil {
		return output.Result{}, err
	}
	address := pastedAddress(answer)
	saved, err := configcmd.Save(rc, configcmd.SaveInput{
		Name: o.Name, Address: address, Store: o.Store, SetDefault: true, NoCheck: o.NoCheck,
	})
	if err != nil {
		return output.Result{}, err
	}
	r := rec{
		name: saved.Name, cloud: saved.Cloud, action: ActionConnected, store: saved.Store, dflt: saved.Default,
		source: savedSource(saved),
	}
	if saved.Action == configcmd.ActionUnchanged {
		// A replacement declined, or the address already saved under the name: nothing was
		// written, as cld config -n says.
		res := output.Object(o.record(r))
		res.Outcome = saved.Outcome
		res.Warnings = notDefaultWarning(saved)
		return res, nil
	}
	warnings := append([]string(nil), saved.Warnings...)
	warnings = append(warnings, o.writeEnv(rc, target, address, &r)...)
	warnings = append(warnings, notDefaultWarning(saved)...)
	res := output.Object(o.record(r))
	res.Outcome = "Connected " + saved.Cloud + " and saved it as " + saved.Name + where(saved) + "."
	res.Warnings = warnings
	res.NextActions = nextActions()
	return res, nil
}

// writeEnv writes the CLOUDINARY_URL line to --env-file, when given, and sets r.envFile. A
// failure to write, the cloud being saved already, is a warning: the run still succeeded.
func (o *Options) writeEnv(rc *runctx.Context, target *envTarget, address string, r *rec) []string {
	if target == nil {
		return nil
	}
	warnings, err := writeEnvFile(*target, "CLOUDINARY_URL="+address)
	if err != nil {
		msg := err.Error()
		var e *clierr.Error
		if errors.As(err, &e) {
			msg = e.Message
		}
		return []string{"The CLOUDINARY_URL line was not written: " + msg + " The configuration " + r.name + " is saved; cld whoami shows it."}
	}
	r.envFile = target.path
	if gitIgnored(target.path, homeDir(rc), rc.Getenv("XDG_CONFIG_HOME")) == notIgnored {
		warnings = append(warnings, notIgnoredWarning(target.path))
	}
	return warnings
}

// homeDir is the run's home directory, for git's global files.
func homeDir(rc *runctx.Context) string {
	if rc.HomeDir != "" {
		return rc.HomeDir
	}
	if h := rc.Getenv("HOME"); h != "" || rc.GOOSName() != "windows" {
		return h
	}
	// Git for Windows reads HOME when it is set, else USERPROFILE, which is set outside Git's
	// own shell.
	return rc.Getenv("USERPROFILE")
}

// cloudAddress is the address saved for a created cloud: key, secret and cloud, with the
// options expires_at, delivery_ips (comma-separated) and account_id, as the old CLI saves a
// claimable cloud (the claim link is added by the save, where it is kept), and upload_prefix
// when the cloud was created at an API host other than the default one
// (CLOUDINARY_UPLOAD_PREFIX), so later commands call the host that made it.
func cloudAddress(a answer, apiHost string) string {
	address := credentialsURL(a.APIKey, a.APISecret, a.CloudName)
	var q []string
	add := func(k, v string) {
		if v != "" {
			q = append(q, k+"="+url.QueryEscape(v))
		}
	}
	add("account_id", a.AccountID)
	add("delivery_ips", strings.Join(a.DeliveryIPs, ","))
	add("expires_at", a.ExpiresAt)
	add(config.ClaimableOption, "true")
	if apiHost != "" && apiHost != config.DefaultAPIHost {
		add("upload_prefix", apiHost)
	}
	if len(q) > 0 {
		address += "?" + strings.Join(q, "&")
	}
	return address
}

// envAddress is the address written to --env-file: key, secret and cloud, with upload_prefix
// when the cloud was created at a host other than the default one, so an SDK reading the line
// calls that host too.
func envAddress(a answer, apiHost string) string {
	address := credentialsURL(a.APIKey, a.APISecret, a.CloudName)
	if apiHost != "" && apiHost != config.DefaultAPIHost {
		address += "?upload_prefix=" + url.QueryEscape(apiHost)
	}
	return address
}

// credentialsURL is cloudinary://<key>:<secret>@<cloud>, as the API's api_environment_variable
// writes it.
func credentialsURL(key, secret, cloud string) string {
	return "cloudinary://" + key + ":" + secret + "@" + cloud
}

// MaxNameTries bounds the names a created cloud is saved under when its own is taken: the
// cloud name, then <cloud>-2 up to <cloud>-<MaxNameTries>.
const MaxNameTries = 9

// saveCreated saves a cloud just created (never replacing a configuration). When --name was
// not given and the cloud's name is taken (CONFLICT: a configuration of that name, or of
// <name>:claim, is saved), it is saved under <cloud>-2, <cloud>-3 ... up to MaxNameTries, with
// a warning saying which name was used and why: the cloud exists now, and refusing to save it
// would lose it. A taken --name never gets here: precheck refuses it before the request.
func (o *Options) saveCreated(rc *runctx.Context, a answer, address string, setDefault bool) (configcmd.Saved, []string, error) {
	in := configcmd.SaveInput{
		Name: o.Name, Address: address, Store: o.Store, SetDefault: setDefault,
		NoCheck: true, Claim: a.ClaimURL, NewOnly: true,
	}
	for n := 2; ; n++ {
		saved, err := configcmd.Save(rc, in)
		if err == nil {
			var warnings []string
			if in.Name != o.Name {
				warnings = []string{"The name " + a.CloudName + " is taken by a saved configuration, so the new cloud was saved as " + saved.Name + "."}
			}
			return saved, warnings, nil
		}
		var e *clierr.Error
		if o.NameSet || n > MaxNameTries || rc.Context().Err() != nil || !errors.As(err, &e) || e.Code != clierr.Conflict {
			return configcmd.Saved{}, nil, err
		}
		in.Name = a.CloudName + "-" + strconv.Itoa(n)
	}
}

// unsavedError is the error of a created cloud that could not be saved. The cloud exists, so
// the error keeps what a person needs to keep it: it says the cloud was created and not saved,
// with the save's reason, and gives the claim link (shown in full, as cld init shows it; it is
// not declared secret). The API secret is in no part of it. With --env-file the CLOUDINARY_URL
// line is still written, since that file is then the only copy of the credentials, and the
// error says whether it was. The claim link goes last in the message, so no punctuation
// follows it. A cancelled run is CANCELLED with the same message; anything else is IO.
func (o *Options) unsavedError(rc *runctx.Context, a answer, target *envTarget, envAddr string, err error) error {
	cancelled := rc.Context().Err() != nil
	msg := "The claimable cloud " + a.CloudName + " was created but could not be saved."
	var e *clierr.Error
	if errors.As(err, &e) {
		msg += " " + e.Message
	}
	wrote := false
	if target != nil {
		if warnings, werr := writeEnvFile(*target, "CLOUDINARY_URL="+envAddr); werr == nil {
			wrote = true
			msg += " The CLOUDINARY_URL line was written to " + target.path + ", the only copy of its credentials."
			// The file is the only copy of the secret: its warnings (readable by others, not
			// ignored by git) go on the summary beside the error, as writeEnv gives them.
			if gitIgnored(target.path, homeDir(rc), rc.Getenv("XDG_CONFIG_HOME")) == notIgnored {
				warnings = append(warnings, notIgnoredWarning(target.path))
			}
			for _, w := range warnings {
				rc.Warn(w)
			}
		} else {
			msg += " The CLOUDINARY_URL line could not be written to " + target.path + " either."
		}
	}
	var fix string
	switch {
	case a.ClaimURL != "":
		if wrote {
			msg += " To keep the cloud, a person can open its claim link: " + a.ClaimURL
			fix = "Give the claim link in the message to a person to keep the cloud, and use the CLOUDINARY_URL line in " + target.path +
				"; save it with cld config -n <name> <address> once the config directory can be written."
		} else {
			msg += " Its API secret was not saved and is not shown; to keep the cloud, a person can open its claim link: " + a.ClaimURL
			fix = "Give the claim link in the message to a person to keep the cloud. Then fix what stopped the save and run cld init again; --store file saves in the config file, --name chooses another name."
			if cancelled {
				// The run was stopped, not refused: running it again would only create a
				// second cloud, so the fix keeps to this one.
				fix = "Give the claim link in the message to a person to keep this cloud; once claimed, its credentials are in the Cloudinary console. Running cld init again would create another cloud."
			}
		}
	case wrote:
		fix = "Use the CLOUDINARY_URL line in " + target.path + ", or save it with cld config -n <name> <address> once the config directory can be written."
	default:
		msg += " It cannot be used, so it is lost."
		fix = "Run cld init again for another cloud; pass --store file to save in the config file, or --name to choose another name."
	}
	code := clierr.IO
	if cancelled {
		code = clierr.Cancelled
	}
	n := clierr.New(code, msg)
	n.Fix = fix
	return n
}

// savedSource is the source later commands report for a saved configuration, as cld whoami
// says it.
func savedSource(s configcmd.Saved) string {
	if s.Default == configcmd.DefaultMade || s.Default == configcmd.DefaultAlready {
		return config.DefaultSource(s.Name)
	}
	return config.ProfileSource(s.Name)
}

// where says where the secret went, and what became of the default.
func where(s configcmd.Saved) string {
	place := ", with the secret in the config file"
	if s.Store == configcmd.StoreKeychain {
		place = ", with the secret in the keychain"
	}
	switch s.Default {
	case configcmd.DefaultMade:
		return place + "; it is now the default"
	case configcmd.DefaultAlready:
		return place + "; it is the default"
	}
	return place + "; it is not the default"
}

// notDefaultWarning warns when the saved configuration did not become the default: commands
// without --profile do not use it, and cld init would set up another.
func notDefaultWarning(s configcmd.Saved) []string {
	if s.Default != configcmd.DefaultNo {
		return nil
	}
	return []string{s.Name + " is not the default, so commands use it only with --profile " + s.Name +
		"; make it the default with cld config -d " + s.Name + "."}
}

// claimTip tells the reader to give the claim link to a person within the time left.
func claimTip(expires string, now time.Time) string {
	when := "before it expires"
	if t, err := time.Parse(time.RFC3339, expires); err == nil {
		when = "within " + assets.TimeLeft(t.Sub(now)) + " (by " + expires + ")"
		if !now.Before(t) {
			when = "now: the expiry the service gave, " + expires + ", has already passed, so it may no longer work"
		}
	}
	return "Give the claim link to a person and ask them to open it " + when +
		": claiming keeps the cloud and lifts the delivery restriction; unclaimed, it is removed with everything in it."
}

// nextActions are what to run after cld init.
func nextActions() []output.NextAction {
	return []output.NextAction{
		{Command: "cld upload <file>", Kind: output.ActionTemplate, Description: "Upload a first asset."},
		{Command: "cld whoami", Kind: output.ActionRun, Description: "Check which credentials are in use."},
	}
}

// now is the run's clock.
func now(rc *runctx.Context) time.Time {
	if rc.Now != nil {
		return rc.Now()
	}
	return time.Now()
}

// declarePasted declares a pasted answer secret: the whole of it, and the secret of the
// address in it.
func declarePasted(rc *runctx.Context, answer string) {
	if strings.TrimSpace(answer) == "" {
		return
	}
	rc.DeclareSecret(strings.TrimSpace(answer))
	declareAddresses(rc, answer)
}

// pastedAddress is the address in a pasted answer: as it is, or after CLOUDINARY_URL= (with an
// "export " before it), without surrounding quotes.
func pastedAddress(answer string) string {
	s := strings.TrimSpace(answer)
	s = strings.TrimSpace(strings.TrimPrefix(s, "export "))
	if rest, ok := strings.CutPrefix(s, "CLOUDINARY_URL"); ok {
		if rest = strings.TrimSpace(rest); strings.HasPrefix(rest, "=") {
			s = strings.TrimSpace(rest[1:])
		}
	}
	return strings.Trim(s, `"'`)
}
