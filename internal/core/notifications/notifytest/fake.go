// Package notifytest is a stand-in for Cloudinary's Notifications API, for tests: an
// http-level transport.Doer that files notifications under batch IDs and channels, delivers
// them by long polling on an injected clock, hides each delivery for its visibility time and
// gives a new handle on each redelivery, acknowledges handles as the service does, and answers with
// scripted faults: rate limits, unavailability, dropped connections and the 401 and 403 envelopes.
// It signs each message with a made-up secret.
//
// It never sleeps: a read that would wait moves the clock instead.
package notifytest

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/sign"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Made-up credentials and names the stand-in works with.
const (
	// Cloud is the cloud name it serves.
	Cloud = "demo"
	// Host is the API host its clients send to.
	Host = "https://api.example.test"
	// HeldKey is the API key a test's configuration holds; Secret is its secret, which signs
	// the messages.
	HeldKey = "123456789012345"
	Secret  = "made-up-secret-for-the-stand-in"
	// OtherKey is another API key of the product environment, whose secret the test does not
	// hold.
	OtherKey = "987654321098765"
)

// Start is the stand-in clock's usual start.
var Start = time.Unix(1796299000, 0).UTC()

// Clock is a test clock: Now does not move unless Advance or Sleep moves it.
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

// NewClock returns a clock at t.
func NewClock(t time.Time) *Clock { return &Clock{now: t} }

// Now returns the clock's time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance moves the clock on by d.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// set moves the clock to t when t is later.
func (c *Clock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if t.After(c.now) {
		c.now = t
	}
}

// Sleep moves the clock on by d, at once, unless ctx is done.
func (c *Clock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.Advance(d)
	return nil
}

// Notification returns a notification's JSON text: its notification_type (left out when
// typ is empty), the members in extra (a JSON object's members, without braces, may be empty),
// and the signing key's signature_key (left out when empty).
func Notification(typ, signingKey, extra string) []byte {
	var parts []string
	if typ != "" {
		parts = append(parts, `"notification_type":`+quote(typ))
	}
	if extra != "" {
		parts = append(parts, extra)
	}
	if signingKey != "" {
		parts = append(parts, `"signature_key":`+quote(signingKey))
	}
	return []byte("{" + strings.Join(parts, ",") + "}")
}

func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// Option changes how one published message is signed.
type Option func(*entry)

// BadSignature signs the message with a secret that is not Secret.
func BadSignature() Option {
	return func(e *entry) { e.secret = "not-the-secret" }
}

// SHA256 signs the message with SHA-256 instead of SHA-1.
func SHA256() Option {
	return func(e *entry) { e.alg = sign.SHA256 }
}

// entry is one notification filed with the stand-in.
type entry struct {
	batchID, channel string
	signed           []byte
	timestamp        string
	secret           string
	alg              sign.Algorithm
	at               time.Time // available from
	hiddenUntil      time.Time
	handles          []string // every handle given, latest last
	acked            bool
}

func (e *entry) visible(now time.Time) bool {
	return !e.acked && !now.Before(e.at) && !now.Before(e.hiddenUntil)
}

// visibleFrom is when e can next be read: the later of its arrival and its hiding.
func (e *entry) visibleFrom() time.Time {
	if e.hiddenUntil.After(e.at) {
		return e.hiddenUntil
	}
	return e.at
}

// Fault is a scripted answer to one request: a status with headers and a body, or, with Err,
// a dropped connection.
type Fault struct {
	Status int
	Header map[string]string
	Body   string
	Err    error
}

// RateLimited is a 429 asking for a wait of seconds.
func RateLimited(seconds int) Fault {
	return Fault{Status: 429, Header: map[string]string{"Retry-After": strconv.Itoa(seconds)},
		Body: errorEnvelope("rate_limit", "NT_00201", "rate limit exceeded", "")}
}

// Unavailable is a 503.
func Unavailable() Fault {
	return Fault{Status: 503, Body: errorEnvelope("server_error", "NT_00301", "service unavailable", "")}
}

// Dropped is a connection dropped before an answer.
func Dropped() Fault { return Fault{Err: errors.New("connection reset by peer")} }

// Unauthorized is the 401 envelope with reason.
func Unauthorized(reason string) Fault {
	return Fault{Status: 401, Header: map[string]string{"X-Cld-Error": reason},
		Body: errorEnvelope("auth_error", "NT_00101", "authentication failed", reason)}
}

// Forbidden is the 403 envelope with reason.
func Forbidden(reason string) Fault {
	return Fault{Status: 403, Body: errorEnvelope("auth_error", "NT_00103", "access denied", reason)}
}

func errorEnvelope(category, code, message, reason string) string {
	details := `{}`
	if reason != "" {
		details = `{"reason":` + quote(reason) + `}`
	}
	return `{"error":{"category":` + quote(category) + `,"code":` + quote(code) + `,"message":` + quote(message) +
		`,"details":` + details + `,"request_id":"0000000000000000000000000000000a"}}`
}

// Call is one request the stand-in received, and what it answered.
type Call struct {
	Method, Path string
	Query        url.Values
	Body         string
	At           time.Time
	// Status and Answer are the answer; Status 0 is a dropped connection.
	Status int
	Answer string
}

// Fake is the stand-in service. Its methods are safe for concurrent use.
type Fake struct {
	// Clock is the time it serves by.
	Clock *Clock
	// OnCall, when set, is called with each request, numbered from 1, after it is answered
	// and before the answer is returned.
	OnCall func(n int, call Call)

	mu             sync.Mutex
	entries        []*entry
	seq            int
	faults         []Fault
	calls          []Call
	ackUnavailable int
}

// New returns a stand-in serving cloud Cloud by clock.
func New(clock *Clock) *Fake { return &Fake{Clock: clock} }

// Client returns a notifications client sending to f through a real transport.Client, with
// HeldKey (or apiKey) and Secret, f's clock for time and pauses.
func (f *Fake) Client(apiKey string) *notifications.Client {
	tc := &transport.Client{
		Creds:     config.Credentials{CloudName: Cloud, APIKey: apiKey, APISecret: Secret, APIHost: Host},
		HTTP:      f,
		UserAgent: "notifytest",
		MaxWait:   transport.DefaultMaxWait,
		Sleep:     f.Clock.Sleep,
		Now:       f.Clock.Now,
	}
	return &notifications.Client{Transport: tc, Cloud: Cloud, APIKey: apiKey, Secret: Secret, Sleep: f.Clock.Sleep}
}

// Publish files notification under batchID, readable now.
func (f *Fake) Publish(batchID string, notification []byte, opts ...Option) {
	f.add(&entry{batchID: batchID}, f.Clock.Now(), notification, opts)
}

// PublishAt files notification under batchID, readable from at.
func (f *Fake) PublishAt(at time.Time, batchID string, notification []byte, opts ...Option) {
	f.add(&entry{batchID: batchID}, at, notification, opts)
}

// PublishChannel files notification in channel, readable now.
func (f *Fake) PublishChannel(channel string, notification []byte, opts ...Option) {
	f.add(&entry{channel: channel}, f.Clock.Now(), notification, opts)
}

func (f *Fake) add(e *entry, at time.Time, notification []byte, opts []Option) {
	e.signed = bytes.Clone(notification)
	e.at = at
	e.timestamp = strconv.FormatInt(at.Unix(), 10)
	e.secret, e.alg = Secret, sign.SHA1
	for _, o := range opts {
		o(e)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.entries = append(f.entries, e)
}

// Fail queues faults: each answers the next request in turn.
func (f *Fake) Fail(faults ...Fault) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.faults = append(f.faults, faults...)
}

// AckUnavailable makes the next n handle statuses of acknowledgements unavailable.
func (f *Fake) AckUnavailable(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ackUnavailable += n
}

// Pending is how many notifications have not been acknowledged.
func (f *Fake) Pending() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, e := range f.entries {
		if !e.acked {
			n++
		}
	}
	return n
}

// Acked returns the signed bytes of each acknowledged notification, in the order filed.
func (f *Fake) Acked() [][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out [][]byte
	for _, e := range f.entries {
		if e.acked {
			out = append(out, bytes.Clone(e.signed))
		}
	}
	return out
}

// Calls returns the requests received so far.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Call(nil), f.calls...)
}

// Do answers one HTTP request.
func (f *Fake) Do(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	status, header, answer, err := f.serve(r.Method, r.URL, r.Header.Get("Authorization"), string(body))
	if err != nil {
		return nil, err
	}
	h := http.Header{"Content-Type": {"application/json; charset=UTF-8"}}
	for k, v := range header {
		h.Set(k, v)
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(answer))}, nil
}

// Serve answers a request given as text, for tests of the stand-in itself.
func (f *Fake) Serve(method, target, authorization, body string) (int, string) {
	u, err := url.Parse(target)
	if err != nil {
		return 0, err.Error()
	}
	status, _, answer, err := f.serve(method, u, authorization, body)
	if err != nil {
		return 0, err.Error()
	}
	return status, answer
}

func (f *Fake) serve(method string, u *url.URL, authorization, body string) (int, map[string]string, string, error) {
	f.mu.Lock()
	call := Call{Method: method, Path: u.Path, Query: u.Query(), Body: body, At: f.Clock.Now()}
	var status int
	var header map[string]string
	var answer string
	var err error
	if len(f.faults) > 0 {
		ft := f.faults[0]
		f.faults = f.faults[1:]
		status, header, answer, err = ft.Status, ft.Header, ft.Body, ft.Err
	} else {
		status, answer = f.answer(method, u, authorization, body)
	}
	call.Status, call.Answer = status, answer
	if err != nil {
		call.Status = 0
	}
	f.calls = append(f.calls, call)
	n, hook := len(f.calls), f.OnCall
	f.mu.Unlock()
	if hook != nil {
		hook(n, call)
	}
	return status, header, answer, err
}

// answer serves a request that has no fault; f.mu is held.
func (f *Fake) answer(method string, u *url.URL, authorization, body string) (int, string) {
	if authorization == "" {
		return 401, errorEnvelope("auth_error", "NT_00101", "authentication failed", "Invalid api_key")
	}
	base := "/v2/notifications/" + Cloud + "/messages"
	switch {
	case method == http.MethodGet && u.Path == base:
		return f.read(u.Query())
	case method == http.MethodPost && u.Path == base+"/ack":
		return f.ack(body)
	}
	return 404, errorEnvelope("user_error", "NT_00006", "not found", "")
}

// read answers a read; f.mu is held. A read with nothing to give waits on the clock: until the
// first notification becomes visible within its wait, else for the whole wait.
func (f *Fake) read(q url.Values) (int, string) {
	batch, channel := q.Get("batch_id"), q.Get("channel")
	if (batch == "") == (channel == "") || (batch != "" && !notifications.ValidBatchID(batch)) {
		return 400, `{"error":{"category":"user_error","code":"NT_00001","message":"exactly one of channel or batch_id must be supplied",` +
			`"details":{"parameters":["channel","batch_id"]},"request_id":"0000000000000000000000000000000b"}}`
	}
	wait, werr := strconv.Atoi(q.Get("wait_seconds"))
	max, merr := strconv.Atoi(q.Get("max_messages"))
	vt, verr := strconv.Atoi(q.Get("visibility_timeout"))
	switch {
	case verr != nil || vt < 1 || vt > notifications.MaxVisibility:
		return 400, `"visibility_timeout: provided parameter is not respecting minimum value constraint"`
	case werr != nil || wait < 0 || wait > notifications.MaxWaitSeconds:
		return 400, `"wait_seconds: provided parameter is not respecting its constraints"`
	case merr != nil || max < 1 || max > notifications.MaxMessages:
		return 400, `"max_messages: provided parameter is not respecting its constraints"`
	}
	mine := func(e *entry) bool {
		return (batch != "" && e.batchID == batch) || (channel != "" && e.channel == channel)
	}
	now := f.Clock.Now()
	visible := f.visibleNow(now, mine)
	if len(visible) == 0 && wait > 0 {
		until := now.Add(time.Duration(wait) * time.Second)
		next := until
		for _, e := range f.entries {
			if mine(e) && !e.acked && e.visibleFrom().Before(next) {
				next = e.visibleFrom()
			}
		}
		f.Clock.set(next)
		now = f.Clock.Now()
		visible = f.visibleNow(now, mine)
	}
	if len(visible) == 0 {
		return 200, `{}`
	}
	if len(visible) > max {
		visible = visible[:max]
	}
	var msgs []string
	for _, e := range visible {
		f.seq++
		h := fmt.Sprintf("h-%d", f.seq)
		e.handles = append(e.handles, h)
		e.hiddenUntil = now.Add(time.Duration(vt) * time.Second)
		addr := `"batch_id":` + quote(e.batchID)
		if e.channel != "" {
			addr = `"channel":` + quote(e.channel)
		}
		msgs = append(msgs, `{"receipt_handle":`+quote(h)+`,`+addr+`,"timestamp":`+quote(e.timestamp)+
			`,"signature":`+quote(sign.NotificationSignature(e.signed, e.timestamp, e.secret, e.alg))+
			`,"signed_payload":`+quote(base64.RawURLEncoding.EncodeToString(e.signed))+`,"payload":`+string(e.signed)+`}`)
	}
	return 200, `{"messages":[` + strings.Join(msgs, ",") + `]}`
}

func (f *Fake) visibleNow(now time.Time, mine func(*entry) bool) []*entry {
	var out []*entry
	for _, e := range f.entries {
		if mine(e) && e.visible(now) {
			out = append(out, e)
		}
	}
	return out
}

// ack answers an acknowledgement; f.mu is held. A handle is acked when it is the latest
// handle of a message not acknowledged whose visibility has not run out; any other handle of
// the stand-in is expired, and text that is not one is malformed.
func (f *Fake) ack(body string) (int, string) {
	var req struct {
		Handles []string `json:"receipt_handles"`
	}
	if json.Unmarshal([]byte(body), &req) != nil {
		return 400, errorEnvelope("user_error", "NT_00004", "invalid receipt handles", "")
	}
	if len(req.Handles) > notifications.AckGroup {
		return 400, errorEnvelope("user_error", "NT_00003", "too many receipt handles", "")
	}
	now := f.Clock.Now()
	var results []string
	for _, h := range req.Handles {
		status := "malformed"
		switch {
		case f.ackUnavailable > 0 && strings.HasPrefix(h, "h-"):
			f.ackUnavailable--
			status = "unavailable"
		case strings.HasPrefix(h, "h-"):
			status = "expired"
			for _, e := range f.entries {
				if len(e.handles) > 0 && e.handles[len(e.handles)-1] == h && !e.acked && now.Before(e.hiddenUntil) {
					e.acked = true
					status = "acked"
				}
			}
		}
		results = append(results, `{"receipt_handle":`+quote(h)+`,"status":`+quote(status)+`}`)
	}
	return 200, `{"results":[` + strings.Join(results, ",") + `]}`
}
