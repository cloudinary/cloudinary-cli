// Package sign computes Cloudinary API request signatures.
//
// It is a port of the Python SDK 1.47.0 (cloudinary.utils): cleanup_params, the truthiness test
// in api_string_to_sign, and api_sign_request. The CLI signs with its own code, never the Go
// SDK.
//
// The string to sign is built from every parameter kept by [Serialize]: each becomes "key=value";
// with signature version 2 or later, each "&" inside that pair is replaced by "%26" (version 1
// leaves it); the pairs are sorted as strings and joined with "&"; the secret is appended. The
// signature is the lowercase hex digest of that string's UTF-8 bytes with SHA-1 (the default) or
// SHA-256.
//
// The package uses only the standard library and writes to no stream.
package sign

import (
	"crypto/sha1" // SHA-1 is what the Cloudinary API verifies by default.
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"math"
	"slices"
	"strconv"
	"strings"
)

// Algorithm is the digest used for a signature.
type Algorithm string

const (
	// SHA1 is the default algorithm.
	SHA1 Algorithm = "sha1"
	// SHA256 is chosen by signature_algorithm=sha256 on the credentials.
	SHA256 Algorithm = "sha256"
)

// DefaultVersion is the signature version the SDK uses unless told otherwise.
const DefaultVersion = 2

// ParseAlgorithm returns the algorithm named s ("sha1" or "sha256", any case). An empty s is
// SHA1. Any other name is reported with ok false, and SHA1 is returned.
func ParseAlgorithm(s string) (alg Algorithm, ok bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", string(SHA1):
		return SHA1, true
	case string(SHA256):
		return SHA256, true
	}
	return SHA1, false
}

// Param is one parameter to sign, with its value already serialised by [Serialize].
type Param struct {
	Key   string
	Value string
}

// Serialize returns v as the SDK writes it into the string to sign, and whether it is signed at
// all. It follows cleanup_params followed by api_string_to_sign's "if v" test:
//
//   - nil and "" are dropped;
//   - a bool becomes "1" or "0" (cleanup_params runs first, so false is kept as "0");
//   - an integer or float equal to zero is dropped (it is falsy in Python), any other number is
//     written as Python's str() writes it (floats as repr: 1.0, 1.5, 1e+16);
//   - a []string is joined with ","; an empty list is dropped, but a list of empty strings is
//     kept (it is truthy in Python);
//   - any other type is not supported and is dropped, so a caller notices in tests.
//
// The SDK also leaves a dropped value out of the request it sends, so a caller sending exactly
// the parameters Serialize keeps signs exactly what it sends.
func Serialize(v any) (string, bool) {
	switch x := v.(type) {
	case nil:
		return "", false
	case string:
		return x, x != ""
	case bool:
		if x {
			return "1", true
		}
		return "0", true
	case int:
		return intValue(int64(x))
	case int8:
		return intValue(int64(x))
	case int16:
		return intValue(int64(x))
	case int32:
		return intValue(int64(x))
	case int64:
		return intValue(x)
	case uint:
		return uintValue(uint64(x))
	case uint8:
		return uintValue(uint64(x))
	case uint16:
		return uintValue(uint64(x))
	case uint32:
		return uintValue(uint64(x))
	case uint64:
		return uintValue(x)
	case float32:
		return floatValue(float64(x))
	case float64:
		return floatValue(x)
	case []string:
		if len(x) == 0 {
			return "", false
		}
		return strings.Join(x, ","), true
	}
	return "", false
}

func intValue(n int64) (string, bool) {
	return strconv.FormatInt(n, 10), n != 0
}

func uintValue(n uint64) (string, bool) {
	return strconv.FormatUint(n, 10), n != 0
}

func floatValue(f float64) (string, bool) {
	return PythonFloat(f), f != 0
}

// PythonFloat writes f as Python's repr (and str) does: the shortest digits that read back as
// f, in fixed notation with at least one decimal when the exponent is from -4 to 15, otherwise
// in scientific notation with a signed exponent of at least two digits.
func PythonFloat(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	sci := strconv.FormatFloat(f, 'e', -1, 64)
	exp, err := strconv.Atoi(sci[strings.IndexByte(sci, 'e')+1:])
	if err != nil || exp < -4 || exp >= 16 {
		return sci
	}
	fixed := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(fixed, ".") {
		fixed += ".0"
	}
	return fixed
}

// StringToSign returns the string to sign for params, before the secret is appended: every
// param as "key=value", with "&" escaped as "%26" inside each pair from version 2 on, sorted
// and joined with "&". Every param given is included; filter values through [Serialize] first.
func StringToSign(params []Param, version int) string {
	pairs := make([]string, 0, len(params))
	for _, p := range params {
		pair := p.Key + "=" + p.Value
		if version >= 2 {
			pair = strings.ReplaceAll(pair, "&", "%26")
		}
		pairs = append(pairs, pair)
	}
	slices.Sort(pairs)
	return strings.Join(pairs, "&")
}

// Sign returns the hex signature of params with secret, as api_sign_request computes it. An
// unknown algorithm signs with SHA-1; use [ParseAlgorithm] to reject one first.
func Sign(params []Param, secret string, alg Algorithm, version int) string {
	var h hash.Hash
	if alg == SHA256 {
		h = sha256.New()
	} else {
		h = sha1.New()
	}
	h.Write([]byte(StringToSign(params, version) + secret))
	return hex.EncodeToString(h.Sum(nil))
}
