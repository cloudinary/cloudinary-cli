package config

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// replaceFile tries a rename refused as busy again, every replaceStep for up to
// replaceRetryFor, and returns any other error at once.
func TestReplaceFileRetriesOnlyBusy(t *testing.T) {
	t.Parallel()
	busyErr, otherErr := errors.New("busy"), errors.New("other")
	busy := func(err error) time.Duration {
		if errors.Is(err, busyErr) {
			return replaceRetryFor
		}
		return 0
	}
	for _, c := range []struct {
		name    string
		fails   []error // the errors of the first renames; then it succeeds
		want    error
		renames int
		waited  time.Duration
	}{
		{"at once", nil, nil, 1, 0},
		{"busy twice", []error{busyErr, busyErr}, nil, 3, 2 * replaceStep},
		{"another error", []error{otherErr}, otherErr, 1, 0},
		{"busy, then another error", []error{busyErr, otherErr}, otherErr, 2, replaceStep},
	} {
		renames := 0
		var waited time.Duration
		err := replaceFile(func(string, string) error {
			renames++
			if renames <= len(c.fails) {
				return c.fails[renames-1]
			}
			return nil
		}, "a", "b", busy, func(d time.Duration) { waited += d })
		if !errors.Is(err, c.want) || err == nil && c.want != nil || renames != c.renames || waited != c.waited {
			t.Errorf("%s: %v after %d renames, waited %v; want %v, %d, %v", c.name, err, renames, waited, c.want, c.renames, c.waited)
		}
	}
	// Busy for good: given up once replaceRetryFor has passed, with the busy error.
	renames := 0
	var waited time.Duration
	err := replaceFile(func(string, string) error { renames++; return busyErr }, "a", "b", busy,
		func(d time.Duration) { waited += d })
	if !errors.Is(err, busyErr) || waited != replaceRetryFor || renames != int(replaceRetryFor/replaceStep)+1 {
		t.Errorf("busy for good: %v after %d renames, waited %v", err, renames, waited)
	}
}

// A missing file, a directory and a file that opens are answered at once on every system: only
// an error openBusyFor gives a time for (Windows' sharing errors) is tried again, so neither a real
// not-found nor any other system's error waits.
func TestOpenRegularNeverWaitsForAnAnswer(t *testing.T) {
	saved := openSleep
	t.Cleanup(func() { openSleep = saved })
	openSleep = func(time.Duration) { t.Error("openRegular waited") }
	dir := t.TempDir()
	if _, err := openRegular(filepath.Join(dir, "absent.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing: %v", err)
	}
	if _, err := openRegular(dir); !errors.Is(err, errNotRegular) {
		t.Errorf("directory: %v", err)
	}
	p := filepath.Join(dir, "config.json")
	if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := openRegular(p)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(f)
	_ = f.Close()
	if err != nil || string(data) != "{}" {
		t.Errorf("read %q, %v", data, err)
	}
}

// retryBusy runs any operation as replaceFile runs a rename.
func TestRetryBusy(t *testing.T) {
	t.Parallel()
	busyErr := errors.New("busy")
	calls := 0
	var waited time.Duration
	err := retryBusy(func() error {
		calls++
		if calls < 3 {
			return busyErr
		}
		return nil
	}, func(err error) time.Duration {
		if errors.Is(err, busyErr) {
			return replaceRetryFor
		}
		return 0
	}, func(d time.Duration) { waited += d })
	if err != nil || calls != 3 || waited != 2*replaceStep {
		t.Errorf("%v after %d calls, waited %v", err, calls, waited)
	}
}

// Each error is waited out for its own bound: a long one (a rename refused while a reader has
// the file open) for replaceRetryFor, a short one (an open refused as access denied) for
// deniedRetryFor only, then returned.
func TestRetryBusyBounds(t *testing.T) {
	t.Parallel()
	longErr, shortErr := errors.New("sharing"), errors.New("denied")
	busyFor := func(err error) time.Duration {
		switch {
		case errors.Is(err, longErr):
			return replaceRetryFor
		case errors.Is(err, shortErr):
			return deniedRetryFor
		}
		return 0
	}
	for _, c := range []struct {
		err   error
		bound time.Duration
	}{{longErr, replaceRetryFor}, {shortErr, deniedRetryFor}} {
		calls := 0
		var waited time.Duration
		err := retryBusy(func() error { calls++; return c.err }, busyFor, func(d time.Duration) { waited += d })
		if !errors.Is(err, c.err) || waited != c.bound || calls != int(c.bound/replaceStep)+1 {
			t.Errorf("%v: %v after %d calls, waited %v; want the error after %v", c.err, err, calls, waited, c.bound)
		}
	}
	if deniedRetryFor >= replaceRetryFor || deniedRetryFor > 200*time.Millisecond {
		t.Errorf("denied bound %v, rename bound %v", deniedRetryFor, replaceRetryFor)
	}
}
