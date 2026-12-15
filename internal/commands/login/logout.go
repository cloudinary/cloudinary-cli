package login

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/interact"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/signin"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/suggest"
)

// LogoutUse is the logout command's name.
const LogoutUse = "logout"

// LogoutShort is its one-line summary.
const LogoutShort = "End a sign-in: revoke it, delete its tokens and remove its configurations."

// LogoutLong is the text help shown after the summary.
const LogoutLong = `With one sign-in, no argument is needed. With several, name the account or a configuration
that uses it, or pass --all. It lists the configurations it will remove and asks first (--yes
off a terminal). The refresh token is revoked at the server; if that fails, the sign-in is still
removed from this machine, with a warning that the server may honour it until it expires.

cld config -rm <name> removes one signed-in configuration and keeps the sign-in.`

// LogoutMaxArgs is the most positional arguments logout takes.
const LogoutMaxArgs = 1

// LogoutExamples returns example command lines for help.
func LogoutExamples() []string {
	return []string{"cld logout --all --dry-run --json", "cld logout --yes", "cld logout my-cloud --yes"}
}

// The fields of a logout record. account_id is the ID.
const (
	FieldRemoved = "removed"
	FieldRevoked = "revoked"
)

// LogoutFields returns the field names of logout's records, in order.
func LogoutFields() []string {
	return []string{FieldAccountID, FieldAction, FieldRemoved, FieldRevoked, FieldDefault}
}

// Logout actions and default results.
const (
	ActionSignedOut      = "signed out"
	ActionWouldSignOut   = "would sign out"
	ActionUnchanged      = "unchanged"
	DefaultCleared       = "cleared"
	DefaultUnchangedWord = "unchanged"
)

// LogoutOptions are the logout command's own flags.
type LogoutOptions struct {
	// All is --all: every sign-in.
	All bool

	// storeHook, when set, is given the store before it is used (tests: to make a write fail).
	storeHook func(*config.Store)
}

// BindLogoutFlags adds logout's flags to fs.
func BindLogoutFlags(fs *pflag.FlagSet, o *LogoutOptions) {
	fs.BoolVar(&o.All, "all", false, "End every sign-in")
}

// Run ends the sign-ins chosen. It returns one record per account.
func (o *LogoutOptions) Run(rc *runctx.Context, args []string) (output.Result, error) {
	if o.All && len(args) > 0 {
		return output.Result{}, usage("--all and a name both choose what to sign out of.", "Pass a name, or --all, not both.")
	}
	s := config.NewStore(rc.Getenv, rc.HomeDir)
	if o.storeHook != nil {
		o.storeHook(s)
	}
	p, err := s.ReadProfiles()
	if err != nil {
		return output.Result{}, err
	}
	accounts, err := choose(p, args, o.All)
	if err != nil {
		return output.Result{}, err
	}
	if len(accounts) == 0 {
		res := output.List()
		res.Outcome = "No sign-ins; nothing was changed."
		return res, nil
	}
	var removing []string
	for _, a := range accounts {
		removing = append(removing, p.SignInProfilesOf(a)...)
	}
	what := "the sign-in for account " + strings.Join(accounts, ", ")
	if len(accounts) > 1 {
		what = "the sign-ins for accounts " + strings.Join(accounts, ", ")
	}
	if rc.Options.DryRun {
		var records []output.Record
		for _, a := range accounts {
			records = append(records, logoutRecord(a, ActionWouldSignOut, p.SignInProfilesOf(a), false, defaultWord(p, p.SignInProfilesOf(a))))
		}
		res := output.List(records...)
		res.Text = []byte{}
		res.TextDefaultOnly = true // the sentence says it all; the machine modes print the records
		res.DryRun = true
		res.Outcome = "Would end " + what + removalText(removing, "and remove") + "; nothing was sent or written."
		return res, nil
	}
	question := "End " + what + removalText(removing, "and remove")
	ok, err := interact.Confirm(rc, question+"?")
	if err != nil {
		return output.Result{}, err
	}
	if !ok {
		var records []output.Record
		for _, a := range accounts {
			records = append(records, logoutRecord(a, ActionUnchanged, []string{}, false, DefaultUnchangedWord))
		}
		res := output.List(records...)
		res.Text = []byte{}
		res.TextDefaultOnly = true
		res.Outcome = "Nothing was changed; still signed in."
		return res, nil
	}
	var records []output.Record
	var warnings []string
	for _, a := range accounts {
		rec, warns, err := signOut(rc, s, a)
		if err != nil {
			return output.Result{}, err
		}
		records = append(records, rec)
		warnings = append(warnings, warns...)
	}
	res := output.List(records...)
	// The default view is the sentence (and any warning about revocation); the machine
	// modes and --fields print the records.
	res.Text = []byte{}
	res.TextDefaultOnly = true
	res.Warnings = warnings
	res.Outcome = "Ended " + what + removalText(removing, "and removed") + "."
	for _, r := range records {
		if v, _ := r.Get(FieldDefault); v == DefaultCleared {
			res.Outcome = strings.TrimSuffix(res.Outcome, ".") + "; the default was cleared."
			break
		}
	}
	return res, nil
}

// removalText is ", and remove a, b" for the configurations names, or "" for none.
func removalText(names []string, verb string) string {
	if len(names) == 0 {
		return ""
	}
	return " " + verb + " " + plural(len(names), "configuration") + ": " + strings.Join(names, ", ")
}

// defaultWord says whether removing names clears the default.
func defaultWord(p *config.Profiles, names []string) string {
	if slices.Contains(names, p.Default()) {
		return DefaultCleared
	}
	return DefaultUnchangedWord
}

// logoutRecord is one logout record.
func logoutRecord(account, action string, removed []string, revoked bool, dflt string) output.Record {
	if removed == nil {
		removed = []string{}
	}
	return output.NewRecord(FieldAccountID,
		output.Field{Name: FieldAccountID, Value: account},
		output.Field{Name: FieldAction, Value: action},
		output.Field{Name: FieldRemoved, Value: removed},
		output.Field{Name: FieldRevoked, Value: revoked},
		output.Field{Name: FieldDefault, Value: dflt},
	)
}

// choose returns the accounts to sign out of: every one with --all; the one named, as an account
// or as a configuration that uses it; the only one with no name. Several and no name is USAGE;
// a name that is neither is NOT_FOUND.
func choose(p *config.Profiles, args []string, all bool) ([]string, error) {
	accounts := p.SignInAccounts()
	switch {
	case all:
		return accounts, nil
	case len(args) == 1:
		name := args[0]
		if _, ok := p.SignIn(name); ok {
			return []string{name}, nil
		}
		if sp, ok := p.SignInProfile(name); ok {
			if _, ok := p.SignIn(sp.AccountID); ok {
				return []string{sp.AccountID}, nil
			}
		}
		e := clierr.New(clierr.NotFound, "No sign-in for an account or a signed-in configuration named "+name+".")
		var names []string
		names = append(names, accounts...)
		for _, a := range accounts {
			names = append(names, p.SignInProfilesOf(a)...)
		}
		switch near := suggest.Closest(name, names); {
		case len(accounts) == 0:
			e.Fix = "Nothing is signed in; cld config -ls lists the saved configurations."
		case len(near) > 0:
			e.Fix = "Did you mean " + strings.Join(near, " or ") + "? cld config -ls lists the signed-in configurations (type oauth)."
		default:
			e.Fix = "The signed-in accounts are " + strings.Join(accounts, ", ") + "; cld config -ls lists their configurations."
		}
		return nil, e
	case len(accounts) > 1:
		return nil, usage(fmt.Sprintf("%d accounts are signed in; say which to sign out of.", len(accounts)),
			"Pass an account ("+strings.Join(accounts, ", ")+") or a configuration that uses it, or --all.")
	}
	return accounts, nil
}

// signOut ends the sign-in for account. Under its sign-in lock (no refresh runs meanwhile) it
// reads the tokens, then under the config lock, briefly, deletes them and removes the record
// and every configuration that used it. The refresh token is revoked after, outside any lock;
// a revocation that fails, or one that cannot be sent (no tokens to read, an authorization
// server cld does not use), is a warning: local removal goes on.
func signOut(rc *runctx.Context, s *config.Store, account string) (output.Record, []string, error) {
	var warnings []string
	var removed []string
	var pair config.TokenPair
	var si config.SignIn
	ended, loaded := false, false
	dflt := DefaultUnchangedWord
	err := s.LockSignIn(rc.Context(), account, signin.RefreshLockTimeout, func() error {
		// The tokens are read first and deleted only after the records are written, so a
		// failed write leaves a sign-in that still works (and nothing to revoke). The config
		// lock is held for the short reads and writes; the keychain is called outside it.
		var p *config.Profiles
		if err := s.Locked(rc.Context(), func(l *config.Locked) error {
			var err error
			if p, err = l.ReadProfiles(); err != nil {
				return err
			}
			var ok bool
			if si, ok = p.SignIn(account); !ok {
				ended = true // ended by another process meanwhile
			}
			return nil
		}); err != nil || ended {
			return err
		}
		tokens := func(name string, f func(st signin.TokenStore, l *config.Locked) error) error {
			st := rc.SignInTokens(name)
			if name == config.SignInStoreFile {
				return s.Locked(rc.Context(), func(l *config.Locked) error { return f(st, l) })
			}
			return f(st, nil)
		}
		_ = tokens(si.Store, func(st signin.TokenStore, l *config.Locked) error {
			var err error
			if pair, err = st.Load(rc.Context(), l, account); err == nil {
				rc.DeclareSecret(pair.Access)
				rc.DeclareSecret(pair.Refresh)
				loaded = true
			}
			return nil
		})
		if err := s.Locked(rc.Context(), func(l *config.Locked) error {
			p, err := l.ReadProfiles()
			if err != nil {
				return err
			}
			before := p.Default()
			removed = p.RemoveSignIn(account)
			if before != "" && p.Default() == "" {
				dflt = DefaultCleared
			}
			return l.WriteProfiles(p)
		}); err != nil {
			return err // nothing deleted: the sign-in is as it was
		}
		if err := tokens(si.Store, func(st signin.TokenStore, l *config.Locked) error { return st.Delete(rc.Context(), l, account) }); err != nil {
			warnings = append(warnings, "The tokens of the sign-in for account "+account+" may remain in "+tokensPlace(si.Store, s, rc, account)+".")
		}
		if si.Store == config.SignInStoreFile && rc.KeychainUsable() {
			// A refresh that fell back to the file may have left the earlier pair in the
			// keychain: it goes too (best effort; none there is not a failure).
			_ = rc.SignInTokens(config.SignInStoreKeychain).Delete(rc.Context(), nil, account)
		}
		s.RemoveSignInLock(account)
		return nil
	})
	if err != nil {
		return output.Record{}, nil, err
	}
	if ended {
		return logoutRecord(account, ActionUnchanged, nil, false, dflt), nil, nil
	}
	revoked := false
	switch {
	case !loaded:
		warnings = append(warnings, "The tokens of the sign-in for account "+account+" could not be read, so it was not revoked at the server, which may still honour it until it expires.")
	case config.CheckSignIn(si) != nil:
		warnings = append(warnings, "The sign-in for account "+account+" names an authorization server cld does not use, so nothing was sent to revoke it; it was removed here.")
	default:
		oc := rc.OAuthClient(si, rc.Getenv("CLOUDINARY_API_PROXY"))
		if err := oc.Revoke(context.WithoutCancel(rc.Context()), pair.Refresh); err != nil {
			warnings = append(warnings, "The sign-in for account "+account+" could not be revoked at the server ("+strings.TrimSuffix(errorMessage(err), ".")+"); it was removed here, but the server may still honour it until it expires.")
		} else {
			revoked = true
		}
	}
	return logoutRecord(account, ActionSignedOut, removed, revoked, dflt), warnings, nil
}

// tokensPlace names where the tokens of account are, for a warning.
func tokensPlace(store string, s *config.Store, rc *runctx.Context, account string) string {
	if store == config.SignInStoreFile {
		return s.TokensPath()
	}
	return "the keychain: delete the entry for service \"cld\", account \"" + rc.KeychainAccount(config.SignInEntry(account)) + "\" with the system's keychain tool"
}

// errorMessage is an error's message.
func errorMessage(err error) string {
	var e *clierr.Error
	if errors.As(err, &e) {
		return e.Message
	}
	return "it failed"
}
