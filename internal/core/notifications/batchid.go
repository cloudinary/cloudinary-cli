package notifications

import (
	"crypto/rand"
	"encoding/base64"
	"io"
	"regexp"
	"strconv"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// PollTarget is the anonymous polling target: the notification address that files a request's
// notifications under its batch ID.
const PollTarget = "poll://*"

// BatchIDRule is the service's rule for a batch ID, as people read it.
const BatchIDRule = `[A-Za-z0-9_\-./:]{1,128}`

var batchIDPattern = regexp.MustCompile(`^` + BatchIDRule + `$`)

// batchIDBytes is how many random bytes a batch ID carries: 128 bits.
const batchIDBytes = 16

// NewBatchID returns a batch ID made by cld: "cld-" and 22 base64url characters of 16 bytes
// read from r (crypto/rand when r is nil), for example cld-Zk3v0pQ7mX1cR8tYb2NwEA.
func NewBatchID(r io.Reader) (string, error) {
	if r == nil {
		r = rand.Reader
	}
	b := make([]byte, batchIDBytes)
	if _, err := io.ReadFull(r, b); err != nil {
		e := clierr.New(clierr.Internal, "Could not make a batch ID: "+err.Error())
		e.Fix = "Run the same command again, or give a batch ID yourself."
		return "", e
	}
	return "cld-" + base64.RawURLEncoding.EncodeToString(b), nil
}

// ValidBatchID reports whether s follows the service's rule for a batch ID.
func ValidBatchID(s string) bool { return batchIDPattern.MatchString(s) }

// CheckBatchID returns USAGE naming flag when id does not follow the service's rule.
func CheckBatchID(flag, id string) error {
	if ValidBatchID(id) {
		return nil
	}
	e := clierr.New(clierr.Usage, flag+" is not a batch ID the notification service accepts.")
	e.Fix = "Use 1 to 128 characters from " + BatchIDRule + "; nothing was sent."
	return e
}

// FileBatchID is the batch ID of the n-th file (from 1) of a run of several files under id:
// each file gets its own, since a failure notification names no file.
func FileBatchID(id string, n int) string { return id + "." + strconv.Itoa(n) }
