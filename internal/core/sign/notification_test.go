package sign

import (
	"strings"
	"testing"
)

// Fixed vectors computed outside Go (Python's hashlib) over signed + timestamp + secret, with a
// made-up secret.
const (
	nSigned    = `{"notification_type":"eager","public_id":"x"}`
	nTimestamp = "1796299070"
	nSecret    = "made-up-notification-secret"
	nSHA1      = "67655d625815343f78626f733b2105cbd2f4b41a"
	nSHA256    = "9aac2b95bd02607d7668d9cfae8b4d197efdbfabf7736ae4d2dccfc87bfccd32"
)

func TestNotificationSignatureVectors(t *testing.T) {
	t.Parallel()
	if got := NotificationSignature([]byte(nSigned), nTimestamp, nSecret, SHA1); got != nSHA1 {
		t.Errorf("SHA-1 = %s, want %s", got, nSHA1)
	}
	if got := NotificationSignature([]byte(nSigned), nTimestamp, nSecret, SHA256); got != nSHA256 {
		t.Errorf("SHA-256 = %s, want %s", got, nSHA256)
	}
}

func TestVerifyNotification(t *testing.T) {
	t.Parallel()
	signed := []byte(nSigned)
	changed := []byte(strings.Replace(nSigned, `"x"`, `"y"`, 1))
	cases := []struct {
		name       string
		signed     []byte
		timestamp  string
		signatures []string
		secret     string
		want       bool
	}{
		{"sha1", signed, nTimestamp, []string{nSHA1}, nSecret, true},
		{"sha256", signed, nTimestamp, []string{nSHA256}, nSecret, true},
		{"upper-case hex", signed, nTimestamp, []string{strings.ToUpper(nSHA1)}, nSecret, true},
		{"signature_v2 only", signed, nTimestamp, []string{"", nSHA256}, nSecret, true},
		{"second of two matches", signed, nTimestamp, []string{strings.Repeat("0", 40), nSHA1}, nSecret, true},
		{"wrong secret", signed, nTimestamp, []string{nSHA1, nSHA256}, nSecret + "x", false},
		{"changed byte", changed, nTimestamp, []string{nSHA1, nSHA256}, nSecret, false},
		{"other timestamp", signed, "1796299071", []string{nSHA1, nSHA256}, nSecret, false},
		{"no signature", signed, nTimestamp, nil, nSecret, false},
		{"empty signatures", signed, nTimestamp, []string{"", ""}, nSecret, false},
		{"no secret", signed, nTimestamp, []string{nSHA1}, "", false},
		{"truncated", signed, nTimestamp, []string{nSHA1[:39]}, nSecret, false},
		{"sha1 digest padded to 64", signed, nTimestamp, []string{nSHA1 + strings.Repeat("0", 24)}, nSecret, false},
		{"not hex", signed, nTimestamp, []string{"<signature>"}, nSecret, false},
	}
	for _, c := range cases {
		if got := VerifyNotification(c.signed, c.timestamp, c.signatures, c.secret); got != c.want {
			t.Errorf("%s: VerifyNotification = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestVerifyNotificationOrder: the timestamp follows the signed bytes and the secret is last;
// the other orders do not verify.
func TestVerifyNotificationOrder(t *testing.T) {
	t.Parallel()
	for _, wrong := range []string{
		NotificationSignature([]byte(nTimestamp+nSigned), "", nSecret, SHA1),
		NotificationSignature([]byte(nSigned), "", nSecret, SHA1),
	} {
		if VerifyNotification([]byte(nSigned), nTimestamp, []string{wrong}, nSecret) {
			t.Errorf("a signature over another concatenation verified: %s", wrong)
		}
	}
}
