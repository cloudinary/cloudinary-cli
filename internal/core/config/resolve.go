package config

import (
	"errors"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/suggest"
)

// Source values recorded in Credentials.Source.
const (
	SourceFlagURL       = "flag:-c"
	SourceEnvURL        = "env:CLOUDINARY_URL"
	SourceEnvSplit      = "env:CLOUDINARY_CLOUD_NAME"
	sourceProfilePrefix = "flag:--profile "
	sourceConfigPrefix  = "config:"
	sourceDefaultSuffix = " (default)"
)

// ProfileSource returns the Source for a configuration named with --profile.
func ProfileSource(name string) string { return sourceProfilePrefix + name }

// DefaultSource returns the Source for the default saved configuration.
func DefaultSource(name string) string { return sourceConfigPrefix + name + sourceDefaultSuffix }

// SavedName returns the saved configuration name a Source names (ProfileSource or
// DefaultSource), and whether it names one; any other Source gives "", false.
func SavedName(source string) (string, bool) {
	if name, ok := strings.CutPrefix(source, sourceProfilePrefix); ok {
		return name, true
	}
	if rest, ok := strings.CutPrefix(source, sourceConfigPrefix); ok {
		if name, ok := strings.CutSuffix(rest, sourceDefaultSuffix); ok {
			return name, true
		}
	}
	return "", false
}

// missingFix is the fix when no credentials are found anywhere.
const missingFix = "Run cld init (a temporary cloud, no account needed) or cld login (browser sign-in), set CLOUDINARY_URL=" + URLShape +
	", or pass --profile <name> to use a saved configuration."

// listedNames is how many saved names an unknown-name fix lists when none is close.
const listedNames = 5

// envOptions are the CLOUDINARY_* variables read, as options, with the split environment form.
var envOptions = []string{
	"upload_prefix", "api_proxy", "secure_distribution", "cname", "private_cdn",
	"cdn_subdomain", "secure_cdn_subdomain", "secure", "signature_algorithm",
}

// Inputs are what Resolve looks at.
type Inputs struct {
	// Profile is --profile (or -C): a saved configuration name.
	Profile string
	// URL is -c: a cloudinary:// address.
	URL string
	// Getenv reads the environment; nil is an empty environment.
	Getenv func(string) string
	// HomeDir is the user's home directory; "" looks it up with os.UserHomeDir.
	HomeDir string
	// GOOS is the platform the names in a fix are quoted for (shellword); "" is runtime.GOOS.
	GOOS string
}

// Resolve returns the credentials by the order of precedence, first match wins:
//
//  1. Profile, a saved configuration: looked up in cld-profiles.json, then in the old config
//     file (an unknown name is USAGE with the closest names of both);
//  2. URL, a cloudinary:// address given on the command line;
//  3. the default in cld-profiles.json, when it names a profile there;
//  4. the default in the old config file; a name it shares with cld-profiles.json is the
//     keychain configuration, as at step 1;
//  5. CLOUDINARY_URL;
//  6. CLOUDINARY_CLOUD_NAME with CLOUDINARY_API_KEY and CLOUDINARY_API_SECRET, and optionally
//     CLOUDINARY_UPLOAD_PREFIX and the other CLOUDINARY_* options.
//
// A configuration saved in the keychain comes back with Keychain set to its name and no
// APISecret: Resolve never calls the keychain, and the caller reads the secret. Nothing found is
// AUTH_MISSING. Profile and URL together is USAGE. The files are read only for steps 1, 3 and 4,
// with no lock. The old config file unreadable or malformed at step 4 is that IO error rather
// than a fall through to the environment. cld-profiles.json unreadable, malformed or of another
// version is that IO error at steps 1 and 3, whatever would have matched later: it may hold the
// name, or a default that outranks the old file and the environment, and running against
// another account is worse than failing. Only -c (step 2) does not read it.
func Resolve(in Inputs) (Credentials, error) {
	getenv := in.Getenv
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	if in.Profile != "" && in.URL != "" {
		e := clierr.New(clierr.Usage, "--profile and -c both choose the credentials.")
		e.Fix = "Pass only one of --profile and -c."
		return Credentials{}, e
	}
	goos := in.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	path := Path(getenv, in.HomeDir)
	if in.Profile != "" {
		p, err := LoadProfiles(ProfilesPath(path))
		if err != nil {
			return Credentials{}, err
		}
		if prof, ok := p.Get(in.Profile); ok {
			return ParseKeychainAddress(prof.Address, ProfileSource(in.Profile), in.Profile)
		}
		if _, ok := p.SignInProfile(in.Profile); ok {
			return signInCredentials(p, in.Profile, ProfileSource(in.Profile), getenv)
		}
		f, err := Load(path)
		if err != nil {
			return Credentials{}, err
		}
		raw, ok := f.Lookup(in.Profile)
		if !ok && f.NotAddress(in.Profile) {
			e := clierr.New(clierr.IO, "The saved configuration "+in.Profile+" in "+f.Path+" is not a cloudinary:// address.")
			e.Fix = "Save it as a cloudinary://<api_key>:<api_secret>@<cloud_name> string, or pass another --profile; cld did not change the file."
			return Credentials{}, e
		}
		if !ok {
			return Credentials{}, unknownProfile(in.Profile, f, p)
		}
		return ParseURL(raw, ProfileSource(in.Profile))
	}
	if in.URL != "" {
		return ParseURL(in.URL, SourceFlagURL)
	}
	p, err := LoadProfiles(ProfilesPath(path))
	if err != nil {
		return Credentials{}, err
	}
	if name := p.Default(); name != "" {
		if _, ok := p.SignInProfile(name); ok {
			return signInCredentials(p, name, DefaultSource(name), getenv)
		}
		prof, _ := p.Get(name)
		return ParseKeychainAddress(prof.Address, DefaultSource(name), name)
	}
	f, err := Load(path)
	if err != nil {
		return Credentials{}, err
	}
	if name := f.Default(); name != "" {
		if prof, ok := p.Get(name); ok {
			// The name is in both files (only by editing them by hand): it means the keychain
			// configuration, as it does with --profile (step 1).
			return ParseKeychainAddress(prof.Address, DefaultSource(name), name)
		}
		if _, ok := p.SignInProfile(name); ok {
			return signInCredentials(p, name, DefaultSource(name), getenv)
		}
		raw, _ := f.Lookup(name)
		return ParseURL(raw, DefaultSource(name))
	}
	if raw := getenv("CLOUDINARY_URL"); raw != "" {
		return ParseURL(raw, SourceEnvURL)
	}
	c, err := fromSplitEnv(getenv)
	if NothingConfigured(err) {
		// Saved configurations with none chosen are a setup, not nothing: the error stays
		// AUTH_MISSING for every command, and says which names are saved.
		names := append(f.Names(), p.Names()...)
		if len(names) > 0 {
			return Credentials{}, &savedNoDefault{e: noDefaultError(goos, names), names: names}
		}
		if f.HasMembers() {
			// A config file holding only __default__, or only values that are not addresses:
			// a broken setup, never "nothing configured".
			e := clierr.New(clierr.AuthMissing, "No Cloudinary credentials were found: "+f.Path+" holds no usable configuration.")
			e.Fix = "Save one with cld config -n <name> <address>, or set CLOUDINARY_URL=" + URLShape + "; cld did not change " + f.Path + "."
			return Credentials{}, e
		}
	}
	return c, err
}

// ProfilesSkipped is the warning of a listing that skipped a cld-profiles.json it could not
// read: the error's message (which names the file and never holds an address), and what that
// means.
func ProfilesSkipped(err error) string {
	msg := "cld-profiles.json could not be read."
	var e *clierr.Error
	if errors.As(err, &e) && e.Message != "" {
		msg = e.Message
	}
	return msg + " Its configurations, saved in the keychain, were skipped; fix or remove the file to use them again."
}

// EnvConfigured reports whether the environment configures credentials, as Resolve's steps 4
// and 5 see it: CLOUDINARY_URL is set, or CLOUDINARY_CLOUD_NAME, CLOUDINARY_API_KEY and
// CLOUDINARY_API_SECRET all are. It does not check that the values parse. A nil getenv is an
// empty environment. The old CLI's default rule asks this question (save_named_config).
func EnvConfigured(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	if getenv("CLOUDINARY_URL") != "" {
		return true
	}
	return getenv("CLOUDINARY_CLOUD_NAME") != "" && getenv("CLOUDINARY_API_KEY") != "" &&
		getenv("CLOUDINARY_API_SECRET") != ""
}

// fromSplitEnv reads CLOUDINARY_CLOUD_NAME, CLOUDINARY_API_KEY and CLOUDINARY_API_SECRET.
func fromSplitEnv(getenv func(string) string) (Credentials, error) {
	cloud := getenv("CLOUDINARY_CLOUD_NAME")
	key := getenv("CLOUDINARY_API_KEY")
	secret := getenv("CLOUDINARY_API_SECRET")
	if cloud == "" {
		if key != "" || secret != "" {
			// Part of the split form without the cloud name: a broken setup, never "nothing".
			var set []string
			if key != "" {
				set = append(set, "CLOUDINARY_API_KEY")
			}
			if secret != "" {
				set = append(set, "CLOUDINARY_API_SECRET")
			}
			verb := " is"
			if len(set) > 1 {
				verb = " are"
			}
			e := clierr.New(clierr.AuthMissing, strings.Join(set, " and ")+verb+" set, but CLOUDINARY_CLOUD_NAME is not.")
			e.Fix = "Set CLOUDINARY_CLOUD_NAME too, or set CLOUDINARY_URL=" + URLShape + "."
			return Credentials{}, e
		}
		e := clierr.New(clierr.AuthMissing, "No Cloudinary credentials were found.")
		e.Fix = missingFix
		return Credentials{}, &noCredentials{e}
	}
	var missing []string
	if key == "" {
		missing = append(missing, "CLOUDINARY_API_KEY")
	}
	if secret == "" {
		missing = append(missing, "CLOUDINARY_API_SECRET")
	}
	if len(missing) > 0 {
		verb := " is not."
		if len(missing) > 1 {
			verb = " are not."
		}
		e := clierr.New(clierr.AuthMissing, "CLOUDINARY_CLOUD_NAME is set, but "+strings.Join(missing, " and ")+verb)
		e.Fix = "Set " + strings.Join(missing, " and ") + " too, or set CLOUDINARY_URL=" + URLShape + "."
		return Credentials{}, e
	}
	opts := map[string]string{}
	for _, name := range envOptions {
		if v := getenv("CLOUDINARY_" + strings.ToUpper(name)); v != "" {
			opts[name] = v
		}
	}
	c := Credentials{CloudName: cloud, APIKey: key, APISecret: secret, Source: SourceEnvSplit, Options: opts}
	c.applyOptions()
	return c, nil
}

// unknownProfile is the USAGE error for a saved name that does not exist.
func unknownProfile(name string, f *File, p *Profiles) *clierr.Error {
	e := clierr.New(clierr.Usage, "No saved configuration named "+name+".")
	names := append(f.Names(), p.Names()...)
	slices.Sort(names)
	switch near := suggest.Closest(name, names); {
	case len(names) == 0:
		e.Fix = "No configurations are saved in " + f.Path + "; set CLOUDINARY_URL=" + URLShape + " instead."
	case len(near) > 0:
		e.Fix = "Did you mean " + orList(near) + "? Pass --profile with a saved name."
	case len(names) <= listedNames:
		e.Fix = "Pass --profile with a saved name: " + strings.Join(names, ", ") + "."
	default:
		e.Fix = "Pass --profile with a saved name, such as " + strings.Join(names[:listedNames], ", ") + "."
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

// noCredentials is the AUTH_MISSING error of a Resolve that found nothing configured anywhere:
// no saved name, no default, no address and no environment. It unwraps to its *clierr.Error, so
// every caller reads it as that; NothingConfigured tells it from the other AUTH_MISSING errors
// (a partial environment, a browser sign-in, a keychain without the secret), which all mean a
// setup that exists but does not work.
type noCredentials struct{ e *clierr.Error }

func (n *noCredentials) Error() string { return n.e.Error() }
func (n *noCredentials) Unwrap() error { return n.e }

// NothingConfigured reports whether err is Resolve's error for credentials configured nowhere:
// nothing named on the command line, no configuration saved in either file, and none of
// CLOUDINARY_URL, CLOUDINARY_CLOUD_NAME, CLOUDINARY_API_KEY and CLOUDINARY_API_SECRET set. Any
// other failure to resolve credentials (a partial environment, saved configurations with no
// default, a broken file) is not.
func NothingConfigured(err error) bool {
	var n *noCredentials
	return errors.As(err, &n)
}

// shownNoDefault is how many saved names a "none is the default" fix lists.
const shownNoDefault = 3

// NoDefaultNames returns the saved names a "none is the default" fix lists: the first three,
// each shell-quoted for goos (shellword), joined with ", ", and true. It returns "", false when
// one of them cannot be written safely on goos; the fix then points to cld config -ls instead.
func NoDefaultNames(goos string, names []string) (string, bool) {
	if len(names) > shownNoDefault {
		names = names[:shownNoDefault]
	}
	out := make([]string, len(names))
	for i, n := range names {
		var ok bool
		if out[i], ok = shellword.Quote(goos, n); !ok {
			return "", false
		}
	}
	return strings.Join(out, ", "), true
}

// noDefaultError is the AUTH_MISSING error for saved configurations with none chosen: it says
// so, and its fix names cld config -d with up to three of the names (as cld init's does), or
// cld config -ls when there are more or one cannot be written safely on goos.
func noDefaultError(goos string, names []string) *clierr.Error {
	e := clierr.New(clierr.AuthMissing, "Configurations are saved, but none is the default, so no credentials were found to use.")
	listed, ok := NoDefaultNames(goos, names)
	switch {
	case !ok:
		listed = "cld config -ls lists them"
	case len(names) > shownNoDefault:
		listed += "; cld config -ls lists all " + strconv.Itoa(len(names))
	}
	e.Fix = "Make one the default with cld config -d <name> (" + listed + "), or pass --profile <name> to use one for a single command."
	return e
}

// savedNoDefault is the AUTH_MISSING error of a Resolve that found saved configurations in
// either file but none chosen (no default, no --profile) and nothing in the environment. It
// unwraps to its *clierr.Error; SavedWithoutDefault reads the names.
type savedNoDefault struct {
	e     *clierr.Error
	names []string
}

func (n *savedNoDefault) Error() string { return n.e.Error() }
func (n *savedNoDefault) Unwrap() error { return n.e }

// SavedWithoutDefault reports whether err is Resolve's error for saved configurations with
// none chosen, and returns their names (the old file's in order, then cld-profiles.json's).
func SavedWithoutDefault(err error) ([]string, bool) {
	var n *savedNoDefault
	if errors.As(err, &n) {
		return append([]string(nil), n.names...), true
	}
	return nil, false
}
