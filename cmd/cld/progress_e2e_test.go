package main

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestE2EUploadProgressPiped runs the built `cld upload` of a file sent in parts and a small
// file against a local server, with stderr on a pipe: progress is today's plain lines, one per
// event in order, with no carriage return and no escape sequence (the live line is only for a
// terminal), and the outcome comes after them.
func TestE2EUploadProgressPiped(t *testing.T) {
	if testing.Short() {
		t.Skip("built-binary test runs `go build`; skipped under -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), e2eTimeout)
	defer cancel()
	bin := buildCLD(ctx, t)
	api := &taskServer{}
	srv := httptest.NewServer(api)
	defer srv.Close()
	env := e2eEnv(t, dummyURL(srv.URL), "LANG=en_US.UTF-8", "COLORTERM=truecolor")

	dir := t.TempDir()
	big, small := filepath.Join(dir, "big.jpg"), filepath.Join(dir, "small.jpg")
	const size = 21 << 20 // over 20 MB: sent in parts of 5 MiB
	if err := os.WriteFile(big, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(small, []byte("tiny"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := runCLD(ctx, t, bin, env, "upload", big, small, "--folder", "f", "--part-size", "5242880")
	noSecret(t, "upload", r)
	if r.code != 0 {
		t.Fatalf("upload: exit %d, stdout %q, stderr %q", r.code, r.stdout, r.stderr)
	}
	var want strings.Builder
	const part = 5 << 20
	parts := (size + part - 1) / part
	for i := 1; i <= parts; i++ {
		fmt.Fprintf(&want, "upload.part: file=%s part=%d parts=%d bytes_sent=%d bytes_total=%d\n", big, i, parts, min(i*part, size), size)
	}
	fmt.Fprintf(&want, "upload.done: file=%s public_id=f/big existing=false\n", big)
	fmt.Fprintf(&want, "upload.part: file=%s part=1 parts=1 bytes_sent=4 bytes_total=4\n", small)
	fmt.Fprintf(&want, "upload.done: file=%s public_id=f/small existing=false\n", small)
	if !strings.HasPrefix(r.stderr, want.String()) {
		t.Errorf("stderr:\n%s\nwant it to start with\n%s", r.stderr, want.String())
	}
	if strings.ContainsAny(r.stderr+r.stdout, "\r\x1b") {
		t.Errorf("a carriage return or escape off a terminal: %q %q", r.stdout, r.stderr)
	}
	if rest := strings.TrimPrefix(r.stderr, want.String()); !strings.HasPrefix(rest, "Uploaded 2 files to f in demo.\n") {
		t.Errorf("outcome after progress: %q", rest)
	}
}
