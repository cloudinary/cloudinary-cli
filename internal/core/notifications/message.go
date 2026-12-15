// Package notifications reads and acknowledges Cloudinary's polling notifications:
// the client of the Notifications API's two calls, the check of each message's signature, the
// batch IDs cld makes, and the mapping of the service's refusals to cld's error codes.
//
// Messages are kept as the service sent them: the notification is the decoded signed bytes,
// unchanged, and unknown envelope members stay in Envelope. The package uses only the standard
// library and other internal/core packages, and writes to no stream.
package notifications

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/sign"
)

// Verification is the outcome of a message's signature check (contract, Signature check).
type Verification string

const (
	// Verified: the signature matched under SHA-1 or SHA-256.
	Verified Verification = "verified"
	// Failed: the message was checked and no signature matched. It is never used or
	// acknowledged.
	Failed Verification = "failed"
	// NotChecked: --no-verify.
	NotChecked Verification = "not checked"
	// NoSecret: the configuration holds no API secret (a sign-in).
	NoSecret Verification = "no secret"
	// OtherKey: the notification names another API key as its signer (signature_key).
	OtherKey Verification = "signed with another key"
)

// Usable reports whether a message in this state may be used and acknowledged: every state but
// Failed.
func (v Verification) Usable() bool { return v != Failed }

// Message is one delivered notification.
type Message struct {
	// Handle acknowledges this delivery (receipt_handle).
	Handle string
	// BatchID and Channel say where the message was filed; one of them is empty.
	BatchID, Channel string
	// Timestamp is the signature timestamp, as sent.
	Timestamp string
	// Signature and SignatureV2 are the signatures as sent; never printed.
	Signature, SignatureV2 string
	// SignedPayload is the signed bytes as sent: base64url text.
	SignedPayload string
	// Notification is the notification, byte for byte what a webhook would have received: the
	// decoded signed bytes. When they cannot be decoded, or are not JSON, it is the envelope's
	// payload member as sent, and the message fails its check.
	Notification json.RawMessage
	// Signed reports whether Notification is the decoded signed bytes.
	Signed bool
	// SigningKey is the notification's signature_key: the API key whose secret signed it.
	SigningKey string
	// Envelope is the message as the service sent it, unknown members included.
	Envelope json.RawMessage
	// Verification is the outcome of the signature check.
	Verification Verification
}

// Verified reports whether the message's signature matched.
func (m Message) Verified() bool { return m.Verification == Verified }

// Type is the notification's notification_type; "error" when it has an error and no type
// (a failed background job); "" otherwise.
func (m Message) Type() string {
	var n struct {
		Type  *string         `json:"notification_type"`
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(m.Notification, &n) != nil {
		return ""
	}
	if n.Type != nil {
		return *n.Type
	}
	if len(n.Error) > 0 && string(n.Error) != "null" {
		return "error"
	}
	return ""
}

// Key is the de-duplication key: the hex SHA-256 of the signed bytes. A redelivery repeats them
// exactly with a new handle, and the envelope has no message ID.
func (m Message) Key() string {
	sum := sha256.Sum256(m.Notification)
	return hex.EncodeToString(sum[:])
}

// envelope is the members of a message cld reads; the rest stay in Message.Envelope.
type envelope struct {
	Handle        string          `json:"receipt_handle"`
	BatchID       string          `json:"batch_id"`
	Channel       string          `json:"channel"`
	Timestamp     json.RawMessage `json:"timestamp"`
	Signature     string          `json:"signature"`
	SignatureV2   string          `json:"signature_v2"`
	SignedPayload string          `json:"signed_payload"`
	Payload       json.RawMessage `json:"payload"`
}

// parseMessage reads one message of a read's answer. The service sends the timestamp as a
// string of Unix seconds; a number is read as its text.
func parseMessage(raw json.RawMessage) (Message, error) {
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return Message{}, err
	}
	m := Message{
		Handle: env.Handle, BatchID: env.BatchID, Channel: env.Channel,
		Signature: env.Signature, SignatureV2: env.SignatureV2, SignedPayload: env.SignedPayload,
		Envelope: append(json.RawMessage(nil), raw...),
	}
	var ts string
	if json.Unmarshal(env.Timestamp, &ts) == nil {
		m.Timestamp = ts
	} else {
		m.Timestamp = strings.TrimSpace(string(env.Timestamp))
	}
	if signed, ok := decodeSigned(env.SignedPayload); ok {
		m.Notification, m.Signed = signed, true
	} else if len(env.Payload) > 0 {
		m.Notification = append(json.RawMessage(nil), env.Payload...)
	} else {
		m.Notification = json.RawMessage("null")
	}
	if m.Signed {
		var n struct {
			Key json.RawMessage `json:"signature_key"`
		}
		if json.Unmarshal(m.Notification, &n) == nil && len(n.Key) > 0 {
			var s string
			if json.Unmarshal(n.Key, &s) == nil {
				m.SigningKey = s
			} else if string(n.Key) != "null" {
				m.SigningKey = string(n.Key)
			}
		}
	}
	return m, nil
}

// decodeSigned decodes a signed_payload: base64url, with or without padding. It reports false
// when the text is not base64url or the bytes are not JSON.
func decodeSigned(s string) (json.RawMessage, bool) {
	if s == "" {
		return nil, false
	}
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
	if err != nil || !json.Valid(b) {
		return nil, false
	}
	return b, true
}

// verify sets m.Verification: not checked with
// noVerify; no secret without one; signed with another key when the notification names a key
// other than apiKey; otherwise checked against the signed bytes with the secret.
func verify(m *Message, apiKey, secret string, noVerify bool) {
	switch {
	case noVerify:
		m.Verification = NotChecked
	case secret == "":
		m.Verification = NoSecret
	case !m.Signed:
		m.Verification = Failed
	case m.SigningKey != "" && m.SigningKey != apiKey:
		m.Verification = OtherKey
	case sign.VerifyNotification(m.Notification, m.Timestamp, []string{m.Signature, m.SignatureV2}, secret):
		m.Verification = Verified
	default:
		m.Verification = Failed
	}
}
