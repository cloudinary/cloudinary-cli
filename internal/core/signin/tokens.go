package signin

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
)

// TokenStore holds the tokens of sign-ins: the keychain (KeychainTokens) or cld's tokens file
// (FileTokens). Writes are made with the config lock held (l not nil); a load may be made
// without it (l nil).
type TokenStore interface {
	// Load returns the tokens of account. None stored is AUTH_MISSING.
	Load(ctx context.Context, l *config.Locked, account string) (config.TokenPair, error)
	// Save stores the tokens of account, replacing any. It reports whether the access token was
	// kept (it is dropped when the pair would not fit the keychain).
	Save(ctx context.Context, l *config.Locked, account string, pair config.TokenPair) (accessKept bool, err error)
	// Delete removes the tokens of account; none stored is not an error.
	Delete(ctx context.Context, l *config.Locked, account string) error
	// Name is the store's name in records: config.SignInStoreKeychain or config.SignInStoreFile.
	Name() string
}

// KeychainTokens keeps each sign-in's tokens in one keychain entry, config.SignInEntry of its
// account: {"access_token": ..., "refresh_token": ...}. One entry, so the single-use refresh
// token and its access token are replaced together. A pair longer than
// keychain.MaxSecretBytes is stored without the access token, which is then fetched again at
// each run (the refresh token, about 100 bytes, always fits).
type KeychainTokens struct {
	// Keychain returns the store to call; each operation asks for it once, so a caller can give
	// each its own time budget.
	Keychain func() keychain.Store
}

// Name is config.SignInStoreKeychain.
func (KeychainTokens) Name() string { return config.SignInStoreKeychain }

// Load reads the entry.
func (k KeychainTokens) Load(ctx context.Context, _ *config.Locked, account string) (config.TokenPair, error) {
	raw, err := k.Keychain().Get(ctx, config.SignInEntry(account))
	if err != nil {
		return config.TokenPair{}, KeychainError(ctx, account, err, "read")
	}
	var pair config.TokenPair
	if json.Unmarshal([]byte(raw), &pair) != nil || pair.Refresh == "" {
		e := clierr.New(clierr.AuthMissing, "The keychain entry of the sign-in for account "+account+" is not one this CLI wrote.")
		e.Fix = "Sign in again with cld login."
		return config.TokenPair{}, e
	}
	return pair, nil
}

// Save writes the entry; the access token is left out when the pair is too long for it.
func (k KeychainTokens) Save(ctx context.Context, _ *config.Locked, account string, pair config.TokenPair) (bool, error) {
	data, kept := KeychainValue(pair)
	if err := k.Keychain().Set(ctx, config.SignInEntry(account), data); err != nil {
		return false, KeychainError(ctx, account, err, "save")
	}
	return kept, nil
}

// KeychainValue is the entry's value for pair, and whether it kept the access token.
func KeychainValue(pair config.TokenPair) (string, bool) {
	b, _ := json.Marshal(pair)
	if len(b) <= keychain.MaxSecretBytes {
		return string(b), true
	}
	b, _ = json.Marshal(config.TokenPair{Refresh: pair.Refresh})
	return string(b), false
}

// Delete deletes the entry.
func (k KeychainTokens) Delete(ctx context.Context, _ *config.Locked, account string) error {
	err := k.Keychain().Delete(ctx, config.SignInEntry(account))
	if err == nil || errors.Is(err, keychain.ErrNotFound) {
		return nil
	}
	return KeychainError(ctx, account, err, "delete")
}

// KeychainError is the error for a failed keychain call on the tokens of account, by
// sentinel only (no text from the system). op is "read", "save" or "delete".
func KeychainError(ctx context.Context, account string, err error, op string) error {
	e := keychainError(ctx, account, err, op)
	var ce *clierr.Error
	if errors.As(e, &ce) {
		return &kcError{e: ce, cause: err}
	}
	return e
}

// kcError is a keychain call's typed error that is also the keychain's sentinel, so a caller
// can decide by sentinel (cld config's fall-back rule) and the runner by code.
type kcError struct {
	e     *clierr.Error
	cause error
}

func (k *kcError) Error() string   { return k.e.Error() }
func (k *kcError) Unwrap() []error { return []error{k.e, k.cause} }

func keychainError(ctx context.Context, account string, err error, op string) error {
	switch {
	case ctx.Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)):
		return ctx.Err()
	case errors.Is(err, keychain.ErrTimeout), errors.Is(err, context.DeadlineExceeded):
		e := clierr.New(clierr.Timeout, "The keychain did not answer within "+keychain.Limit.String()+" when asked to "+op+" the tokens of the sign-in for account "+account+".")
		e.Fix = "Unlock the keychain and run again, or sign in again with cld login --store file."
		return e
	case errors.Is(err, keychain.ErrNotFound):
		e := clierr.New(clierr.AuthMissing, "The keychain has no tokens for the sign-in for account "+account+".")
		e.Fix = "Sign in again on this machine with cld login."
		return e
	case errors.Is(err, keychain.ErrUnavailable):
		e := clierr.New(clierr.AuthMissing, "The tokens of the sign-in for account "+account+" are in a keychain that is not available here.")
		e.Fix = "Sign in again on this machine with cld login (--store file when there is no keychain)."
		return e
	}
	e := clierr.New(clierr.IO, "The keychain could not "+op+" the tokens of the sign-in for account "+account+".")
	e.Fix = "Unlock the keychain and run again, or sign in again with cld login --store file."
	return e
}

// FileTokens keeps the tokens in cld's tokens file (config.TokensFileName, mode 0600).
type FileTokens struct {
	// Path is the tokens file, read when no lock is held.
	Path string
}

// Name is config.SignInStoreFile.
func (FileTokens) Name() string { return config.SignInStoreFile }

// Load reads the tokens of account.
func (f FileTokens) Load(_ context.Context, l *config.Locked, account string) (config.TokenPair, error) {
	var t *config.Tokens
	var err error
	if l != nil {
		t, err = l.ReadTokens()
	} else {
		t, err = config.LoadTokens(f.Path)
	}
	if err != nil {
		return config.TokenPair{}, err
	}
	pair, ok := t.Get(account)
	if !ok || pair.Refresh == "" {
		e := clierr.New(clierr.AuthMissing, "The tokens file has no tokens for the sign-in for account "+account+".")
		e.Fix = "Sign in again with cld login."
		return config.TokenPair{}, e
	}
	return pair, nil
}

// Save writes the tokens of account; l must be held.
func (f FileTokens) Save(_ context.Context, l *config.Locked, account string, pair config.TokenPair) (bool, error) {
	if l == nil {
		return false, clierr.New(clierr.Internal, "the tokens file is written only under the config lock")
	}
	t, err := l.ReadTokens()
	if err != nil {
		return false, err
	}
	t.Set(account, pair)
	return true, l.WriteTokens(t)
}

// Delete removes the tokens of account; l must be held.
func (f FileTokens) Delete(_ context.Context, l *config.Locked, account string) error {
	if l == nil {
		return clierr.New(clierr.Internal, "the tokens file is written only under the config lock")
	}
	t, err := l.ReadTokens()
	if err != nil {
		return err
	}
	if !t.Delete(account) {
		return nil
	}
	return l.WriteTokens(t)
}
