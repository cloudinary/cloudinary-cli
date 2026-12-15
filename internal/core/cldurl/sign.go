package cldurl

import (
	"crypto/sha1" // the SDK defines the short URL signature as SHA-1
	"crypto/sha256"
	"encoding/base64"
	"hash"
)

const (
	signatureSHA1   = "sha1"
	signatureSHA256 = "sha256"

	shortURLSignatureLength = 8
	longURLSignatureLength  = 32
)

// urlSignature returns the s--XXXXXXXX-- path component: the URL-safe base64 of
// the hash of the transformation and source with the API secret appended, cut
// to 8 characters, or to 32 with long_url_signature (which forces SHA-256).
func urlSignature(transformation, sourceToSign string, apiSecret, long, algorithm any) (string, error) {
	if !truthy(apiSecret) {
		return "", errPy("signing a URL needs the API secret",
			"Set the API secret with CLOUDINARY_URL, or drop --sign")
	}
	secret, ok := apiSecret.(string)
	if !ok {
		return "", errType("api_secret", "a string")
	}
	toSign := sourceToSign
	if transformation != "" {
		toSign = transformation + "/" + sourceToSign
		if sourceToSign == "" {
			toSign = transformation
		}
	}
	length := shortURLSignatureLength
	if truthy(long) {
		algorithm = signatureSHA256
		length = longURLSignatureLength
	}
	var h hash.Hash
	switch {
	case eqStr(algorithm, signatureSHA1):
		h = sha1.New()
	case eqStr(algorithm, signatureSHA256):
		h = sha256.New()
	default:
		return "", errPy("unsupported signature algorithm "+pyStr(algorithm),
			"Use signature_algorithm sha1 or sha256")
	}
	h.Write([]byte(toSign + secret))
	sum := base64.URLEncoding.EncodeToString(h.Sum(nil))
	return "s--" + sum[:length] + "--", nil
}
