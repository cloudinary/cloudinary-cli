// Package keychain stores API secrets in the operating system's keychain: the macOS login
// keychain, the Windows Credential Manager, or a Secret Service on the Linux session bus.
//
// It is the only package that imports github.com/zalando/go-keyring (a test enforces it).
// Everything else uses the Store interface, and tests use keychaintest.Fake.
//
// Every call is bounded: it runs under the caller's context and a limit of Limit, after which it
// returns ErrTimeout and leaves the library call behind. Names and secrets are
// checked before the keychain is called, and a stored secret is read back and compared.
// Errors are this package's own sentinel values: no error carries text
// from the system or the library, or the secret. On Linux the keychain is used
// only when a session bus on a Unix socket is present, decided without calling the library
// (see Available).
//
// Importing the package does no work: nothing here runs at start-up.
package keychain

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// Service is the service name every entry is stored under; the account is Account of the
// configuration's name (or of its claim link's entry) and the scope of its config directory.
const Service = "cld"

// ScopeBytes is how many bytes of SHA-256 a scope carries; a scope is twice as many lowercase
// hex digits.
const ScopeBytes = 6

// scopeSep separates a scope from the entry name in an account. ValidName refuses it, so no
// name, in any directory, can equal a scoped account.
const scopeSep = '/'

// DirScope returns the keychain scope of the config directory dir: "" when dir is the default
// directory def (the same canonical path, canonicalDir), so entries there keep their bare
// names; otherwise the lowercase hex of the first ScopeBytes bytes of SHA-256 of dir's
// canonical path. An empty def is no default directory. The result is the same before and
// after the directory is created. It reads the file system and never calls the keychain.
func DirScope(dir, def string) string {
	c := canonicalDir(dir)
	if def != "" && c == canonicalDir(def) {
		return ""
	}
	sum := sha256.Sum256([]byte(c))
	return hex.EncodeToString(sum[:ScopeBytes])
}

// canonicalDir is dir made absolute and clean; then the symbolic links of its longest existing
// ancestor are resolved, and the components below it that do not exist yet are appended exactly
// as given (no case folding: a judgement about letter case could change once a directory
// exists). So a directory gets the same canonical path before and after it is created: the part
// that existed resolves the same way, and the part created is not a link. An ancestor that
// cannot be examined (os.Stat fails, say for a permission error) is treated as missing; that
// cannot orphan an entry, because nothing can be saved below it while it cannot be examined,
// and once it can, every run resolves it the same way.
func canonicalDir(dir string) string {
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	dir = filepath.Clean(dir)
	existing, missing := dir, []string(nil)
	for {
		if _, err := os.Stat(existing); err == nil {
			break
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			break
		}
		missing = append([]string{filepath.Base(existing)}, missing...)
		existing = parent
	}
	if r, err := filepath.EvalSymlinks(existing); err == nil {
		existing = r
	}
	return filepath.Join(append([]string{existing}, missing...)...)
}

// Account is the keychain account of entry (a configuration's name, or the name of its claim
// link's entry) for a config directory of the given scope: entry itself for the default
// directory (scope ""), else "<scope>/<entry>". A name never contains '/', so a scoped account
// is never the account of a name in the default directory, and the claim entry of a scoped
// name, "<scope>/<name>:claim", still ends in ":claim".
func Account(scope, entry string) string {
	if scope == "" {
		return entry
	}
	return scope + string(scopeSep) + entry
}

// ValidAccount reports whether account may be passed to the keychain: a ValidName, or a scope
// (2*ScopeBytes lowercase hex digits), '/' and a ValidName.
func ValidAccount(account string) bool {
	n := 2 * ScopeBytes
	if len(account) > n && account[n] == scopeSep {
		for i := 0; i < n; i++ {
			c := account[i]
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return false
			}
		}
		return ValidName(account[n+1:])
	}
	return ValidName(account)
}

// Limit bounds each Get, Set or Delete, read-back and clean-up included.
const Limit = 3 * time.Second

// MaxNameBytes and MaxSecretBytes bound what Set accepts.
const (
	MaxNameBytes   = 256
	MaxSecretBytes = 2048
)

// Store reads and writes secrets by name. Implementations are safe for concurrent use.
type Store interface {
	// Get returns the secret stored under name, or ErrNotFound.
	Get(ctx context.Context, name string) (string, error)
	// Set stores secret under name, replacing any earlier one.
	Set(ctx context.Context, name, secret string) error
	// Delete removes the secret stored under name, or returns ErrNotFound.
	Delete(ctx context.Context, name string) error
}

// The errors a Store returns, apart from the context's own error when the caller's context is
// done. Their text is fixed: it never includes a name, a secret or anything the system said, so
// callers map them to error codes with errors.Is and write their own messages.
var (
	// ErrUnavailable: no usable keychain on this machine (no session bus on Linux, an
	// unsupported system, or no Secret Service).
	ErrUnavailable = errors.New("keychain: not available")
	// ErrTimeout: the keychain did not answer within the limit.
	ErrTimeout = errors.New("keychain: no answer within the time limit")
	// ErrNotFound: no secret is stored under the name.
	ErrNotFound = errors.New("keychain: no entry with that name")
	// ErrMismatch: after Set, the secret read back was missing or different.
	ErrMismatch = errors.New("keychain: the secret read back differs from the one stored")
	// ErrInvalidName: the name is not a ValidAccount: empty, longer than MaxNameBytes (after
	// any scope), or with a character other than ASCII letters, digits, '.', '_', '-', '@' and
	// ':' (after any scope).
	ErrInvalidName = errors.New("keychain: invalid entry name")
	// ErrSecretTooLong: the secret is longer than MaxSecretBytes.
	ErrSecretTooLong = errors.New("keychain: secret too long")
	// ErrEmptySecret: the secret is empty.
	ErrEmptySecret = errors.New("keychain: empty secret")
	// ErrFailed: the keychain refused or failed in some other way.
	ErrFailed = errors.New("keychain: the operation failed")
)

// known are the errors passed through unchanged; any other error from a backend becomes
// ErrFailed.
var known = []error{ErrUnavailable, ErrTimeout, ErrNotFound, ErrMismatch, ErrInvalidName, ErrSecretTooLong, ErrEmptySecret, ErrFailed}

// ValidName reports whether name may be used as a keychain entry name: 1 to MaxNameBytes bytes
// of ASCII letters, digits, '.', '_', '-', '@' and ':'.
func ValidName(name string) bool {
	if name == "" || len(name) > MaxNameBytes {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '.', c == '_', c == '-', c == '@', c == ':':
		default:
			return false
		}
	}
	return true
}

// checkSecret returns the error for a secret Set does not accept, or nil. A secret is never
// truncated.
func checkSecret(secret string) error {
	switch {
	case secret == "":
		return ErrEmptySecret
	case len(secret) > MaxSecretBytes:
		return ErrSecretTooLong
	}
	return nil
}

// Guard wraps inner with the checks every keychain call needs: the name (ValidAccount) and secret
// checks, the time limit under the caller's context, the read-back after Set, and errors reduced to
// this package's own. limit <= 0 means Limit. System uses it around the library; tests and callers
// can use it around a fake.
func Guard(inner Store, limit time.Duration) Store {
	if limit <= 0 {
		limit = Limit
	}
	return &guard{inner: inner, limit: limit}
}

type guard struct {
	inner Store
	limit time.Duration
}

func (g *guard) Get(ctx context.Context, name string) (string, error) {
	if !ValidAccount(name) {
		return "", ErrInvalidName
	}
	deadline := time.Now().Add(g.limit)
	return bounded(ctx, deadline, func(c context.Context) (string, error) { return g.inner.Get(c, name) })
}

func (g *guard) Delete(ctx context.Context, name string) error {
	if !ValidAccount(name) {
		return ErrInvalidName
	}
	deadline := time.Now().Add(g.limit)
	_, err := bounded(ctx, deadline, func(c context.Context) (struct{}, error) { return struct{}{}, g.inner.Delete(c, name) })
	return err
}

// Set stores the secret, reads it back and compares, all within one limit. On a mismatch it
// returns ErrMismatch and leaves the keychain as it is: the caller knows whether a value was
// there before, and puts it back or deletes the entry (Guard cannot tell a new entry from a
// replaced one, and deleting a replaced one would destroy a working secret).
func (g *guard) Set(ctx context.Context, name, secret string) error {
	if !ValidAccount(name) {
		return ErrInvalidName
	}
	if err := checkSecret(secret); err != nil {
		return err
	}
	deadline := time.Now().Add(g.limit)
	if _, err := bounded(ctx, deadline, func(c context.Context) (struct{}, error) { return struct{}{}, g.inner.Set(c, name, secret) }); err != nil {
		return err
	}
	got, err := bounded(ctx, deadline, func(c context.Context) (string, error) { return g.inner.Get(c, name) })
	switch {
	case err == nil && subtle.ConstantTimeCompare([]byte(got), []byte(secret)) == 1:
		return nil
	case err == nil, errors.Is(err, ErrNotFound):
		return ErrMismatch
	default:
		return err
	}
}

// result carries one backend call's outcome out of its goroutine.
type result[T any] struct {
	v   T
	err error
}

// bounded runs call in a goroutine and waits for it, for ctx to be done, or for deadline,
// whichever comes first. The call gets a context that is cancelled when bounded returns, which
// a fake honours and the library ignores. After a timeout or cancellation the goroutine is
// left behind: its result goes into a buffered channel nobody reads, so a value it returns
// later (a secret included) goes nowhere. A panic in the call becomes ErrFailed.
func bounded[T any](ctx context.Context, deadline time.Time, call func(context.Context) (T, error)) (T, error) {
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	wait := time.Until(deadline)
	if wait <= 0 {
		return zero, ErrTimeout
	}
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan result[T], 1)
	go func() {
		defer func() {
			if recover() != nil {
				done <- result[T]{err: ErrFailed}
			}
		}()
		v, err := call(cctx)
		done <- result[T]{v: v, err: err}
	}()
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case r := <-done:
		if r.err != nil {
			return zero, sanitize(r.err)
		}
		return r.v, nil
	case <-ctx.Done():
		return zero, ctx.Err()
	case <-timer.C:
		return zero, ErrTimeout
	}
}

// sanitize returns err when it is one of this package's errors or a context error, and
// ErrFailed otherwise, so text from a backend never reaches a caller.
func sanitize(err error) error {
	for _, k := range known {
		if errors.Is(err, k) {
			return k
		}
	}
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	}
	return ErrFailed
}
