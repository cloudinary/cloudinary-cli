package notifications

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/sign"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

func receive(t *testing.T, c *Client, addr Address, opts ReceiveOptions) []Message {
	t.Helper()
	msgs, err := c.Receive(context.Background(), addr, opts)
	if err != nil {
		t.Fatalf("Receive: %v", err)
	}
	return msgs
}

// TestReceiveQuery: one GET to the messages address of the cloud, with exactly one address and
// the three limits, in this order, authenticated with the key pair.
func TestReceiveQuery(t *testing.T) {
	t.Parallel()
	s := &script{t: t, answers: []answer{okBody(`{}`), okBody(`{}`)}}
	c, _ := newTestClient(s)
	receive(t, c, Address{BatchID: "cld-Zk3v0pQ7mX1cR8tYb2NwEA"}, DefaultReceiveOptions())
	receive(t, c, Address{Channel: "orders in"}, ReceiveOptions{WaitSeconds: 0, MaxMessages: 100, Visibility: 600})
	want := []string{
		testHost + "/v2/notifications/demo/messages?batch_id=cld-Zk3v0pQ7mX1cR8tYb2NwEA&wait_seconds=20&max_messages=10&visibility_timeout=30",
		testHost + "/v2/notifications/demo/messages?channel=orders+in&wait_seconds=0&max_messages=100&visibility_timeout=600",
	}
	for i, call := range s.calls {
		if call.method != "GET" || call.url != want[i] {
			t.Errorf("request %d: %s %s, want GET %s", i, call.method, call.url, want[i])
		}
		auth := "Basic " + base64.StdEncoding.EncodeToString([]byte(heldKey+":"+testSecret))
		if call.header.Get("Authorization") != auth {
			t.Errorf("request %d: Authorization %q", i, call.header.Get("Authorization"))
		}
		if call.body != "" {
			t.Errorf("request %d sent a body %q", i, call.body)
		}
	}
}

// bearerStub is a sign-in's token source.
type bearerStub struct{}

func (bearerStub) Token(context.Context) (string, error) { return "tok-signin", nil }
func (bearerStub) Refresh(context.Context, string) (string, error) {
	return "", context.Canceled
}

// TestReceiveBearer: a sign-in sends its token, never basic authentication or a signature.
func TestReceiveBearer(t *testing.T) {
	t.Parallel()
	s := &script{t: t, answers: []answer{okBody(`{}`)}}
	c, _ := newTestClient(s)
	tc := c.Transport.(*transport.Client)
	tc.Creds.APIKey, tc.Creds.APISecret, tc.Creds.APIHost = "", "", "http://127.0.0.1:9"
	tc.Bearer = bearerStub{}
	c.APIKey, c.Secret = "", ""
	receive(t, c, Address{BatchID: "b"}, DefaultReceiveOptions())
	call := s.calls[0]
	if call.header.Get("Authorization") != "Bearer tok-signin" || strings.Contains(call.url, "signature") || strings.Contains(call.url, "api_key") {
		t.Errorf("sign-in request: %s, Authorization %q", call.url, call.header.Get("Authorization"))
	}
}

// TestReceiveEmpty: an empty read is {} with no messages member, or an empty or null list.
func TestReceiveEmpty(t *testing.T) {
	t.Parallel()
	rec := loadAnswer(t, "read-empty.json")
	if rec.body != "{}" || rec.status != 200 {
		t.Fatalf("recording read-empty.json: %d %q", rec.status, rec.body)
	}
	s := &script{t: t, answers: []answer{rec, okBody(`{"messages":[]}`), okBody(`{"messages":null}`)}}
	c, _ := newTestClient(s)
	for range 3 {
		msgs := receive(t, c, Address{BatchID: "b"}, DefaultReceiveOptions())
		if msgs == nil || len(msgs) != 0 {
			t.Errorf("empty read gave %#v, want an empty, non-nil list", msgs)
		}
	}
}

// TestReceiveNotJSON: an answer that is not a JSON object is API, never data.
func TestReceiveNotJSON(t *testing.T) {
	t.Parallel()
	for _, body := range []string{`<html>sign in</html>`, `[]`, `"text"`, `{"messages":{}}`} {
		s := &script{t: t, answers: []answer{okBody(body)}}
		c, _ := newTestClient(s)
		_, err := c.Receive(context.Background(), Address{BatchID: "b"}, DefaultReceiveOptions())
		_ = asCode(t, err, "API")
	}
}

// TestReceiveLimits: the address and every limit are checked before anything is sent.
func TestReceiveLimits(t *testing.T) {
	t.Parallel()
	good := DefaultReceiveOptions()
	cases := []struct {
		name string
		addr Address
		opts ReceiveOptions
		flag string
	}{
		{"neither", Address{}, good, "--batch-id"},
		{"both", Address{BatchID: "b", Channel: "c"}, good, "--channel"},
		{"bad batch id", Address{BatchID: "has space"}, good, "--batch-id"},
		{"long batch id", Address{BatchID: strings.Repeat("x", 129)}, good, "--batch-id"},
		{"blank channel", Address{Channel: "  "}, good, "--channel"},
		{"wait below", Address{BatchID: "b"}, ReceiveOptions{WaitSeconds: -1, MaxMessages: 10, Visibility: 30}, "--wait-seconds"},
		{"wait above", Address{BatchID: "b"}, ReceiveOptions{WaitSeconds: 61, MaxMessages: 10, Visibility: 30}, "--wait-seconds"},
		{"max below", Address{BatchID: "b"}, ReceiveOptions{WaitSeconds: 1, MaxMessages: 0, Visibility: 30}, "--max"},
		{"max above", Address{BatchID: "b"}, ReceiveOptions{WaitSeconds: 1, MaxMessages: 101, Visibility: 30}, "--max"},
		{"visibility below", Address{BatchID: "b"}, ReceiveOptions{WaitSeconds: 1, MaxMessages: 10, Visibility: 0}, "--visibility"},
		{"visibility above", Address{BatchID: "b"}, ReceiveOptions{WaitSeconds: 1, MaxMessages: 10, Visibility: 601}, "--visibility"},
	}
	for _, tc := range cases {
		s := &script{t: t}
		c, _ := newTestClient(s)
		_, err := c.Receive(context.Background(), tc.addr, tc.opts)
		e := usageError(t, err)
		if !strings.Contains(e.Message+e.Fix, tc.flag) {
			t.Errorf("%s: %q / %q does not name %s", tc.name, e.Message, e.Fix, tc.flag)
		}
		// Check gives the same answer, with no client at all.
		if ce := usageError(t, Check(tc.addr, tc.opts)); ce.Message != e.Message {
			t.Errorf("%s: Check says %q, Receive %q", tc.name, ce.Message, e.Message)
		}
		if len(s.calls) != 0 {
			t.Errorf("%s: %d requests sent", tc.name, len(s.calls))
		}
	}
	// The edges are accepted.
	s := &script{t: t, answers: []answer{okBody(`{}`), okBody(`{}`)}}
	c, _ := newTestClient(s)
	receive(t, c, Address{BatchID: strings.Repeat("x", 128)}, ReceiveOptions{WaitSeconds: 60, MaxMessages: 1, Visibility: 1})
	receive(t, c, Address{BatchID: "a"}, ReceiveOptions{WaitSeconds: 0, MaxMessages: 100, Visibility: 600})
	if err := Check(Address{Channel: "c"}, ReceiveOptions{WaitSeconds: 60, MaxMessages: 100, Visibility: 600}); err != nil {
		t.Errorf("Check refused the edges: %v", err)
	}
}

// TestReceiveEveryRecording: every recording file loads; every read of every row parses into
// messages whose notification is the decoded signed bytes exactly, with the envelope's fields.
func TestReceiveEveryRecording(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(recordingsDir)
	if err != nil {
		t.Fatal(err)
	}
	files := 0
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		files++
		var any json.RawMessage
		if err := json.Unmarshal(readRecording(t, name), &any); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if !strings.HasPrefix(name, "row-") {
			continue
		}
		r := loadRow(t, strings.TrimSuffix(strings.TrimPrefix(name, "row-"), ".json"))
		if len(r.Reads) == 0 || len(r.Response) == 0 || r.Operation == "" {
			t.Errorf("%s: incomplete recording", name)
		}
		for ri, read := range r.Reads {
			s := &script{t: t, answers: []answer{okBody(string(read))}}
			c, _ := newTestClient(s)
			c.NoVerify = true
			msgs := receive(t, c, Address{BatchID: "b"}, DefaultReceiveOptions())
			var doc struct {
				Messages []map[string]json.RawMessage `json:"messages"`
			}
			if err := json.Unmarshal(read, &doc); err != nil {
				t.Fatal(err)
			}
			if len(msgs) != len(doc.Messages) || len(msgs) == 0 {
				t.Fatalf("%s read %d: %d messages, recorded %d", name, ri, len(msgs), len(doc.Messages))
			}
			for i, m := range msgs {
				if !bytes.Equal(m.Notification, decodedSigned(t, read, i)) {
					t.Errorf("%s read %d message %d: notification is not the signed bytes", name, ri, i)
				}
				var env struct {
					Handle    string `json:"receipt_handle"`
					BatchID   string `json:"batch_id"`
					Timestamp string `json:"timestamp"`
					Payload   json.RawMessage
				}
				_ = json.Unmarshal(mustMarshal(t, doc.Messages[i]), &env)
				if m.Handle != env.Handle || m.BatchID != env.BatchID || m.Timestamp != env.Timestamp || m.Channel != "" {
					t.Errorf("%s: message %+v, envelope %+v", name, m, env)
				}
				if m.SigningKey != signingKey {
					t.Errorf("%s: signing key %q", name, m.SigningKey)
				}
				if m.Verification != NotChecked || m.Verified() {
					t.Errorf("%s: verification %q with --no-verify", name, m.Verification)
				}
			}
		}
	}
	if files != 14 {
		t.Errorf("%d recordings found, want the 14 of the README", files)
	}
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestReceiveKeepsBytes: the notification is the signed bytes as sent, spacing, key order,
// escapes and unknown fields included, never a re-encoding of payload; unknown envelope
// members are kept; padded base64url is read too.
func TestReceiveKeepsBytes(t *testing.T) {
	t.Parallel()
	signed := "{ \"zeta\":1,  \"notification_type\" : \"eager\",\"note\":\"caf\\u00e9 <b>\",\"unknown_field\":{\"x\":[1,2]} }"
	enc := base64.URLEncoding.EncodeToString([]byte(signed)) // padded
	body := `{"messages":[{"receipt_handle":"h1","batch_id":"b","timestamp":"1796299070","signature":"x",` +
		`"signed_payload":"` + enc + `","payload":{"notification_type":"eager","zeta":1},"future_member":[true]}],"next":"later"}`
	s := &script{t: t, answers: []answer{okBody(body)}}
	c, _ := newTestClient(s)
	c.NoVerify = true
	msgs := receive(t, c, Address{BatchID: "b"}, DefaultReceiveOptions())
	if len(msgs) != 1 {
		t.Fatalf("%d messages", len(msgs))
	}
	m := msgs[0]
	if string(m.Notification) != signed {
		t.Errorf("notification %s\nwant %s", m.Notification, signed)
	}
	if m.SignedPayload != enc {
		t.Errorf("signed payload %q", m.SignedPayload)
	}
	if !strings.Contains(string(m.Envelope), `"future_member":[true]`) {
		t.Errorf("envelope lost an unknown member: %s", m.Envelope)
	}
	if m.Type() != "eager" {
		t.Errorf("type %q", m.Type())
	}
}

// TestMessageType: notification_type; "error" for an error with no type (row h); else empty.
func TestMessageType(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ notification, want string }{
		{`{"notification_type":"upload"}`, "upload"},
		{`{"error":{"status":404}}`, "error"},
		{`{"notification_type":"upload","error":{"status":404}}`, "upload"},
		{`{"public_id":"x"}`, ""},
		{`[]`, ""},
	} {
		if got := (Message{Notification: json.RawMessage(c.notification)}).Type(); got != c.want {
			t.Errorf("Type(%s) = %q, want %q", c.notification, got, c.want)
		}
	}
	h := loadRow(t, "h")
	s := &script{t: t, answers: []answer{okBody(string(h.Reads[0]))}}
	c, _ := newTestClient(s)
	if msgs := receive(t, c, Address{BatchID: "b"}, DefaultReceiveOptions()); msgs[0].Type() != "error" {
		t.Errorf("row h type %q", msgs[0].Type())
	}
}

// TestMessageKey: the de-duplication key is the SHA-256 of the signed bytes: the same for a
// redelivery with a new handle, different for other bytes.
func TestMessageKey(t *testing.T) {
	t.Parallel()
	a := Message{Handle: "h1", Notification: json.RawMessage(`{"a":1}`)}
	b := Message{Handle: "h2", Notification: json.RawMessage(`{"a":1}`)}
	c := Message{Handle: "h1", Notification: json.RawMessage(`{"a": 1}`)}
	if a.Key() != b.Key() || a.Key() == c.Key() {
		t.Errorf("keys %s %s %s", a.Key(), b.Key(), c.Key())
	}
	if a.Key() != "015abd7f5cc57a2dd94b7590f04ad8084273905ee33ec5cebeae62276a97f862" {
		t.Errorf("key %s is not the SHA-256 of the bytes", a.Key())
	}
}

// TestReceiveVerification: each state of the signature check, on recorded messages re-signed
// with the test secret (the recordings say signingKey signed them).
func TestReceiveVerification(t *testing.T) {
	t.Parallel()
	read := loadRow(t, "c").Reads[0]
	cases := []struct {
		name     string
		body     string
		key      string
		secret   string
		noVerify bool
		want     Verification
	}{
		{"sha1 with the signing key", resign(t, read, testSecret, sign.SHA1), signingKey, testSecret, false, Verified},
		{"sha256 with the signing key", resign(t, read, testSecret, sign.SHA256), signingKey, testSecret, false, Verified},
		{"signed with another secret", resign(t, read, "another-secret", sign.SHA1), signingKey, testSecret, false, Failed},
		{"recorded placeholder signature", string(read), signingKey, testSecret, false, Failed},
		{"another key signed", resign(t, read, testSecret, sign.SHA1), heldKey, testSecret, false, OtherKey},
		{"no secret", resign(t, read, testSecret, sign.SHA1), signingKey, "", false, NoSecret},
		{"--no-verify", resign(t, read, "another-secret", sign.SHA1), signingKey, testSecret, true, NotChecked},
	}
	for _, tc := range cases {
		s := &script{t: t, answers: []answer{okBody(tc.body)}}
		c, _ := newTestClient(s)
		c.APIKey, c.Secret, c.NoVerify = tc.key, tc.secret, tc.noVerify
		m := receive(t, c, Address{BatchID: "b"}, DefaultReceiveOptions())[0]
		if m.Verification != tc.want || m.Verified() != (tc.want == Verified) {
			t.Errorf("%s: %q (verified %v), want %q", tc.name, m.Verification, m.Verified(), tc.want)
		}
	}
}

// TestReceiveVerificationNoKeyNamed: a message that names no signing key is checked with the
// secret held, so a bad signature fails.
func TestReceiveVerificationNoKeyNamed(t *testing.T) {
	t.Parallel()
	signed := []byte(`{"notification_type":"upload","public_id":"x"}`)
	sig := sign.NotificationSignature(signed, "1796299070", testSecret, sign.SHA1)
	mk := func(sig string) string {
		return `{"messages":[{"receipt_handle":"h","batch_id":"b","timestamp":"1796299070","signature":"` + sig +
			`","signed_payload":"` + base64.RawURLEncoding.EncodeToString(signed) + `"}]}`
	}
	for sigText, want := range map[string]Verification{sig: Verified, strings.Repeat("ab", 20): Failed} {
		s := &script{t: t, answers: []answer{okBody(mk(sigText))}}
		c, _ := newTestClient(s)
		if m := receive(t, c, Address{BatchID: "b"}, DefaultReceiveOptions())[0]; m.Verification != want {
			t.Errorf("signature %s: %q, want %q", sigText, m.Verification, want)
		}
	}
}

// TestReceiveSignatureV2: a signature_v2 is checked too.
func TestReceiveSignatureV2(t *testing.T) {
	t.Parallel()
	signed := []byte(`{"notification_type":"upload","signature_key":"` + heldKey + `"}`)
	v2 := sign.NotificationSignature(signed, "1796299070", testSecret, sign.SHA256)
	body := `{"messages":[{"receipt_handle":"h","batch_id":"b","timestamp":"1796299070","signature":"` + strings.Repeat("0", 40) +
		`","signature_v2":"` + v2 + `","signed_payload":"` + base64.RawURLEncoding.EncodeToString(signed) + `"}]}`
	s := &script{t: t, answers: []answer{okBody(body)}}
	c, _ := newTestClient(s)
	if m := receive(t, c, Address{BatchID: "b"}, DefaultReceiveOptions())[0]; m.Verification != Verified {
		t.Errorf("verification %q", m.Verification)
	}
}

// TestReceiveUndecodable: a signed_payload that is not base64url of JSON cannot be checked: it
// fails the check, and the notification falls back to the payload member as sent.
func TestReceiveUndecodable(t *testing.T) {
	t.Parallel()
	for _, sp := range []string{"%%%not base64%%%", base64.RawURLEncoding.EncodeToString([]byte("not json"))} {
		body := `{"messages":[{"receipt_handle":"h","batch_id":"b","timestamp":"1","signature":"x","signed_payload":"` + sp +
			`","payload":{"notification_type":"upload"}}]}`
		s := &script{t: t, answers: []answer{okBody(body)}}
		c, _ := newTestClient(s)
		m := receive(t, c, Address{BatchID: "b"}, DefaultReceiveOptions())[0]
		if m.Verification != Failed || string(m.Notification) != `{"notification_type":"upload"}` {
			t.Errorf("%q: verification %q, notification %s", sp, m.Verification, m.Notification)
		}
	}
}

// TestReceiveTimeout: one read's own limit is its wait plus 15 seconds, unless the caller
// gives one.
func TestReceiveTimeout(t *testing.T) {
	t.Parallel()
	if got := DefaultReceiveOptions().requestTimeout(); got != 35*time.Second {
		t.Errorf("default %v", got)
	}
	if got := (ReceiveOptions{WaitSeconds: 3, Timeout: 2 * time.Second}).requestTimeout(); got != 2*time.Second {
		t.Errorf("given %v", got)
	}
}
