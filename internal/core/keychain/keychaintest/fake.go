// Package keychaintest provides an in-memory keychain.Store for tests, with modes that act like
// a keychain that hangs, fails, stores the wrong value or returns hostile error text. It never
// touches a real keychain and does not import the keychain library.
//
// A Fake used directly behaves as a bare backend: it does no name checks, no time limit and no
// read-back. Wrap it with keychain.Guard to get what keychain.System adds around the library.
package keychaintest

import (
	"context"
	"errors"
	"sort"
	"sync"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
)

// Fake is an in-memory keychain.Store, safe for concurrent use. The zero value is not usable;
// call New.
type Fake struct {
	mu      sync.Mutex
	secrets map[string]string
	calls   int

	hang      bool
	err       error
	wrongRead bool
	hostile   bool
	failT     testing.TB
}

var _ keychain.Store = (*Fake)(nil)

// New returns an empty Fake that works like a keychain.
func New() *Fake { return &Fake{secrets: map[string]string{}} }

// Hang makes every later call block until its context is done, then return the context's
// error, as a keychain waiting on a prompt nobody answers would (if it honoured a context).
func (f *Fake) Hang() *Fake { f.mu.Lock(); defer f.mu.Unlock(); f.hang = true; return f }

// Hangs reports whether the Fake is in Hang mode: no call of it ever answers on its own.
func (f *Fake) Hangs() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.hang }

// FailWith makes every later call return err; nil switches it off.
func (f *Fake) FailWith(err error) *Fake { f.mu.Lock(); defer f.mu.Unlock(); f.err = err; return f }

// WrongReadBack makes Set store a value other than the one given, so a read-back differs.
func (f *Fake) WrongReadBack() *Fake { f.mu.Lock(); defer f.mu.Unlock(); f.wrongRead = true; return f }

// Hostile makes every later call fail with an error whose text contains the name, the secret
// (for Set, or the stored one for Get and Delete) and other system-like text, to prove callers
// never print an error from the keychain.
func (f *Fake) Hostile() *Fake { f.mu.Lock(); defer f.mu.Unlock(); f.hostile = true; return f }

// FailIfCalled makes any later call fail t (and return keychain.ErrFailed), for paths that must
// never reach the keychain.
func (f *Fake) FailIfCalled(t testing.TB) *Fake {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failT = t
	return f
}

// Calls returns how many Get, Set and Delete calls the Fake has had.
func (f *Fake) Calls() int { f.mu.Lock(); defer f.mu.Unlock(); return f.calls }

// Put stores secret under name directly, without counting a call or applying a mode.
func (f *Fake) Put(name, secret string) { f.mu.Lock(); defer f.mu.Unlock(); f.secrets[name] = secret }

// Secret returns what is stored under name, without counting a call or applying a mode.
func (f *Fake) Secret(name string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.secrets[name]
	return s, ok
}

// Names returns the names of the stored entries, sorted.
func (f *Fake) Names() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.secrets))
	for n := range f.secrets {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Len returns the number of stored entries.
func (f *Fake) Len() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.secrets) }

// HostileError is the error Hostile mode returns. Its text holds the secret on purpose.
type HostileError struct{ Text string }

func (e *HostileError) Error() string { return e.Text }

// enter counts the call and applies the modes that do not depend on the operation. It returns
// done == true with err when the call ends here.
func (f *Fake) enter(ctx context.Context, name, secret string) (done bool, err error) {
	f.mu.Lock()
	f.calls++
	hang, ferr, hostile, t := f.hang, f.err, f.hostile, f.failT
	if secret == "" {
		secret = f.secrets[name]
	}
	f.mu.Unlock()
	if t != nil {
		t.Errorf("keychaintest: the keychain was called (entry %q) on a path that must not call it", name)
		return true, keychain.ErrFailed
	}
	if hang {
		<-ctx.Done()
		return true, ctx.Err()
	}
	if hostile {
		return true, &HostileError{Text: "org.freedesktop.Secret.Error: entry " + name + " secret=" + secret + " /usr/bin/security exit status 36\nUser interaction is not allowed."}
	}
	if ferr != nil {
		return true, ferr
	}
	return false, nil
}

// Get implements keychain.Store.
func (f *Fake) Get(ctx context.Context, name string) (string, error) {
	if done, err := f.enter(ctx, name, ""); done {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.secrets[name]
	if !ok {
		return "", keychain.ErrNotFound
	}
	return s, nil
}

// Set implements keychain.Store.
func (f *Fake) Set(ctx context.Context, name, secret string) error {
	if done, err := f.enter(ctx, name, secret); done {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.wrongRead {
		secret = "wrong-" + secret
	}
	f.secrets[name] = secret
	return nil
}

// Delete implements keychain.Store.
func (f *Fake) Delete(ctx context.Context, name string) error {
	if done, err := f.enter(ctx, name, ""); done {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, ok := f.secrets[name]; !ok {
		return keychain.ErrNotFound
	}
	delete(f.secrets, name)
	return nil
}

// IsHostile reports whether err is (or wraps) a HostileError.
func IsHostile(err error) bool {
	var h *HostileError
	return errors.As(err, &h)
}
