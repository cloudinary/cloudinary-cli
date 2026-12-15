// Package signin is cld's side of OAuth sign-in: the authorization code
// flow with PKCE on a loopback redirect, the token, refresh and revocation calls, reading a
// token's claims, where a sign-in's tokens are stored, and the token source that refreshes them
// under the config lock for every request a signed-in configuration sends.
//
// It uses only the standard library and other internal/core packages, and writes to no
// stream. No error it returns carries a token, an authorization code, a code verifier or a
// state value; every token is passed to the caller's Declare function as soon as it is known,
// so the run masks it.
package signin

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
)

// randomText returns n random bytes as unpadded base64url text.
func randomText(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// NewVerifier returns a fresh PKCE code verifier (RFC 7636): 32 random bytes, 43 characters.
func NewVerifier() (string, error) { return randomText(32) }

// NewState returns a fresh state value: 24 random bytes, 32 characters.
func NewState() (string, error) { return randomText(24) }

// Challenge is the S256 code challenge of verifier.
func Challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
