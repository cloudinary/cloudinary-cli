package sign

import (
	"crypto/sha1" // SHA-1 is the default digest of notification signatures.
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"hash"
	"strings"
)

// NotificationSignature returns the lowercase hex signature of a notification: the digest, with
// alg, of the signed bytes, then the timestamp as its decimal text, then the API secret.
//
// This concatenation follows the Notifications API reference (it is the public webhook rule);
// it has not been confirmed against the live service. It is the one place the rule lives; the
// opt-in live test checks it on a cloud whose signing key is held.
func NotificationSignature(signed []byte, timestamp, secret string, alg Algorithm) string {
	var h hash.Hash
	if alg == SHA256 {
		h = sha256.New()
	} else {
		h = sha1.New()
	}
	h.Write(signed)
	h.Write([]byte(timestamp))
	h.Write([]byte(secret))
	return hex.EncodeToString(h.Sum(nil))
}

// VerifyNotification reports whether one of signatures (a message's signature and, when sent,
// signature_v2; empty ones are skipped) is the SHA-1 or the SHA-256 NotificationSignature of
// signed and timestamp with secret. Hex case is ignored. Each comparison takes constant time for
// its length. An empty secret verifies nothing.
func VerifyNotification(signed []byte, timestamp string, signatures []string, secret string) bool {
	if secret == "" {
		return false
	}
	want := []string{
		NotificationSignature(signed, timestamp, secret, SHA1),
		NotificationSignature(signed, timestamp, secret, SHA256),
	}
	ok := 0
	for _, s := range signatures {
		got := []byte(strings.ToLower(strings.TrimSpace(s)))
		if len(got) == 0 {
			continue
		}
		for _, w := range want {
			ok |= subtle.ConstantTimeCompare(got, []byte(w))
		}
	}
	return ok == 1
}
