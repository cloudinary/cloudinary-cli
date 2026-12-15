package notifications

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/sign"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Made-up credentials. heldKey is the key the recordings name as the caller; signingKey is the
// key the recordings say signed every message.
const (
	testHost   = "https://api.example.test"
	testCloud  = "demo"
	heldKey    = "123456789012345"
	signingKey = "987654321098765"
	testSecret = "made-up-secret-for-notification-tests"
)

// recordingsDir is testdata/recordings/notifications from this package.
var recordingsDir = filepath.Join("..", "..", "..", "testdata", "recordings", "notifications")

// asCode returns err as a *clierr.Error with code, failing the test otherwise; the error must
// have a fix and must not hold the secret.
func asCode(t *testing.T, err error, code clierr.Code) *clierr.Error {
	t.Helper()
	var e *clierr.Error
	if !errors.As(err, &e) {
		t.Fatalf("error = %v (%T), want %s", err, err, code)
	}
	if e.Code != code {
		t.Fatalf("code = %s (%q), want %s", e.Code, e.Message, code)
	}
	if e.Fix == "" {
		t.Errorf("%s %q has no fix", code, e.Message)
	}
	if strings.Contains(e.Message+e.Fix+e.APIMessage, testSecret) {
		t.Errorf("error holds the secret: %+v", e)
	}
	return e
}

func usageError(t *testing.T, err error) *clierr.Error {
	t.Helper()
	return asCode(t, err, clierr.Usage)
}

// sent is one request the scripted doer received.
type sent struct {
	method, url string
	header      http.Header
	body        string
}

// answer is one scripted answer: a response, or a transport error.
type answer struct {
	status int
	header map[string]string
	body   string
	err    error
}

// script answers requests with its answers in turn and records them; a request beyond them
// fails the test.
type script struct {
	t       *testing.T
	mu      sync.Mutex
	answers []answer
	calls   []sent
}

func (s *script) Do(r *http.Request) (*http.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	s.calls = append(s.calls, sent{r.Method, r.URL.String(), r.Header.Clone(), string(body)})
	if len(s.calls) > len(s.answers) {
		s.t.Errorf("unexpected request %d: %s %s", len(s.calls), r.Method, r.URL)
		return nil, errors.New("unexpected request")
	}
	a := s.answers[len(s.calls)-1]
	if a.err != nil {
		return nil, a.err
	}
	h := http.Header{}
	for k, v := range a.header {
		h.Set(k, v)
	}
	return &http.Response{StatusCode: a.status, Header: h, Body: io.NopCloser(strings.NewReader(a.body))}, nil
}

func okBody(body string) answer { return answer{status: 200, body: body} }

// sleeps records the pauses asked for, without sleeping.
type sleeps struct {
	mu    sync.Mutex
	waits []time.Duration
}

func (s *sleeps) sleep(_ context.Context, d time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.waits = append(s.waits, d)
	return nil
}

// newTestClient returns a notifications client over a transport client that sends to s, with
// the held key and secret, and the pauses it asked for.
func newTestClient(s *script) (*Client, *sleeps) {
	sl := &sleeps{}
	tc := &transport.Client{
		Creds:     config.Credentials{CloudName: testCloud, APIKey: heldKey, APISecret: testSecret, APIHost: testHost},
		HTTP:      s,
		UserAgent: "test",
		MaxWait:   transport.DefaultMaxWait,
		Sleep:     sl.sleep,
		Now:       func() time.Time { return time.Unix(1796299000, 0) },
	}
	return &Client{Transport: tc, Cloud: testCloud, APIKey: heldKey, Secret: testSecret, Sleep: sl.sleep}, sl
}

// row is one recording of testdata/recordings/notifications.
type row struct {
	Row       string            `json:"row"`
	Operation string            `json:"operation"`
	Response  json.RawMessage   `json:"response"`
	Reads     []json.RawMessage `json:"reads"`
	Request   struct {
		Path   string         `json:"path"`
		Params map[string]any `json:"params"`
	} `json:"request"`
}

func readRecording(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(recordingsDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func loadRow(t *testing.T, name string) row {
	t.Helper()
	var r row
	if err := json.Unmarshal(readRecording(t, "row-"+name+".json"), &r); err != nil {
		t.Fatalf("row %s: %v", name, err)
	}
	return r
}

// answerFile is a recorded answer: status, headers and body.
type answerFile struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    json.RawMessage   `json:"body"`
}

func loadAnswer(t *testing.T, name string) answer {
	t.Helper()
	var a answerFile
	if err := json.Unmarshal(readRecording(t, name), &a); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return answer{status: a.Status, header: a.Headers, body: string(a.Body)}
}

// resign returns a read body with every message's signature made with secret and alg over its
// signed bytes (the recordings carry no real signature; see their README).
func resign(t *testing.T, body json.RawMessage, secret string, alg sign.Algorithm) string {
	t.Helper()
	var doc map[string][]map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	for _, m := range doc["messages"] {
		sp, _ := m["signed_payload"].(string)
		signed, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(sp, "="))
		if err != nil {
			t.Fatal(err)
		}
		ts, _ := m["timestamp"].(string)
		m["signature"] = sign.NotificationSignature(signed, ts, secret, alg)
	}
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// decodedSigned returns the decoded signed_payload of the i-th message of a read body.
func decodedSigned(t *testing.T, body json.RawMessage, i int) []byte {
	t.Helper()
	var doc struct {
		Messages []struct {
			SignedPayload string `json:"signed_payload"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		t.Fatal(err)
	}
	b, err := base64.RawURLEncoding.DecodeString(doc.Messages[i].SignedPayload)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
