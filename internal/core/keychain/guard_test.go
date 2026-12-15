package keychain_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain/keychaintest"
)

// Obviously fake values; never a real credential.
const (
	name   = "prod"
	secret = "not-a-real-secret-0000"
)

// short is the limit for tests where the backend never answers: the outcome does not depend on
// it, only how long the test waits.
const short = 20 * time.Millisecond

// long is the limit for tests where the limit must not fire.
const long = time.Hour

func TestGuardRoundTrip(t *testing.T) {
	t.Parallel()
	f := keychaintest.New()
	s := keychain.Guard(f, long)
	ctx := context.Background()
	if err := s.Set(ctx, name, secret); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.Secret(name); got != secret {
		t.Fatalf("stored %q", got)
	}
	if got, err := s.Get(ctx, name); err != nil || got != secret {
		t.Fatalf("Get: %q %v", got, err)
	}
	if err := s.Delete(ctx, name); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, name); err != keychain.ErrNotFound {
		t.Fatalf("Get after Delete: %v", err)
	}
	if err := s.Delete(ctx, name); err != keychain.ErrNotFound {
		t.Fatalf("Delete after Delete: %v", err)
	}
	// Set, read-back Get, Get, Delete, Get, Delete.
	if f.Calls() != 6 {
		t.Errorf("calls = %d, want 6", f.Calls())
	}
}

func TestValidName(t *testing.T) {
	t.Parallel()
	good := []string{"a", "prod", "Prod-1", "a.b_c-d@e:f", strings.Repeat("x", keychain.MaxNameBytes), "0"}
	bad := []string{"", strings.Repeat("x", keychain.MaxNameBytes+1), "a b", "a/b", "a\nb", "a'b", `a"b`, "a;b",
		"a$b", "é", "a\x00b", "-\t", "名前", "a\\b", "a=b", "a,b"}
	for _, n := range good {
		if !keychain.ValidName(n) {
			t.Errorf("ValidName(%q) = false", n)
		}
	}
	for _, n := range bad {
		if keychain.ValidName(n) {
			t.Errorf("ValidName(%q) = true", n)
		}
	}
}

// Bad names and secrets are refused before the keychain is called.
func TestGuardChecksBeforeCalling(t *testing.T) {
	t.Parallel()
	f := keychaintest.New().FailIfCalled(t)
	s := keychain.Guard(f, long)
	ctx := context.Background()
	for _, n := range []string{"", "a b", strings.Repeat("x", 257)} {
		if err := s.Set(ctx, n, secret); err != keychain.ErrInvalidName {
			t.Errorf("Set(%q): %v", n, err)
		}
		if _, err := s.Get(ctx, n); err != keychain.ErrInvalidName {
			t.Errorf("Get(%q): %v", n, err)
		}
		if err := s.Delete(ctx, n); err != keychain.ErrInvalidName {
			t.Errorf("Delete(%q): %v", n, err)
		}
	}
	if err := s.Set(ctx, name, strings.Repeat("s", keychain.MaxSecretBytes+1)); err != keychain.ErrSecretTooLong {
		t.Errorf("long secret: %v", err)
	}
	if err := s.Set(ctx, name, ""); err != keychain.ErrEmptySecret {
		t.Errorf("empty secret: %v", err)
	}
	if f.Calls() != 0 {
		t.Errorf("calls = %d", f.Calls())
	}
}

// A secret of exactly the maximum is stored whole, not truncated.
func TestGuardMaxSecret(t *testing.T) {
	t.Parallel()
	f := keychaintest.New()
	full := strings.Repeat("s", keychain.MaxSecretBytes)
	if err := keychain.Guard(f, long).Set(context.Background(), name, full); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.Secret(name); got != full {
		t.Errorf("stored %d bytes", len(got))
	}
}

// A keychain that never answers: every call returns ErrTimeout at the limit.
func TestGuardTimeout(t *testing.T) {
	t.Parallel()
	f := keychaintest.New().Hang()
	s := keychain.Guard(f, short)
	ctx := context.Background()
	start := time.Now()
	if err := s.Set(ctx, name, secret); err != keychain.ErrTimeout {
		t.Errorf("Set: %v", err)
	}
	if _, err := s.Get(ctx, name); err != keychain.ErrTimeout {
		t.Errorf("Get: %v", err)
	}
	if err := s.Delete(ctx, name); err != keychain.ErrTimeout {
		t.Errorf("Delete: %v", err)
	}
	// Three calls of one limit each, with a generous margin for a loaded machine.
	if d := time.Since(start); d > 3*short+5*time.Second {
		t.Errorf("took %v", d)
	}
}

// A read-back that does not answer is a timeout.
func TestGuardReadBackTimeout(t *testing.T) {
	t.Parallel()
	b := &blocking{release: make(chan struct{})}
	defer close(b.release)
	b.setOK = true
	s := keychain.Guard(b, short)
	if err := s.Set(context.Background(), name, secret); err != keychain.ErrTimeout {
		t.Fatalf("Set: %v", err)
	}
}

// The library ignores contexts. A backend that ignores its context and answers after the limit
// has its answer dropped: the caller already has ErrTimeout, and the late value goes nowhere.
func TestGuardLeftBehindCallIsDropped(t *testing.T) {
	t.Parallel()
	b := &blocking{release: make(chan struct{}), value: secret, returned: make(chan struct{})}
	s := keychain.Guard(b, short)
	got, err := s.Get(context.Background(), name)
	if err != keychain.ErrTimeout || got != "" {
		t.Fatalf("Get: %q %v", got, err)
	}
	close(b.release)
	<-b.returned // the abandoned call finishes without blocking on anyone
}

// The caller's context ends a call at once with the context's error, which the runner reports
// as CANCELLED.
func TestGuardCancelled(t *testing.T) {
	t.Parallel()
	s := keychain.Guard(keychaintest.New().Hang(), long)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Get(ctx, name); !errors.Is(err, context.Canceled) {
		t.Errorf("pre-cancelled Get: %v", err)
	}

	b := &blocking{release: make(chan struct{}), started: make(chan struct{})}
	defer close(b.release)
	ctx2, cancel2 := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- keychain.Guard(b, long).Delete(ctx2, name) }()
	<-b.started
	cancel2()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Delete cancelled mid-call: %v", err)
	}
}

// A read-back that differs fails with ErrMismatch and makes no further call: a value that was
// there before is the caller's to put back, and must not be deleted here.
func TestGuardMismatch(t *testing.T) {
	t.Parallel()
	f := keychaintest.New().WrongReadBack()
	err := keychain.Guard(f, long).Set(context.Background(), name, secret)
	if err != keychain.ErrMismatch {
		t.Fatalf("Set: %v", err)
	}
	if f.Calls() != 2 {
		t.Errorf("%d calls, want Set and its read-back only", f.Calls())
	}
}

// A read-back that finds nothing is a mismatch too.
func TestGuardReadBackMissing(t *testing.T) {
	t.Parallel()
	b := &forgetful{Fake: keychaintest.New()}
	if err := keychain.Guard(b, long).Set(context.Background(), name, secret); err != keychain.ErrMismatch {
		t.Fatalf("Set: %v", err)
	}
}

// Errors from a backend never reach the caller with their text: hostile text holding the
// secret becomes ErrFailed; our own sentinels, even wrapped, come back bare.
func TestGuardSanitizesErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := keychaintest.New().Hostile()
	f.Put(name, secret)
	s := keychain.Guard(f, long)
	errs := []error{s.Set(ctx, name, secret), s.Delete(ctx, name)}
	_, gerr := s.Get(ctx, name)
	errs = append(errs, gerr)
	for _, err := range errs {
		if err != keychain.ErrFailed {
			t.Errorf("hostile error became %v, want ErrFailed", err)
		}
		if keychaintest.IsHostile(err) || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "security") {
			t.Errorf("error carries backend text: %q", err)
		}
	}

	wrapped := keychaintest.New().FailWith(errors.Join(errors.New("dbus said "+secret), keychain.ErrUnavailable))
	if _, err := keychain.Guard(wrapped, long).Get(ctx, name); err != keychain.ErrUnavailable {
		t.Errorf("wrapped sentinel: %v", err)
	}
}

// A panic in the backend becomes ErrFailed, not a crash.
func TestGuardPanic(t *testing.T) {
	t.Parallel()
	if _, err := keychain.Guard(panicky{}, long).Get(context.Background(), name); err != keychain.ErrFailed {
		t.Fatalf("Get: %v", err)
	}
}

func TestGuardConcurrent(t *testing.T) {
	t.Parallel()
	f := keychaintest.New()
	s := keychain.Guard(f, long)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n := "n" + string(rune('a'+i))
			if err := s.Set(context.Background(), n, secret); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if f.Len() != 20 {
		t.Errorf("stored %d", f.Len())
	}
}

// blocking is a backend that ignores its context: Get and Delete wait for release, like the
// library waiting on a prompt. With setOK, Set answers at once.
type blocking struct {
	release  chan struct{}
	started  chan struct{} // closed when the first call starts, if set
	returned chan struct{} // closed when a call returns, if set
	value    string
	setOK    bool
	once     sync.Once
}

func (b *blocking) wait() {
	if b.started != nil {
		b.once.Do(func() { close(b.started) })
	}
	<-b.release
	if b.returned != nil {
		close(b.returned)
	}
}

func (b *blocking) Get(context.Context, string) (string, error) { b.wait(); return b.value, nil }
func (b *blocking) Delete(context.Context, string) error        { b.wait(); return nil }
func (b *blocking) Set(context.Context, string, string) error {
	if b.setOK {
		return nil
	}
	b.wait()
	return nil
}

// forgetful stores nothing: every Get after a Set is ErrNotFound.
type forgetful struct{ *keychaintest.Fake }

func (forgetful) Set(context.Context, string, string) error { return nil }

type panicky struct{}

func (panicky) Get(context.Context, string) (string, error) { panic("bus reply malformed") }
func (panicky) Set(context.Context, string, string) error   { panic("bus reply malformed") }
func (panicky) Delete(context.Context, string) error        { panic("bus reply malformed") }
