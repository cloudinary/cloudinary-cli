package notifications

import (
	"bytes"
	"errors"
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"
)

// serviceRule is the service's rule for a batch ID.
var serviceRule = regexp.MustCompile(`^[A-Za-z0-9_\-./:]{1,128}$`)

// seeded is a reproducible byte source for tests.
type seeded struct{ r *rand.ChaCha8 }

func (s seeded) Read(p []byte) (int, error) { return s.r.Read(p) }

func TestNewBatchIDShape(t *testing.T) {
	t.Parallel()
	id, err := NewBatchID(bytes.NewReader(make([]byte, 16)))
	if err != nil {
		t.Fatal(err)
	}
	if id != "cld-AAAAAAAAAAAAAAAAAAAAAA" {
		t.Errorf("zero bytes gave %q", id)
	}
	shape := regexp.MustCompile(`^cld-[A-Za-z0-9_-]{22}$`)
	src := seeded{rand.NewChaCha8([32]byte{9})}
	seen := map[string]bool{}
	for range 1000 {
		id, err := NewBatchID(src)
		if err != nil {
			t.Fatal(err)
		}
		if !shape.MatchString(id) || !serviceRule.MatchString(id) || !ValidBatchID(id) {
			t.Fatalf("batch ID %q does not have the shape", id)
		}
		if seen[id] {
			t.Fatalf("batch ID %q made twice", id)
		}
		seen[id] = true
	}
}

func TestNewBatchIDReaderFails(t *testing.T) {
	t.Parallel()
	if _, err := NewBatchID(bytes.NewReader(make([]byte, 5))); err == nil {
		t.Error("a short read made a batch ID")
	}
	if _, err := NewBatchID(errReader{}); err == nil {
		t.Error("a failing reader made a batch ID")
	}
	// nil reads from crypto/rand.
	id, err := NewBatchID(nil)
	if err != nil || !ValidBatchID(id) || !strings.HasPrefix(id, "cld-") {
		t.Errorf("crypto/rand: %q %v", id, err)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("no entropy") }

func TestValidBatchID(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"a", "cld-Zk3v0pQ7mX1cR8tYb2NwEA", "A_b-c.d/e:f", strings.Repeat("x", 128), "0", "my/batch:1.2"} {
		if !ValidBatchID(s) {
			t.Errorf("ValidBatchID(%q) = false", s)
		}
	}
	for _, s := range []string{"", strings.Repeat("x", 129), "has space", "bang!", "café", "a\nb", "tab\t", "a+b", "a@b", "a%20"} {
		if ValidBatchID(s) {
			t.Errorf("ValidBatchID(%q) = true", s)
		}
	}
}

func TestFileBatchID(t *testing.T) {
	t.Parallel()
	if got := FileBatchID("cld-Zk3v0pQ7mX1cR8tYb2NwEA", 1); got != "cld-Zk3v0pQ7mX1cR8tYb2NwEA.1" {
		t.Errorf("FileBatchID = %q", got)
	}
	if got := FileBatchID("cld-x", 12); got != "cld-x.12" || !ValidBatchID(got) {
		t.Errorf("FileBatchID = %q", got)
	}
}

func TestCheckBatchID(t *testing.T) {
	t.Parallel()
	if err := CheckBatchID("--batch-id", "ok-1"); err != nil {
		t.Errorf("valid ID refused: %v", err)
	}
	err := CheckBatchID("--batch-id", "bad id!")
	e := usageError(t, err)
	if !strings.Contains(e.Message, "--batch-id") || !strings.Contains(e.Fix, `[A-Za-z0-9_\-./:]`) {
		t.Errorf("message %q fix %q", e.Message, e.Fix)
	}
}
