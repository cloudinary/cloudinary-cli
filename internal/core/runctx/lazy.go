package runctx

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/fsname"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/mask"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/signin"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// lazy holds what Credentials and Client resolve the first time a command asks, for one run.
// It sits behind a pointer so a Context can be copied; ResetLazy gives a run its own.
type lazy struct {
	mu sync.Mutex

	credsDone bool
	creds     config.Credentials
	credsErr  error

	clientDone bool
	client     *transport.Client
	clientErr  error

	acctDone      bool
	acct          config.Credentials
	acctErr       error
	acctClient    *transport.Client
	acctClientErr error
	acctClientSet bool

	warnings []string
	// failActions are the next actions of a run that fails (FailAction).
	failActions []output.NextAction

	// kcTimedOut is set once a keychain call of the run timed out (KeychainStore).
	kcTimedOut atomic.Bool
	// kcStart sets kcDeadline, the deadline all keychain calls of the run share, at the first
	// of them (KeychainStore).
	kcStart    sync.Once
	kcDeadline time.Time

	// namesOnce sets names, the run's file name folding answers (FileNames).
	namesOnce sync.Once
	names     *fsname.Names
	// scopeOnce sets scope, the keychain scope of the run's config directory (KeychainAccount).
	scopeOnce sync.Once
	scope     string

	// signIns are the token sources of the sign-ins this run used, by account.
	signIns map[string]*signin.Source

	// sealed, when not nil, is the error every credential and client accessor returns at once
	// (Seal).
	sealed error
}

// state returns c's lazy state, creating it on first use.
func (c *Context) state() *lazy {
	if c.lazyState == nil {
		c.lazyState = &lazy{}
	}
	return c.lazyState
}

// ResetLazy forgets any credentials, client and warnings resolved before, so the next call to
// Credentials or Client resolves them again. The runner calls it on its copy of the Context at
// the start of each run, so nothing is shared between runs.
func (c *Context) ResetLazy() {
	if c != nil {
		c.lazyState = &lazy{}
	}
}

// Seal makes Credentials, Client, ClientFor, AccountCredentials and AccountClient return err at
// once, without reading the environment, the config file or the keychain and without building
// a client, until ResetLazy. It is for a run that must never reach credentials or the network,
// such as a shell's completion request. A nil err seals with a generic error.
func (c *Context) Seal(err error) {
	if c == nil {
		return
	}
	if err == nil {
		err = fmt.Errorf("runctx: credentials and the network are not available in this run")
	}
	c.lazyState = &lazy{
		credsDone: true, credsErr: err,
		clientDone: true, clientErr: err,
		acctDone: true, acctErr: err,
		acctClientSet: true, acctClientErr: err,
		sealed: err,
	}
}

// Credentials returns the credentials for this run, resolved the first time it is called with
// config.Resolve from Options.Profile, CredentialsURL, the environment and HomeDir, and cached
// with any error. For a configuration saved in the keychain the secret is then read from
// KeychainStore, once, under the run's context; no other source calls the keychain. Before it
// returns them it declares the API secret secret (and the whole address when it came from -c,
// and the basic-auth value made from the key pair), so none can reach a stream. Errors are
// typed (AUTH_MISSING, USAGE, IO, TIMEOUT) and contain no credential and no text from the
// keychain.
func (c *Context) Credentials() (config.Credentials, error) {
	if c == nil {
		return config.Credentials{}, fmt.Errorf("runctx: Credentials on a nil Context")
	}
	l := c.state()
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.credsDone {
		l.credsDone = true
		l.creds, l.credsErr = c.resolve()
		if l.credsErr == nil && l.creds.Keychain != "" {
			l.creds, l.credsErr = c.keychainSecret(l.creds)
		}
		if l.credsErr == nil {
			c.DeclareSecret(l.creds.APISecret)
			c.DeclareSecret(base64.StdEncoding.EncodeToString([]byte(l.creds.APIKey + ":" + l.creds.APISecret)))
		} else {
			l.creds = config.Credentials{}
		}
	}
	return l.creds, l.credsErr
}

// CredentialsWithoutSecret resolves the credentials as Credentials does, but never calls the
// keychain: for a configuration saved there it returns them with Keychain set and no APISecret.
// It is for showing which configuration is in use (`cld config`). It is not cached.
func (c *Context) CredentialsWithoutSecret() (config.Credentials, error) {
	if c == nil {
		return config.Credentials{}, fmt.Errorf("runctx: CredentialsWithoutSecret on a nil Context")
	}
	l := c.state()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sealed != nil {
		return config.Credentials{}, l.sealed
	}
	creds, err := c.resolve()
	if err == nil {
		c.DeclareSecret(creds.APISecret)
		c.DeclareSecret(base64.StdEncoding.EncodeToString([]byte(creds.APIKey + ":" + creds.APISecret)))
	}
	return creds, err
}

// resolve runs config.Resolve for this run. It is called with the lazy state's lock held.
func (c *Context) resolve() (config.Credentials, error) {
	if c.CredentialsURL != "" {
		c.declareURL(c.CredentialsURL)
	}
	return config.Resolve(config.Inputs{
		Profile: c.Options.Profile,
		URL:     c.CredentialsURL,
		Getenv:  c.Getenv,
		HomeDir: c.HomeDir,
		GOOS:    c.GOOSName(),
	})
}

// keychainSecret reads the secret of creds, a configuration saved in the keychain, and returns
// creds with it. The secret is declared before anything else happens. Errors are this
// package's own messages, by sentinel (keychain errors carry no text worth showing).
func (c *Context) keychainSecret(creds config.Credentials) (config.Credentials, error) {
	name := creds.Keychain
	secret, err := c.KeychainStore().Get(c.Context(), name)
	if err == nil {
		c.DeclareSecret(secret)
		if secret == "" {
			err = keychain.ErrNotFound
		}
	}
	if err != nil {
		_, named := config.SavedName(creds.Source)
		named = named && c.Options.Profile != ""
		return config.Credentials{}, KeychainReadError(c.Context(), name, c.KeychainAccount(name), named, err)
	}
	creds.APISecret = secret
	return creds, nil
}

// KeychainReadError is the error for a failed read of the secret of the configuration name
// from the keychain. named reports whether the
// run named it (--profile or -C) rather than using it as the default; the fix differs, because
// CLOUDINARY_URL comes after both and would not be used. It is decided by sentinel only: the
// text of err is never used. A cancelled run returns the context's error. account is the
// keychain account looked for (Context.KeychainAccount of name).
func KeychainReadError(ctx context.Context, name, account string, named bool, err error) error {
	again := "save it again on this machine with cld config -n " + name + " <address> (add --yes off a terminal)"
	fix := "Pass -c <address>, or " + again + "."
	if !named {
		fix = "Clear the default with cld config -ud, pass -c <address>, or " + again + "."
	}
	switch {
	case ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)):
		return ctx.Err()
	case errors.Is(err, keychain.ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		e := clierr.New(clierr.Timeout, fmt.Sprintf("The keychain did not answer within %v when asked for the secret of %s.", keychain.Limit, name))
		e.Fix = "Unlock the keychain and run again, or save the configuration again with --store file."
		return e
	case errors.Is(err, keychain.ErrUnavailable):
		e := clierr.New(clierr.AuthMissing, "The secret of the saved configuration "+name+" is in a keychain that is not available here.")
		e.Fix = fix
		return e
	case errors.Is(err, keychain.ErrNotFound), errors.Is(err, keychain.ErrInvalidName):
		e := clierr.New(clierr.AuthMissing, "The keychain has no secret for the saved configuration "+name+".")
		if account != name {
			// Another config directory than the default: say which entry was looked for, since
			// one saved there by an earlier cld under the bare name is no longer read.
			e.Message += " Entries are kept apart by config directory: the one for this directory is service \"" +
				keychain.Service + "\", account \"" + account + "\"; an entry saved earlier under the bare name " +
				name + " is not read here."
		}
		e.Fix = fix
		return e
	}
	e := clierr.New(clierr.IO, "The keychain could not read the secret of the saved configuration "+name+".")
	e.Fix = "Unlock the keychain and run again. " + fix
	return e
}

// declareURL declares a cloudinary:// address secret, and its secret part on its own.
func (c *Context) declareURL(u string) {
	c.DeclareSecret(u)
	if secret, ok := mask.URLSecret(u); ok {
		c.DeclareSecret(secret)
	}
}

// Client returns the API client for this run, built the first time it is called from
// Credentials and cached with any error. It carries the User-Agent for Version, the agent
// attribution header (--referral, else CLD_AGENT_REFERRAL; none with DO_NOT_TRACK), --timeout
// and --max-wait when given, --dry-run, warnings collected for the summary (see Warnings),
// progress through Progress, and DeclareSecret for request values marked secret. HTTP, Now and
// Sleep replace the client's sender and clocks when set (tests).
func (c *Context) Client() (*transport.Client, error) {
	if c == nil {
		return nil, fmt.Errorf("runctx: Client on a nil Context")
	}
	creds, err := c.Credentials()
	l := c.state()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.clientDone {
		return l.client, l.clientErr
	}
	l.clientDone = true
	if err != nil {
		l.clientErr = err
		return nil, err
	}
	cl, err := c.newClient(creds, l)
	if err != nil {
		l.clientErr = err
		return nil, err
	}
	l.client = cl
	return cl, nil
}

// ClientFor returns a new API client for creds, other credentials than the run's own (the
// target of `cld clone`), carrying the same run options as Client: User-Agent, attribution,
// --timeout, --max-wait, --dry-run, warnings, progress, DeclareSecret, and HTTP, Now and Sleep
// when set. Before it builds the client it declares creds.APISecret and the basic-auth value
// made from the key pair secret, so neither can reach a stream. Each call builds a new client;
// nothing is cached. An api_proxy that is not a valid address is USAGE.
func (c *Context) ClientFor(creds config.Credentials) (*transport.Client, error) {
	if c == nil {
		return nil, fmt.Errorf("runctx: ClientFor on a nil Context")
	}
	c.DeclareSecret(creds.APISecret)
	c.DeclareSecret(base64.StdEncoding.EncodeToString([]byte(creds.APIKey + ":" + creds.APISecret)))
	l := c.state()
	l.mu.Lock()
	defer l.mu.Unlock()
	return c.newClient(creds, l)
}

// newClient builds a client for creds carrying the run's options (see Client). It is called
// with l.mu held.
func (c *Context) newClient(creds config.Credentials, l *lazy) (*transport.Client, error) {
	if l.sealed != nil {
		return nil, l.sealed
	}
	cl, err := transport.New(creds, c.Getenv)
	if err != nil {
		return nil, err
	}
	cl.UserAgent = transport.UserAgent(c.Version)
	cl.Referral = transport.Referral(c.Getenv, c.Options.Referral)
	if c.Options.TimeoutSet {
		cl.DefaultTimeout = c.Options.Timeout
	}
	if c.Options.MaxWaitSet {
		cl.MaxWait = c.Options.MaxWait
	}
	cl.DryRun = c.Options.DryRun
	cl.Warn = l.addWarning
	cl.Progress = func(event string, kv ...any) { c.Progress(event, pairs(kv)...) }
	cl.DeclareSecret = c.DeclareSecret
	if c.HTTP != nil {
		cl.HTTP = c.HTTP
	}
	if creds.SignIn != "" {
		// Refused here, before any command sends anything: one USAGE error, not one per item.
		if err := transport.BearerHostAllowed(creds.APIHost); err != nil {
			return nil, err
		}
		cl.Bearer = c.signInSource(creds, l)
	}
	cl.Mask = c.Mask
	if c.Now != nil {
		cl.Now = c.Now
	}
	if c.Sleep != nil {
		cl.Sleep = c.Sleep
	}
	return cl, nil
}

// AccountCredentials returns the account-level credentials for this run, read the first time
// it is called from CLOUDINARY_ACCOUNT_URL (config.ResolveAccount) and cached with any error.
// Before it returns them it declares the address, its secret and the basic-auth value made from
// the key pair secret, so none can reach a stream. CloudName holds the account ID. A missing
// address is AUTH_MISSING naming CLOUDINARY_ACCOUNT_URL.
func (c *Context) AccountCredentials() (config.Credentials, error) {
	if c == nil {
		return config.Credentials{}, fmt.Errorf("runctx: AccountCredentials on a nil Context")
	}
	l := c.state()
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.acctDone {
		l.acctDone = true
		raw := c.Getenv(config.AccountEnv)
		c.DeclareSecret(raw)
		l.acct, l.acctErr = config.ResolveAccount(c.Getenv)
		if l.acctErr == nil {
			c.DeclareSecret(l.acct.APISecret)
			c.DeclareSecret(base64.StdEncoding.EncodeToString([]byte(l.acct.APIKey + ":" + l.acct.APISecret)))
		}
	}
	return l.acct, l.acctErr
}

// AccountClient returns an API client authenticated with AccountCredentials, built the first
// time it is called with the same run options as Client, and cached with any error.
func (c *Context) AccountClient() (*transport.Client, error) {
	if c == nil {
		return nil, fmt.Errorf("runctx: AccountClient on a nil Context")
	}
	creds, err := c.AccountCredentials()
	l := c.state()
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.acctClientSet {
		l.acctClientSet = true
		if err != nil {
			l.acctClientErr = err
		} else {
			l.acctClient, l.acctClientErr = c.newClient(creds, l)
		}
	}
	return l.acctClient, l.acctClientErr
}

// Warn records a warning for the run's summary. Unlike a Result's warnings it is reported
// also when the command fails, beside the error: for what a person must still learn when a
// command ends in an error (cld init writing --env-file after a failed save). The runner
// masks it like the client's warnings.
func (c *Context) Warn(w string) {
	if c == nil || w == "" {
		return
	}
	c.state().addWarning(w)
}

// Warnings returns the warnings the client raised during the run (a rate-limit wait), and
// those recorded with Warn, in order, as a new slice. The runner adds them to the summary.
func (c *Context) Warnings() []string {
	if c == nil || c.lazyState == nil {
		return nil
	}
	l := c.lazyState
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.warnings...)
}

// FailAction records a next action for the summary of a run that fails with an error and no
// result, such as the resume command of a wait that ran out or was interrupted. A run that returns
// a result carries its own NextActions instead; the runner uses these only when the run fails with
// no next actions of its own.
func (c *Context) FailAction(a output.NextAction) {
	if c == nil || a.Command == "" {
		return
	}
	l := c.state()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failActions = append(l.failActions, a)
}

// FailActions returns the next actions recorded with FailAction, in order, as a new slice.
func (c *Context) FailActions() []output.NextAction {
	if c == nil || c.lazyState == nil {
		return nil
	}
	l := c.lazyState
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]output.NextAction(nil), l.failActions...)
}

// addWarning records one warning. The client calls it only from Do, after Client has returned
// and released mu.
func (l *lazy) addWarning(w string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.warnings = append(l.warnings, w)
}

// pairs turns key, value, key, value ... into progress fields; a key that is not a string is
// written with fmt.Sprint, and a missing last value is nil.
func pairs(kv []any) []output.Field {
	out := make([]output.Field, 0, (len(kv)+1)/2)
	for i := 0; i < len(kv); i += 2 {
		name := fmt.Sprint(kv[i])
		var v any
		if i+1 < len(kv) {
			v = kv[i+1]
		}
		out = append(out, output.Field{Name: name, Value: v})
	}
	return out
}

// Sleeper waits d or until ctx is done, as transport.Client.Sleep does.
type Sleeper = func(ctx context.Context, d time.Duration) error

// ClaimURL returns the claim link of creds, a claimable cloud (config.Credentials.Claimable),
// for cld init and whoami's claim_url field, which show it: creds.ClaimURL when the address
// carries it (the config file, an address), else, for a configuration saved in the keychain,
// the keychain entry config.ClaimEntry(creds.Keychain), read once under the run's shared
// keychain deadline. It is "" with a nil error for any other credentials, and "" with the
// keychain's error when the keychain fails, does not answer or has no such entry. The link is
// sensitive (whoever opens it can take the cloud), so warnings never carry it; it is not
// declared secret because those two places show it on purpose. Only a run that shows it calls
// this, so no other command pays a keychain call.
func (c *Context) ClaimURL(creds config.Credentials) (string, error) {
	if c == nil || !creds.Claimable() {
		return "", nil
	}
	if creds.ClaimURL != "" || creds.Keychain == "" {
		return creds.ClaimURL, nil
	}
	link, err := c.KeychainStore().Get(c.Context(), config.ClaimEntry(creds.Keychain))
	if err != nil {
		return "", err
	}
	if link == "" {
		return "", keychain.ErrNotFound
	}
	return link, nil
}

// SignInSource returns the token source of the sign-in creds use (creds.SignIn names the
// account), the one the run's API client uses for it: `cld config -r` refreshes through it.
func (c *Context) SignInSource(creds config.Credentials) *signin.Source {
	l := c.state()
	l.mu.Lock()
	defer l.mu.Unlock()
	return c.signInSource(creds, l)
}

// signInSource returns the token source of the sign-in creds use, one per account for the run.
// It is called with l.mu held. Its refreshes take the config lock, waiting up to
// signin.RefreshLockTimeout for another process's refresh, and call the keychain with a time
// budget of their own (KeychainStoreBudget).
func (c *Context) signInSource(creds config.Credentials, l *lazy) *signin.Source {
	if s, ok := l.signIns[creds.SignIn]; ok {
		return s
	}
	store := config.NewStore(c.Getenv, c.HomeDir)
	store.LockTimeout = signin.RefreshLockTimeout
	s := &signin.Source{
		Account:   creds.SignIn,
		Cloud:     creds.CloudName,
		Store:     store,
		Tokens:    c.SignInTokens,
		NewClient: func(si config.SignIn) *signin.Client { return c.OAuthClient(si, creds.APIProxy) },
		Now:       c.Now,
		Declare:   c.DeclareSecret,
		Warn:      l.addWarning,
	}
	if l.signIns == nil {
		l.signIns = map[string]*signin.Source{}
	}
	l.signIns[creds.SignIn] = s
	return s
}

// SignInTokens returns the token store named name (config.SignInStoreKeychain or
// config.SignInStoreFile) for this run's config directory. Each keychain operation gets its own
// time budget (KeychainStoreBudget).
func (c *Context) SignInTokens(name string) signin.TokenStore {
	if name == config.SignInStoreFile {
		return signin.FileTokens{Path: config.TokensPath(config.Path(c.Getenv, c.HomeDir))}
	}
	return signin.KeychainTokens{Keychain: c.KeychainStoreBudget}
}

// OAuthClient returns the client for the authorization server and OAuth client of si, sending
// cld's User-Agent through the run's HTTP sender (OAuthHTTP with apiProxy), declaring every
// token it receives.
func (c *Context) OAuthClient(si config.SignIn, apiProxy string) *signin.Client {
	return &signin.Client{
		Issuer:    si.Issuer,
		ClientID:  si.ClientID,
		UserAgent: transport.UserAgent(c.Version),
		HTTP:      c.oauthHTTP(apiProxy),
		Declare:   c.DeclareSecret,
	}
}

// oauthHTTP is OAuthHTTP, or a sender that fails every request when apiProxy is not a valid
// address (a run with such a proxy fails earlier, when its API client is built).
func (c *Context) oauthHTTP(apiProxy string) transport.Doer {
	d, err := c.OAuthHTTP(apiProxy)
	if err != nil {
		return failing{err}
	}
	return d
}

// failing is an HTTP sender that refuses every request with err.
type failing struct{ err error }

func (f failing) Do(*http.Request) (*http.Response, error) { return nil, f.err }

// OAuthHTTP is the HTTP sender for the authorization server: HTTP when set (tests), else the
// one API calls use (transport.NewHTTPClient): apiProxy when set, else HTTPS_PROXY and the rest,
// never for a loopback address, and no redirect followed. An apiProxy that is not a valid
// address is USAGE.
func (c *Context) OAuthHTTP(apiProxy string) (transport.Doer, error) {
	if c.HTTP != nil {
		return c.HTTP, nil
	}
	return transport.NewHTTPClient(c.Getenv, apiProxy)
}
