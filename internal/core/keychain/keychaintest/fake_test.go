package keychaintest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
)

const (
	name   = "prod"
	secret = "not-a-real-secret-0000"
)

func TestFakeStore(t *testing.T) {
	t.Parallel()
	f := New()
	ctx := context.Background()
	if _, err := f.Get(ctx, name); !errors.Is(err, keychain.ErrNotFound) {
		t.Fatalf("Get: %v", err)
	}
	if err := f.Set(ctx, name, secret); err != nil {
		t.Fatal(err)
	}
	if got, err := f.Get(ctx, name); err != nil || got != secret {
		t.Fatalf("Get: %q %v", got, err)
	}
	if err := f.Delete(ctx, name); err != nil {
		t.Fatal(err)
	}
	if err := f.Delete(ctx, name); !errors.Is(err, keychain.ErrNotFound) {
		t.Fatalf("Delete: %v", err)
	}
	if f.Calls() != 5 || f.Len() != 0 {
		t.Errorf("calls %d, len %d", f.Calls(), f.Len())
	}
	f.Put(name, secret)
	if s, ok := f.Secret(name); !ok || s != secret || f.Calls() != 5 {
		t.Errorf("Put/Secret: %q %v, calls %d", s, ok, f.Calls())
	}
}

func TestFakeHang(t *testing.T) {
	t.Parallel()
	if New().Hangs() || New().FailWith(keychain.ErrFailed).Hangs() {
		t.Error("a Fake not in Hang mode reports that it hangs")
	}
	f := New().Hang()
	if !f.Hangs() {
		t.Error("a Fake in Hang mode reports that it does not hang")
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := f.Get(ctx, name); done <- err }()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("Get: %v", err)
	}
}

func TestFakeFailWith(t *testing.T) {
	t.Parallel()
	want := errors.New("boom")
	f := New().FailWith(want)
	ctx := context.Background()
	if err := f.Set(ctx, name, secret); err != want {
		t.Errorf("Set: %v", err)
	}
	if _, err := f.Get(ctx, name); err != want {
		t.Errorf("Get: %v", err)
	}
	if err := f.Delete(ctx, name); err != want {
		t.Errorf("Delete: %v", err)
	}
	f.FailWith(nil)
	if err := f.Set(ctx, name, secret); err != nil {
		t.Errorf("after FailWith(nil): %v", err)
	}
}

func TestFakeWrongReadBack(t *testing.T) {
	t.Parallel()
	f := New().WrongReadBack()
	ctx := context.Background()
	if err := f.Set(ctx, name, secret); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.Get(ctx, name); got == secret {
		t.Error("read back the right value")
	}
}

func TestFakeHostile(t *testing.T) {
	t.Parallel()
	f := New().Hostile()
	f.Put(name, secret)
	ctx := context.Background()
	_, gerr := f.Get(ctx, name)
	for _, err := range []error{f.Set(ctx, name, secret), gerr, f.Delete(ctx, name)} {
		if !IsHostile(err) || !strings.Contains(err.Error(), secret) {
			t.Errorf("not hostile: %v", err)
		}
	}
}

// recorder is a testing.TB that records Errorf instead of failing.
type recorder struct {
	testing.TB
	mu   sync.Mutex
	msgs []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, fmt.Sprintf(format, args...))
}

func TestFakeFailIfCalled(t *testing.T) {
	t.Parallel()
	r := &recorder{TB: t}
	f := New().FailIfCalled(r)
	f.Put(name, secret)
	if _, err := f.Get(context.Background(), name); !errors.Is(err, keychain.ErrFailed) {
		t.Errorf("Get: %v", err)
	}
	if len(r.msgs) != 1 || f.Calls() != 1 {
		t.Errorf("msgs %q, calls %d", r.msgs, f.Calls())
	}
}

func TestFakeConcurrent(t *testing.T) {
	t.Parallel()
	f := New()
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n := fmt.Sprintf("n%d", i)
			ctx := context.Background()
			_ = f.Set(ctx, n, secret)
			_, _ = f.Get(ctx, n)
			_ = f.Calls()
		}()
	}
	wg.Wait()
	if f.Len() != 50 || f.Calls() != 100 {
		t.Errorf("len %d, calls %d", f.Len(), f.Calls())
	}
}
