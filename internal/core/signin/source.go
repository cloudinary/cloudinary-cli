package signin

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Margin is how long before its expiry an access token is refreshed before use, and how long
// after its issue a refused token is taken as the API refusing a sign-in rather than as
// expired (Refresh).
const Margin = 30 * time.Second

// RefreshLockTimeout is how long a refresh waits for the sign-in lock: long enough for another
// process's refresh (one call to the authorization server and the save) to finish, so this
// one adopts its result rather than failing.
const RefreshLockTimeout = RequestTimeout + SaveTimeout + 10*time.Second

// SaveTimeout bounds the save of tokens just issued, after the request that issued them.
const SaveTimeout = 15 * time.Second

// Source gives the access token of one sign-in to the transport (transport.Bearer). It loads
// the stored tokens on first use, refreshes before use when the token is within Margin of its
// expiry, and once when a request is refused as unauthorised. Every refresh runs under the
// sign-in lock of its account (config.Store.LockSignIn), after re-reading the stored tokens,
// and adopts a token another process already obtained instead of spending the single-use
// refresh token again. The config lock is held only for the short writes.
//
// Once a refresh request is sent it and the save of its result run to completion, detached
// from the run's cancellation, under their own limits; an interrupt is acted on after the new
// tokens are stored, so a refresh token the server has rotated is never lost.
type Source struct {
	// Account is the signed-in account.
	Account string
	// Cloud is the cloud of the configuration in use, for fixes.
	Cloud string
	// Store is the config directory's store.
	Store *config.Store
	// Tokens returns the token store named in the sign-in's record.
	Tokens func(name string) TokenStore
	// NewClient returns the OAuth client of the sign-in's record (its issuer and client).
	NewClient func(si config.SignIn) *Client
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// Declare receives every token read or obtained, before anything else sees it.
	Declare func(string)
	// Warn receives a warning for the run's summary.
	Warn func(string)

	mu       sync.Mutex
	access   string
	exp      time.Time
	obtained time.Time // when this run got access from the server; zero when loaded
	stored   time.Time // the record's obtained_at for access, when loaded or adopted
	loaded   bool
	// refreshes counts the refreshes this source made (tests).
	refreshes int
}

func (s *Source) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Source) declare(v string) {
	if v != "" && s.Declare != nil {
		s.Declare(v)
	}
}

func (s *Source) warn(w string) {
	if s.Warn != nil {
		s.Warn(w)
	}
}

// Refreshes reports how many refreshes this source made.
func (s *Source) Refreshes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refreshes
}

// fresh reports whether a token expiring at exp may still be sent now.
func (s *Source) fresh(exp time.Time) bool {
	return !exp.IsZero() && exp.Sub(s.now()) > Margin
}

// Expiry is when token expires: its exp claim, else the record's expires_at.
func Expiry(token string, si config.SignIn) time.Time {
	if c, ok := ReadClaims(token); ok && !c.Expires.IsZero() {
		return c.Expires
	}
	if t, err := time.Parse(time.RFC3339, si.ExpiresAt); err == nil {
		return t
	}
	return time.Time{}
}

// record reads the sign-in's record, without a lock, and checks it may be used.
func (s *Source) record() (config.SignIn, error) {
	p, err := s.Store.ReadProfiles()
	if err != nil {
		return config.SignIn{}, err
	}
	si, ok := p.SignIn(s.Account)
	if !ok {
		return config.SignIn{}, s.ended()
	}
	if err := config.CheckSignIn(si); err != nil {
		return config.SignIn{}, err
	}
	return si, nil
}

// Token returns an access token fresh enough to send: the one held, the one stored, or a new
// one from a refresh.
func (s *Source) Token(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.access != "" && s.fresh(s.exp) {
		return s.access, nil
	}
	if !s.loaded {
		s.loaded = true
		si, err := s.record()
		if err != nil {
			return "", err
		}
		pair, err := s.Tokens(si.Store).Load(ctx, nil, s.Account)
		if err != nil {
			return "", err
		}
		s.declare(pair.Access)
		s.declare(pair.Refresh)
		if pair.Access != "" {
			s.access, s.exp = pair.Access, Expiry(pair.Access, si)
			s.stored = parseTime(si.ObtainedAt)
			if s.fresh(s.exp) {
				return s.access, nil
			}
		}
	}
	return s.refresh(ctx, s.access)
}

// Refresh returns a new access token after rejected was refused: one another process stored
// since, or a refreshed one. A token issued less than Margin ago is not refreshed: its refusal
// is the API's (an endpoint that does not accept a sign-in), and refreshing would spend a
// refresh token on every request; it returns transport.ErrTokenFresh.
func (s *Source) Refresh(ctx context.Context, rejected string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.issuedRecently(rejected) {
		return "", transport.ErrTokenFresh
	}
	return s.refresh(ctx, rejected)
}

// RefreshNow is `cld config -r`: it refreshes the sign-in's tokens now, through the same
// sign-in lock and store as any refresh, and returns when the access token stored now expires
// and what happened: RefreshKept, RefreshMade or RefreshAdopted. Without force a stored access
// token that is still fresh (more than Margin before its expiry) is kept, as the old CLI's
// --refresh kept a fresh token; force (the old --force) refreshes it anyway. Under the lock a token
// another process stored since it was read is adopted, never refreshed again, force or not. The
// refresh itself is refresh's: the detached request and save, the recorded obtained_at, the
// fall-back to the tokens file.
func (s *Source) RefreshNow(ctx context.Context, force bool) (time.Time, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	si, err := s.record()
	if err != nil {
		return time.Time{}, "", err
	}
	pair, err := s.Tokens(si.Store).Load(ctx, nil, s.Account)
	if err != nil {
		return time.Time{}, "", err
	}
	s.declare(pair.Access)
	s.declare(pair.Refresh)
	s.loaded = true
	if pair.Access != "" {
		exp := Expiry(pair.Access, si)
		if !force && s.fresh(exp) {
			s.access, s.exp = pair.Access, exp
			s.stored = parseTime(si.ObtainedAt)
			return exp, RefreshKept, nil
		}
	}
	before := s.refreshes
	if _, err := s.refresh(ctx, pair.Access); err != nil {
		return time.Time{}, "", err
	}
	if s.refreshes > before {
		return s.exp, RefreshMade, nil
	}
	return s.exp, RefreshAdopted, nil
}

// What RefreshNow did.
const (
	// RefreshKept: the stored access token was still fresh, and force was not given.
	RefreshKept = "fresh"
	// RefreshMade: the refresh token was spent and new tokens stored.
	RefreshMade = "refreshed"
	// RefreshAdopted: another process had refreshed since; its tokens are used.
	RefreshAdopted = "adopted"
)

// issuedRecently reports whether token was obtained less than Margin ago, by the clock of this
// machine only: when this run obtained it, else the obtained_at stored by the run that did. A
// token's own iat is never used: it is the server's clock, and a skew of minutes would either
// stop every refresh or allow one per refused request. An obtained time in the future is skew:
// it allows the refresh.
func (s *Source) issuedRecently(token string) bool {
	if token != s.access {
		return false
	}
	at := s.obtained
	if at.IsZero() {
		at = s.stored
	}
	if at.IsZero() {
		return false
	}
	now := s.now()
	return !now.Before(at) && now.Sub(at) < Margin
}

// parseTime reads an RFC 3339 time; anything else is zero.
func parseTime(v string) time.Time {
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return time.Time{}
	}
	return t
}

// ended is the error for a sign-in whose record is gone (cld logout ran).
func (s *Source) ended() error {
	e := clierr.New(clierr.AuthMissing, "The sign-in for account "+s.Account+" has ended.")
	e.Fix = "Sign in again with cld login --cloud " + s.Cloud + "."
	return e
}

// refresh runs under the sign-in lock: it re-reads the record and the stored tokens, adopts a
// stored access token that is fresh and is not stale (the one this source knows is stale or
// was refused), and otherwise spends the stored refresh token once and stores what comes
// back. It is called with s.mu held. The run's context decides only up to the moment the
// refresh request is sent.
func (s *Source) refresh(ctx context.Context, stale string) (string, error) {
	var token string
	var exp, adopted, obtainedAt time.Time
	refreshed := false
	err := s.Store.LockSignIn(ctx, s.Account, RefreshLockTimeout, func() error {
		si, err := s.record()
		if err != nil {
			return err
		}
		pair, err := s.Tokens(si.Store).Load(ctx, nil, s.Account)
		if err != nil {
			return err
		}
		s.declare(pair.Access)
		s.declare(pair.Refresh)
		if pair.Access != "" && pair.Access != stale {
			if e := Expiry(pair.Access, si); s.fresh(e) {
				token, exp = pair.Access, e
				adopted = parseTime(si.ObtainedAt)
				return nil
			}
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("refresh stopped: %w", err)
		}
		// From here on the request and the save run whatever the run's context does.
		detached := context.WithoutCancel(ctx)
		g, err := s.NewClient(si).Refresh(detached, pair.Refresh)
		if err != nil {
			return s.refreshError(err)
		}
		s.refreshes++
		refreshed = true
		next := config.TokenPair{Access: g.Access, Refresh: g.Refresh}
		if next.Refresh == "" {
			next.Refresh = pair.Refresh // a server that does not rotate keeps the old one
		}
		exp = Expiry(g.Access, si)
		if c, ok := ReadClaims(g.Access); (!ok || c.Expires.IsZero()) && g.ExpiresIn > 0 {
			exp = s.now().Add(time.Duration(g.ExpiresIn) * time.Second)
		}
		obtainedAt = s.now()
		sctx, cancel := context.WithTimeout(detached, SaveTimeout)
		defer cancel()
		if err := s.save(sctx, si, next, exp, obtainedAt); err != nil {
			return err
		}
		token = g.Access
		return nil
	})
	if err != nil {
		return "", err
	}
	s.access, s.exp = token, exp
	if refreshed {
		s.obtained = obtainedAt
	} else {
		s.obtained, s.stored = time.Time{}, adopted
	}
	if err := ctx.Err(); err != nil {
		// The interrupt came while the refresh ran: its tokens are stored; stop now.
		return "", fmt.Errorf("refresh stopped after its tokens were stored: %w", err)
	}
	return token, nil
}

// save stores a pair just issued, and the new expiry in the record. A keychain that fails for
// any reason (a refusal, no answer, a run whose keychain already timed out) is not where the
// pair is lost: it goes to cld's tokens file, the record's store becomes file, and a warning
// says so. A newly issued refresh token is never left only in memory unless both stores fail,
// which is an error.
func (s *Source) save(ctx context.Context, si config.SignIn, next config.TokenPair, exp, obtainedAt time.Time) error {
	expires := ""
	if !exp.IsZero() {
		expires = exp.UTC().Format(time.RFC3339)
	}
	obtained := obtainedAt.UTC().Format(time.RFC3339)
	if si.Store == config.SignInStoreKeychain {
		_, kerr := s.Tokens(config.SignInStoreKeychain).Save(ctx, nil, s.Account, next)
		if kerr == nil {
			if err := s.writeRecord(ctx, func(si *config.SignIn) { si.ExpiresAt, si.ObtainedAt = expires, obtained }); err != nil {
				s.warn("The sign-in was refreshed, but its new expiry could not be recorded in " + config.ProfilesFileName + "; cld whoami may show an old one.")
			}
			return nil
		}
		path := s.Store.TokensPath()
		err := s.Store.Locked(ctx, func(l *config.Locked) error {
			if _, err := (FileTokens{Path: path}).Save(ctx, l, s.Account, next); err != nil {
				return err
			}
			return s.writeRecordLocked(l, func(si *config.SignIn) {
				si.ExpiresAt, si.ObtainedAt, si.Store = expires, obtained, config.SignInStoreFile
			})
		})
		if err != nil {
			return s.lost(err)
		}
		s.warn("The keychain could not be used (" + keychainWhy(kerr) + "), so the sign-in's new tokens were saved in " + path +
			". Sign in again with cld login --store keychain to move them back to the keychain.")
		return nil
	}
	err := s.Store.Locked(ctx, func(l *config.Locked) error {
		if _, err := s.Tokens(config.SignInStoreFile).Save(ctx, l, s.Account, next); err != nil {
			return err
		}
		return s.writeRecordLocked(l, func(si *config.SignIn) { si.ExpiresAt, si.ObtainedAt = expires, obtained })
	})
	if err != nil {
		return s.lost(err)
	}
	return nil
}

// keychainWhy is why a keychain save failed, in cld config's words, with no system text.
func keychainWhy(err error) string {
	if errors.Is(err, context.DeadlineExceeded) || isTimeout(err) {
		return "it did not answer"
	}
	return "it refused or failed"
}

func isTimeout(err error) bool {
	var ce *clierr.Error
	return errors.As(err, &ce) && ce.Code == clierr.Timeout
}

// lost is the error when a pair just issued could not be stored anywhere.
func (s *Source) lost(err error) error {
	e := clierr.New(clierr.IO, "The sign-in for account "+s.Account+" was refreshed, but its new tokens could not be stored, so it cannot be used again.")
	var ce *clierr.Error
	if errors.As(err, &ce) {
		e.Message += " " + ce.Message
	}
	e.Fix = "Check that the config directory can be written, then sign in again with cld login --cloud " + s.Cloud + "."
	return e
}

// writeRecord changes the sign-in's record under the config lock.
func (s *Source) writeRecord(ctx context.Context, change func(*config.SignIn)) error {
	return s.Store.Locked(ctx, func(l *config.Locked) error { return s.writeRecordLocked(l, change) })
}

func (s *Source) writeRecordLocked(l *config.Locked, change func(*config.SignIn)) error {
	p, err := l.ReadProfiles()
	if err != nil {
		return err
	}
	si, ok := p.SignIn(s.Account)
	if !ok {
		return nil // ended meanwhile: the tokens just stored are removed by the logout's store
	}
	change(&si)
	if err := p.SetSignIn(si); err != nil {
		return err
	}
	return l.WriteProfiles(p)
}

// refreshError is the error for a failed refresh: it names cld login for this cloud.
func (s *Source) refreshError(err error) error {
	var ce *clierr.Error
	if !errors.As(err, &ce) {
		return err
	}
	fix := "Sign in again with cld login --cloud " + s.Cloud + "."
	switch {
	case errors.Is(err, ErrDeadGrant):
		ce.Message = "The sign-in for account " + s.Account + " has expired or was revoked: " + ce.Message
		ce.Fix = fix
	case ce.Code == clierr.Network && ce.HTTPStatus == 0, ce.Code == clierr.Timeout:
		ce.Message = "The sign-in's access token has expired and could not be refreshed: " + ce.Message
		ce.Fix = "Check the network connection, then run the same command again; if it keeps failing, sign in again with cld login --cloud " + s.Cloud + "."
	default:
		ce.Message = "The sign-in's access token has expired and could not be refreshed: " + ce.Message
		ce.Fix = ce.Fix + " " + fix
	}
	return ce
}

// Static is a token source with one access token and no way to refresh it: cld login checks a
// cloud with the token it was just given.
type Static string

// Token returns the token.
func (t Static) Token(context.Context) (string, error) { return string(t), nil }

// Refresh fails with transport.ErrNoRefresh: the token was just issued, so a refusal is final.
func (t Static) Refresh(context.Context, string) (string, error) {
	return "", transport.ErrNoRefresh
}
