package configcmd

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/mask"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/suggest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Reading never locks, writes, creates anything, calls the network or calls the keychain: it reads
// both files through config.Store.Read and ReadProfiles and the environment through the run
// context.

// store returns the Store of the run's config file.
func store(rc *runctx.Context) *config.Store {
	return config.NewStore(rc.Getenv, rc.HomeDir)
}

// declareAddress declares a cloudinary:// address secret, its secret part, and the basic-auth
// value made from its key pair, so none can reach a stream. Values the runner would not mask
// (shorter than 8 bytes) are dropped by the runner.
func declareAddress(rc *runctx.Context, address string) {
	if strings.TrimSpace(address) == "" {
		return
	}
	rc.DeclareSecret(address)
	if s, ok := mask.URLSecret(address); ok {
		rc.DeclareSecret(s)
	}
	if u, err := url.Parse(strings.TrimSpace(address)); err == nil {
		if u.User != nil {
			if p, ok := u.User.Password(); ok {
				rc.DeclareSecret(p)
			}
		}
		for k, vs := range u.Query() {
			if secretOption(k) {
				for _, v := range vs {
					rc.DeclareSecret(v)
				}
			}
		}
	}
}

// entry is one configuration as the command shows it.
type entry struct {
	typ   string // TypeAPIKey, TypeOAuth or TypeUnusable
	cloud string
	key   string
	// opts are the address's options (query parameters, and secure_distribution from a path).
	opts map[string]string
	// signIn is set for a configuration made by cld login: it has no secret.
	signIn bool
}

// classify reads an address the way the listing shows it: an API-key address that
// config.ParseURL accepts, an old browser sign-in (an oauth_token parameter and no key), or
// unusable. It never keeps the address itself.
func classify(raw string) entry {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, config.Scheme) {
		return entry{typ: TypeUnusable}
	}
	key, secret := "", ""
	if u.User != nil {
		key = u.User.Username()
		secret, _ = u.User.Password()
	}
	opts := firstValues(u.RawQuery)
	if key == "" && secret == "" && opts["oauth_token"] != "" {
		return entry{typ: TypeOAuth, cloud: u.Hostname(), opts: opts}
	}
	c, err := config.ParseURL(raw, "")
	if err != nil {
		return entry{typ: TypeUnusable}
	}
	return fromCredentials(c)
}

// fromCredentials is the entry of resolved credentials.
func fromCredentials(c config.Credentials) entry {
	opts := make(map[string]string, len(c.Options)+2)
	for k, v := range c.Options {
		if v != "" {
			opts[k] = v
		}
	}
	if _, ok := opts["secure_distribution"]; !ok && c.Delivery.SecureDistribution != "" {
		// From the address's path, which also turns private_cdn on (config.ParseURL).
		opts["secure_distribution"] = c.Delivery.SecureDistribution
		if _, ok := opts["private_cdn"]; !ok && c.Delivery.PrivateCDN {
			opts["private_cdn"] = "true"
		}
	}
	return entry{typ: TypeAPIKey, cloud: c.CloudName, key: c.APIKey, opts: opts}
}

// firstValues returns the first non-empty value of each query parameter, as config.ParseURL
// reads them.
func firstValues(rawQuery string) map[string]string {
	opts := map[string]string{}
	values, _ := url.ParseQuery(rawQuery)
	for k, vs := range values {
		for _, v := range vs {
			if v != "" {
				opts[k] = v
				break
			}
		}
	}
	return opts
}

// memberEntry classifies a member of the file: a value that is not text is unusable.
func memberEntry(m config.Member) entry {
	if !m.IsString {
		return entry{typ: TypeUnusable}
	}
	return classify(m.Str)
}

// secretOption reports whether an option's value is secret: a name that looks secret to the
// transport (token, secret, password...), or the old CLI's own secret keys.
func secretOption(name string) bool {
	return transport.SecretName(name) || name == "oauth_token" || name == "refresh_token"
}

// displayOption is an option's value as shown: **** for a secret option, and any user
// information of an address (a proxy's password) removed.
func displayOption(rc *runctx.Context, name, value string) string {
	if secretOption(name) {
		rc.DeclareSecret(value)
		return HiddenSecret
	}
	if strings.Contains(value, "@") {
		if u, err := url.Parse(value); err == nil && u.User != nil && u.Host != "" {
			if p, ok := u.User.Password(); ok {
				rc.DeclareSecret(p)
			}
			rc.DeclareSecret(u.User.String())
			u.User = nil
			return u.String()
		}
		// "user:pass@host" with no scheme, as transport.DisplayHost reads it.
		if at := strings.LastIndex(value, "@"); at > 0 && !strings.Contains(value[:at], "/") {
			rc.DeclareSecret(value[:at])
			return value[at+1:]
		}
	}
	return value
}

// detailRecord is the detail view of one configuration: the fixed fields, then every other
// non-empty option in name order. api_secret is always ****.
func detailRecord(rc *runctx.Context, name, source, store string, e entry, isDefault, active bool) output.Record {
	fields := []output.Field{
		{Name: FieldName, Value: name},
		{Name: FieldType, Value: e.typ},
		{Name: FieldCloudName, Value: e.cloud},
		{Name: FieldAPIKey, Value: e.key},
		{Name: FieldAPISecret, Value: HiddenSecret},
		{Name: FieldSource, Value: source},
		{Name: FieldStore, Value: store},
		{Name: FieldDefault, Value: isDefault},
		{Name: FieldActive, Value: active},
	}
	if e.signIn {
		// A sign-in has no key or secret: those fields cannot apply and are left out, in
		// every output mode alike (as whoami does).
		fields = append(fields[:3], fields[5:]...)
	}
	fixed := detailFields()
	names := make([]string, 0, len(e.opts))
	for k, v := range e.opts {
		if v != "" && !slices.Contains(fixed, k) && k != FieldAction {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	for _, k := range names {
		fields = append(fields, output.Field{Name: k, Value: displayOption(rc, k, e.opts[k])})
	}
	return output.NewRecord(FieldName, fields...)
}

// selection is which configuration a command would use now, found by the order of
// config.Resolve without parsing any address, so an unusable or browser sign-in entry that
// would be chosen is still marked.
type selection struct {
	source string // SourceSaved, SourceCommandLine, SourceEnvironment, or "" for none
	name   string // the saved name, for SourceSaved
	store  string // StoreKeychain or StoreFile, for SourceSaved
}

func selected(rc *runctx.Context, v view) selection {
	d, p := v.d, v.p
	if name := rc.Options.Profile; name != "" {
		if rc.CredentialsURL != "" {
			return selection{}
		}
		if _, ok := p.Get(name); ok {
			return selection{source: SourceSaved, name: name, store: StoreKeychain}
		}
		if _, ok := p.SignInProfile(name); ok {
			return selection{source: SourceSaved, name: name, store: storeSignIn}
		}
		if config.Reserved(name) {
			return selection{}
		}
		if m, ok := d.Get(name); ok && m.IsString {
			return selection{source: SourceSaved, name: name, store: StoreFile}
		}
		return selection{}
	}
	if rc.CredentialsURL != "" {
		return selection{source: SourceCommandLine}
	}
	if def := p.Default(); def != "" {
		return selection{source: SourceSaved, name: def, store: defaultStore(d, p)}
	}
	if def := d.Default(); def != "" {
		if _, ok := p.Get(def); ok {
			// In both files: the keychain one, as config.Resolve reads it.
			return selection{source: SourceSaved, name: def, store: StoreKeychain}
		}
		if _, ok := p.SignInProfile(def); ok {
			return selection{source: SourceSaved, name: def, store: storeSignIn}
		}
		if m, ok := d.Get(def); ok && m.IsString {
			return selection{source: SourceSaved, name: def, store: StoreFile}
		}
	}
	if config.EnvConfigured(rc.Getenv) {
		return selection{source: SourceEnvironment}
	}
	return selection{}
}

// envEntry is the environment's configuration, as the (environment) row shows it.
func envEntry(rc *runctx.Context) entry {
	if raw := rc.Getenv("CLOUDINARY_URL"); raw != "" {
		return classify(raw)
	}
	return entry{typ: TypeAPIKey, cloud: rc.Getenv("CLOUDINARY_CLOUD_NAME")}
}

// listRow is one row of -ls.
func listRow(name, source, store string, e entry, isDefault, active bool) output.Record {
	return output.NewRecord(FieldName,
		output.Field{Name: FieldName, Value: name},
		output.Field{Name: FieldCloudName, Value: e.cloud},
		output.Field{Name: FieldType, Value: e.typ},
		output.Field{Name: FieldSource, Value: source},
		output.Field{Name: FieldStore, Value: store},
		output.Field{Name: FieldDefault, Value: isDefault},
		output.Field{Name: FieldActive, Value: active},
	)
}

// declareMembers declares the secrets of every text member of d, so none can reach a stream
// even through a message the command did not expect to carry it.
func declareMembers(rc *runctx.Context, d *config.Doc) {
	for _, m := range d.Members() {
		if m.IsString && !config.Reserved(m.Key) {
			declareAddress(rc, m.Str)
		}
	}
}

// list is -ls: the command-line row, the environment row, then each saved configuration of the
// old config file in file order, as the old CLI lists them, then each configuration saved in the
// keychain, by name. The keychain is not called: its secrets are **** like any other.
func list(rc *runctx.Context) (output.Result, error) {
	v, err := readView(store(rc), true)
	if err != nil {
		return output.Result{}, err
	}
	d, p := v.d, v.p
	declareMembers(rc, d)
	sel := selected(rc, v)
	var rows []output.Record
	if rc.CredentialsURL != "" {
		rows = append(rows, listRow(RowCommandLine, SourceCommandLine, "", classify(rc.CredentialsURL), false, sel.source == SourceCommandLine))
	}
	if config.EnvConfigured(rc.Getenv) {
		rows = append(rows, listRow(RowEnvironment, SourceEnvironment, "", envEntry(rc), false, sel.source == SourceEnvironment))
	}
	def, defStore := effectiveDefault(d, p), defaultStore(d, p)
	is := func(name, store string) (isDefault, active bool) {
		return name == def && store == defStore, sel.source == SourceSaved && sel.name == name && sel.store == store
	}
	saved := 0
	var both []string
	for _, name := range d.Names() {
		_, inK := p.Get(name)
		_, inS := p.SignInProfile(name)
		if inK || inS {
			// Hand-edited into both files: the keychain one is used, so it is the one listed.
			both = append(both, name)
			continue
		}
		m, _ := d.Get(name)
		isDefault, active := is(name, StoreFile)
		rows = append(rows, listRow(name, SourceSaved, StoreFile, memberEntry(m), isDefault, active))
		saved++
	}
	for _, name := range p.KeychainNames() {
		prof, _ := p.Get(name)
		isDefault, active := is(name, StoreKeychain)
		rows = append(rows, listRow(name, SourceSaved, StoreKeychain, keychainEntry(name, prof), isDefault, active))
		saved++
	}
	for _, name := range p.Names() {
		if _, ok := p.SignInProfile(name); !ok {
			continue
		}
		isDefault, active := is(name, storeSignIn)
		rows = append(rows, listRow(name, SourceSaved, shownStore(p, name, storeSignIn), signInEntry(p, name), isDefault, active))
		saved++
	}
	res := output.List(rows...)
	res.Warnings = v.warnings()
	for _, name := range both {
		which := "the one saved in the keychain"
		if _, ok := p.SignInProfile(name); ok {
			which = "the one signed in with cld login"
		}
		res.Warnings = append(res.Warnings, "The name "+name+" is in both cld-profiles.json and "+store(rc).Path+
			"; commands use "+which+", listed here. cld config -rm "+name+" removes both.")
	}
	if len(rows) == 0 {
		res.Outcome = "No saved configurations."
		res.Tips = []string{"Save one with cld config -n <name> <address>."}
		return res, nil
	}
	res.Outcome = listOutcome(saved, def, sel)
	if saved == 0 {
		res.Tips = []string{"Save a configuration with cld config -n <name> <address>."}
	}
	return res, nil
}

func listOutcome(saved int, def string, sel selection) string {
	var b strings.Builder
	switch saved {
	case 0:
		b.WriteString("No saved configurations")
	case 1:
		b.WriteString("1 saved configuration")
	default:
		fmt.Fprintf(&b, "%d saved configurations", saved)
	}
	if def != "" {
		b.WriteString("; the default is " + def)
	} else if saved > 0 {
		b.WriteString("; no default")
	}
	switch sel.source {
	case SourceSaved:
		b.WriteString("; in use: " + sel.name)
	case SourceCommandLine:
		b.WriteString("; in use: the -c address")
	case SourceEnvironment:
		b.WriteString("; in use: the environment")
	default:
		b.WriteString("; none is in use")
	}
	b.WriteString(".")
	return b.String()
}

// showSaved is -s NAME: the detail view of one saved configuration.
// A configuration saved in the keychain is shown from its address without the secret; the
// keychain is not called.
func showSaved(rc *runctx.Context, name string) (output.Result, error) {
	v, err := readView(store(rc), true)
	if err != nil {
		return output.Result{}, err
	}
	d, p := v.d, v.p
	declareMembers(rc, d)
	where := storeOf(d, p, name)
	var e entry
	switch where {
	case StoreKeychain:
		prof, _ := p.Get(name)
		e = keychainEntry(name, prof)
	case StoreFile:
		m, _ := savedMember(d, name)
		e = memberEntry(m)
	case storeSignIn:
		e = signInEntry(p, name)
	default:
		return output.Result{}, notFound(name, v)
	}
	sel := selected(rc, v)
	active := sel.source == SourceSaved && sel.name == name && sel.store == where
	isDefault := effectiveDefault(d, p) == name && defaultStore(d, p) == where
	res := output.Object(detailRecord(rc, name, SourceSaved, shownStore(p, name, where), e, isDefault, active))
	res.Outcome = showOutcome(name, e, active)
	res.Warnings = v.warnings()
	if e.typ == TypeUnusable {
		res.Warnings = append(res.Warnings, "The saved configuration "+name+" is not a usable cloudinary:// address; cld cannot use it.")
	}
	return res, nil
}

func showOutcome(name string, e entry, active bool) string {
	what := "the cloud " + e.cloud
	switch e.typ {
	case TypeUnusable:
		what = "an unusable value"
	case TypeOAuth:
		what = "a browser sign-in to " + e.cloud
		if acct := e.opts[FieldAccountID]; acct != "" {
			what = "a sign-in to " + e.cloud + ", in account " + acct
		}
	}
	state := "not in use"
	if active {
		state = "in use"
	}
	return fmt.Sprintf("The saved configuration %s holds %s; it is %s.", name, what, state)
}

// savedMember returns the saved configuration name: a member that is not reserved.
func savedMember(d *config.Doc, name string) (config.Member, bool) {
	if config.Reserved(name) {
		return config.Member{}, false
	}
	return d.Get(name)
}

// listedNames is how many saved names a not-found fix lists when none is close.
const listedNames = 5

// notFound is the NOT_FOUND error for a name that is saved in neither store: the closest names,
// and -ls.
func notFound(name string, v view) *clierr.Error {
	e := clierr.New(clierr.NotFound, "No saved configuration named "+name+".")
	names := allNames(v.d, v.p)
	near := suggest.Closest(name, names)
	switch {
	case len(near) > 0:
		e.Fix = "Did you mean " + orList(near) + "? Run cld config -ls to see the saved configurations."
	case len(names) == 0:
		e.Fix = "No configurations are saved; save one with cld config -n <name> <address>, and run cld config -ls to see them."
	case len(names) <= listedNames:
		e.Fix = "The saved names are " + strings.Join(names, ", ") + "; run cld config -ls to see them."
	default:
		e.Fix = "Run cld config -ls to see the saved configurations."
	}
	return e
}

// orList joins names as "a", "a or b", "a, b or c".
func orList(names []string) string {
	if len(names) == 1 {
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}

// showActive is bare `cld config`: the configuration every other command would use, resolved
// as they resolve it. None is AUTH_MISSING, unchanged. For a configuration saved in the keychain
// the keychain is not called (rc.CredentialsWithoutSecret): the secret is **** either way.
func showActive(rc *runctx.Context) (output.Result, error) {
	creds, err := rc.CredentialsWithoutSecret()
	if err != nil {
		return output.Result{}, err
	}
	e := fromCredentials(creds)
	name, source, where, isDefault := RowEnvironment, SourceEnvironment, "", false
	switch saved, ok := config.SavedName(creds.Source); {
	case ok:
		v, err := readView(store(rc), true)
		if err != nil {
			return output.Result{}, err
		}
		where = StoreFile
		switch {
		case creds.Keychain != "":
			where = StoreKeychain
		case creds.SignIn != "":
			where = storeSignIn
			e = signInEntry(v.p, saved)
		}
		name, source = saved, SourceSaved
		isDefault = effectiveDefault(v.d, v.p) == saved && defaultStore(v.d, v.p) == where
		where = shownStore(v.p, saved, where)
	case creds.Source == config.SourceFlagURL:
		name, source = RowCommandLine, SourceCommandLine
	}
	res := output.Object(detailRecord(rc, name, source, where, e, isDefault, true))
	switch source {
	case SourceSaved:
		res.Outcome = fmt.Sprintf("Using the saved configuration %s, for the cloud %s.", name, e.cloud)
	case SourceCommandLine:
		res.Outcome = fmt.Sprintf("Using the -c address, for the cloud %s.", e.cloud)
	default:
		res.Outcome = fmt.Sprintf("Using the environment, for the cloud %s.", e.cloud)
	}
	return res, nil
}
