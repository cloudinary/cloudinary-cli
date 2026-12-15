package compat

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

// countingFile is a file whose opens and closes are counted.
type countingFile struct {
	io.Reader
	closes *int
}

func (c countingFile) Close() error { *c.closes++; return nil }

// A lazyFile opens its file once, on first use; after Close a read or seek fails with
// os.ErrClosed and never opens the file again, which would leave a handle nothing closes (an
// HTTP transport can still read a request body after the answer came).
func TestLazyFileStaysClosed(t *testing.T) {
	t.Parallel()
	opens, closes := 0, 0
	lf := &lazyFile{open: func() (io.ReadCloser, error) {
		opens++
		return countingFile{Reader: strings.NewReader("data"), closes: &closes}, nil
	}}
	if err := lf.Close(); err != nil || opens != 0 {
		t.Fatalf("close before use: %v, %d opens", err, opens)
	}
	if _, err := lf.Read(make([]byte, 4)); !errors.Is(err, os.ErrClosed) {
		t.Errorf("read after close: %v", err)
	}
	if _, err := lf.Seek(0, io.SeekStart); !errors.Is(err, os.ErrClosed) {
		t.Errorf("seek after close: %v", err)
	}
	if opens != 0 {
		t.Errorf("opened %d times after Close", opens)
	}

	lf = &lazyFile{open: func() (io.ReadCloser, error) {
		opens++
		return countingFile{Reader: strings.NewReader("data"), closes: &closes}, nil
	}}
	if b, err := io.ReadAll(lf); err != nil || string(b) != "data" || opens != 1 {
		t.Fatalf("read: %q %v, %d opens", b, err, opens)
	}
	if err := lf.Close(); err != nil || closes != 1 {
		t.Fatalf("close: %v, %d closes", err, closes)
	}
	if _, err := lf.Read(make([]byte, 4)); !errors.Is(err, os.ErrClosed) || opens != 1 {
		t.Errorf("read after close: %v, %d opens", err, opens)
	}
}
