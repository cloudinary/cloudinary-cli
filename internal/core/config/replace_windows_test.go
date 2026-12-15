package config

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// On Windows a save while another process has config.json open for reading (a cld run reads
// it without the lock) waits for the reader to close it rather than failing: here the reader
// closes it during the first wait, and the save then succeeds.
func TestStoreSaveWhileReaderHasFileOpen(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	writeFile(t, s.Path, []byte(`{"a": "A"}`), 0o600)
	reader, err := os.Open(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	waits := 0
	s.replaceSleep = func(time.Duration) {
		waits++
		if waits == 1 {
			_ = reader.Close()
		}
	}
	if err := s.Update(context.Background(), func(d *Doc) (bool, error) { d.Set("b", "B"); return true, nil }); err != nil {
		t.Fatalf("save with a reader: %v", err)
	}
	if got := string(readFile(t, s.Path)); !strings.Contains(got, `"b"`) {
		t.Errorf("not saved: %s", got)
	}
	switch waits {
	case 1: // refused while the reader had the file open (the case this guards), then retried
	case 0: // this Windows replaced the file under the reader: the reader still has the old one
		buf := make([]byte, 64)
		n, err := reader.Read(buf)
		if err != nil || string(buf[:n]) != `{"a": "A"}` {
			t.Errorf("replaced at once, but the reader's file reads %q (%v)", buf[:n], err)
		}
	default:
		t.Errorf("%d waits; the reader closed during the first", waits)
	}
}

// A rename waits out both errors of an open file for the long bound; a stat or open waits out a
// sharing violation as long, and access denied only briefly; nothing else is waited out.
func TestBusyFor(t *testing.T) {
	t.Parallel()
	sharing := &os.PathError{Op: "open", Path: "x", Err: errorSharingViolation}
	denied := &os.PathError{Op: "open", Path: "x", Err: syscall.ERROR_ACCESS_DENIED}
	for _, c := range []struct {
		name         string
		err          error
		rename, open time.Duration
	}{
		{"sharing violation", sharing, replaceRetryFor, replaceRetryFor},
		{"access denied", denied, replaceRetryFor, deniedRetryFor},
		{"rename sharing", &os.LinkError{Op: "rename", Err: errorSharingViolation}, replaceRetryFor, replaceRetryFor},
		{"not found", os.ErrNotExist, 0, 0},
		{"other", errorLockViolation, 0, 0},
	} {
		if r, o := renameBusyFor(c.err), openBusyFor(c.err); r != c.rename || o != c.open {
			t.Errorf("%s: rename %v, open %v; want %v, %v", c.name, r, o, c.rename, c.open)
		}
	}
}

// A read while another process holds config.json for deletion (as a rename over it does) waits
// for it rather than failing: here the holder lets go during the first wait.
func TestOpenRegularWhileTheFileIsBeingReplaced(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(`{"a": "A"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	name, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		t.Fatal(err)
	}
	const deleteAccess = 0x00010000 // DELETE: what a rename over the file holds it with
	h, err := syscall.CreateFile(name, deleteAccess|syscall.GENERIC_READ, 0, nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	release := func() {
		if !closed {
			closed = true
			_ = syscall.CloseHandle(h)
		}
	}
	defer release()
	saved := openSleep
	t.Cleanup(func() { openSleep = saved })
	waits := 0
	openSleep = func(time.Duration) { waits++; release() }
	f, err := openRegular(p)
	if err != nil {
		t.Fatalf("read while held: %v", err)
	}
	data, _ := io.ReadAll(f)
	_ = f.Close()
	if string(data) != `{"a": "A"}` || waits == 0 {
		t.Errorf("read %q after %d waits; want the file, after waiting for the holder", data, waits)
	}
}

// A read's own handle shares deletion: a save that replaces the file while cld holds it open
// for reading goes through, at once or after the holder closes it.
func TestStoreSaveWhileOwnReaderHasFileOpen(t *testing.T) {
	t.Parallel()
	s := testStore(t)
	writeFile(t, s.Path, []byte(`{"a": "A"}`), 0o600)
	reader, err := openRead(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close() }()
	waits := 0
	s.replaceSleep = func(time.Duration) {
		waits++
		_ = reader.Close()
	}
	if err := s.Update(context.Background(), func(d *Doc) (bool, error) { d.Set("b", "B"); return true, nil }); err != nil {
		t.Fatalf("save with a reader: %v", err)
	}
	t.Logf("waits for the reader to close: %d (0: this Windows replaces a file open with FILE_SHARE_DELETE)", waits)
}
