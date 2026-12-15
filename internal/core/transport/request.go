package transport

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/sign"
)

// Encoding is how a request's body is sent.
type Encoding int

const (
	// EncodingNone sends no body.
	EncodingNone Encoding = iota
	// EncodingJSON sends JSONBody, or an object built from Body in order.
	EncodingJSON
	// EncodingForm sends Body as application/x-www-form-urlencoded.
	EncodingForm
	// EncodingMultipart sends Body as multipart/form-data fields, then File.
	EncodingMultipart
)

// AuthMode is how a request is authenticated.
type AuthMode int

const (
	// AuthBasic sends the key pair as HTTP basic authentication (the Admin API).
	AuthBasic AuthMode = iota
	// AuthSigned adds timestamp, signature and api_key to the body (the Upload API).
	AuthSigned
	// AuthNone sends no credentials.
	AuthNone
)

// Pair is one parameter. Value is a string, a bool, an integer or float, a []string, a
// json.Number or a json.RawMessage. A nil Value is left out of query, form and multipart
// encodings and is null in JSON.
type Pair struct {
	Key   string
	Value any
	// Secret marks a value that must not be shown: a dry run describes it as ****, and Do
	// passes its text to Client.DeclareSecret. It is sent unchanged.
	Secret bool
}

// FilePart is the file sent last in a multipart body, streamed from Reader. Size is its length
// in bytes, or -1 when unknown (the body is then sent without a Content-Length). A Reader that
// is also an io.Seeker can be sent again after a rate-limit wait or a transport failure.
type FilePart struct {
	Name   string
	Reader io.Reader
	Size   int64
}

// Request is one API call. Path is already filled in, each path value escaped (PathEscape).
type Request struct {
	Method string
	Path   string
	// Query is sent in order; a list as repeated name[] entries; booleans as true or false.
	Query []Pair
	// Body is the ordered body parameters; a list is sent as repeated name[] entries in form
	// and multipart bodies.
	Body []Pair
	// File is the file part of a multipart body.
	File *FilePart
	// JSONBody, when set, is sent unchanged as the JSON body instead of Body.
	JSONBody []byte
	// Encoding is how the body is sent.
	Encoding Encoding
	// Auth is how the call is authenticated.
	Auth AuthMode
	// NotSigned names body parameters a signed request sends but leaves out of the signature
	// (the Python SDK's non_signable: notification_url and batch_id on the tags, context and
	// metadata endpoints).
	NotSigned []string
	// Headers are extra headers, such as part ranges.
	Headers []Pair
	// Write is true when the call changes data: a dry run answers it without sending.
	Write bool
	// Idempotent is true when sending again after a transport failure is safe. A write is never
	// sent again after a transport failure.
	Idempotent bool
	// Once sends the request at most once: a rate-limit answer is RATE_LIMITED at once, never
	// waited out and sent again, whatever MaxWait allows. For a request each success of which
	// creates something (a claimable cloud).
	Once bool
	// Timeout limits this request; 0 uses Client.DefaultTimeout, and a negative value means no
	// limit.
	Timeout time.Duration
	// OnRefusal, when set, is called once with the status, headers and body (copies) of the
	// final non-2xx answer, before Do maps it to its error. It is not called for a 2xx, for an
	// answer that Do waits out or sends again after (a rate limit waited out, a sign-in's 401
	// refreshed), or when no answer came. For a caller that needs more of a refusal than the
	// error keeps, such as the notification service's error code and reason. Do's error is the
	// same with or without it.
	OnRefusal func(status int, header http.Header, body []byte)
	// OnSend, when set, is called just before each attempt is sent, once the client's Deadline
	// has been checked on the same reading of the clock: it is called only for an attempt that
	// is made. For a caller that reports a resend, such as a part sent again.
	OnSend func()
}

// Response is the server's answer, or a dry run's description of the request.
type Response struct {
	Status int
	Header http.Header
	// Body is the response bytes, unchanged.
	Body []byte
	// DryRun is true when nothing was sent; Body then describes the request (compact JSON).
	DryRun bool
}

// PathEscape escapes one path value for use in Request.Path. With keepSlashes, each "/"
// separated piece is escaped and the slashes are kept (a public ID in a folder); otherwise a
// "/" is escaped too.
func PathEscape(segment string, keepSlashes bool) string {
	if !keepSlashes {
		return url.PathEscape(segment)
	}
	parts := strings.Split(segment, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// PathSegment is PathEscape for a value from the command line or the configuration, checked
// first (CheckPathValue). Every path builder of the task and bulk commands goes through it
// (assets.Path), as the old grammar's do through their own check.
func PathSegment(value string, keepSlashes bool) (string, error) {
	return PathSegmentFor("A value", value, keepSlashes)
}

// PathSegmentFor is PathSegment naming the value in its error: what is the flag or what the
// value is ("--type", "The cloud name", "The public ID").
func PathSegmentFor(what, value string, keepSlashes bool) (string, error) {
	if err := CheckPathValueFor(what, value); err != nil {
		return "", err
	}
	return PathEscape(value, keepSlashes), nil
}

// CheckPathValue is PathSegment's check alone, naming nothing.
func CheckPathValue(value string) error { return CheckPathValueFor("A value", value) }

// CheckPathValueFor refuses, as USAGE naming what, a value that would be an empty part of an
// address, or that has a "." or ".." part (split on "/", so "a/../b" counts even where the "/"
// is escaped). A part that only decodes to "." or ".." ("%2E", "%2e%2e") is refused too: the
// value is sent escaped (%252E), but a server that decodes twice would read it as a step out
// of the endpoint. The value itself is not repeated, only the part.
func CheckPathValueFor(what, value string) error {
	refuse := func(msg string) error {
		e := clierr.New(clierr.Usage, msg)
		e.Fix = DotSegmentFix
		return e
	}
	if value == "" {
		return refuse(what + " is empty, and would be an empty part of the address.")
	}
	for _, piece := range strings.Split(value, "/") {
		if piece == "." || piece == ".." {
			return refuse(fmt.Sprintf("%s would put %q in the address.", what, piece))
		}
	}
	if decoded, err := url.PathUnescape(value); err == nil {
		for _, piece := range strings.Split(decoded, "/") {
			if piece == "." || piece == ".." {
				return refuse(fmt.Sprintf("%s has a part that decodes to %q, which is refused in an address.", what, piece))
			}
		}
	}
	return nil
}

// DotSegmentFix is the fix of a value refused for a "." or ".." part, here and in the old
// grammar.
const DotSegmentFix = "Remove the . or .. part of the value (also when percent-encoded), or give one; nothing was sent."

// Parameters left out of the signature (the Python SDK adds them afterwards, or they are part of
// the address).
var notSigned = map[string]bool{
	"file": true, "api_key": true, "resource_type": true, "cloud_name": true, "signature": true,
}

// field is one key and value as sent in a query, form or multipart body. A list keeps its
// values together so a dry run can show them as one array.
type field struct {
	key    string // as sent, with [] for a list
	name   string // as given
	values []string
	list   bool
	secret bool // shown as **** in a dry run
}

// prepared is a request ready to send, built once and sent one or more times.
type prepared struct {
	method      string
	url         string
	urlDesc     string // url with secret query values as ****, for a dry run; "" when none
	header      http.Header
	contentType string // for the dry run: without the multipart boundary
	query       []field
	form        []field // form and multipart fields, in order
	jsonBody    []byte
	jsonDesc    []byte // jsonBody with secret values as ****, for a dry run; nil when none
	secretHdr   map[string]bool
	file        *FilePart
	fileStart   int64 // the file reader's offset before the first send, when it can seek
	rewindable  bool
	boundary    string
	fileRead    *trackedReader // the file part as read by the latest send
	bearer      bool           // authenticated with the client's Bearer token, set by Do per send
}

// prepare builds what Do sends: URL with query, headers, signed parameters and body.
func (c *Client) prepare(req Request) (*prepared, error) {
	p := &prepared{method: strings.ToUpper(req.Method), header: http.Header{}, rewindable: true}
	if p.method == "" {
		p.method = http.MethodGet
	}
	host := strings.TrimRight(c.Creds.APIHost, "/")
	if host == "" {
		host = config.DefaultAPIHost
	}
	path := req.Path
	if path != "" && !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	p.url = host + path

	var err error
	if p.query, err = fields(req.Query, false); err != nil {
		return nil, err
	}
	if q := encodeFields(p.query); q != "" {
		sep := "?"
		if strings.Contains(p.url, "?") {
			sep = "&"
		}
		if hasSecret(req.Query) {
			shown := encodeFields(maskFields(p.query))
			p.urlDesc = p.url + sep + strings.ReplaceAll(shown, url.QueryEscape(masked), masked)
		}
		p.url += sep + q
	}

	body := req.Body
	p.bearer = c.Bearer != nil && req.Auth != AuthNone
	if p.bearer {
		if err := BearerHostAllowed(host); err != nil {
			return nil, err
		}
		if req.Auth == AuthSigned {
			body = unsigned(req.Body)
		}
	}
	if req.Auth == AuthSigned && !p.bearer {
		if req.Encoding == EncodingJSON {
			// The signature covers booleans as 1 and 0, but JSON would send true and false.
			return nil, clierr.New(clierr.Internal, "a signed request cannot have a JSON body")
		}
		if req.JSONBody != nil {
			return nil, clierr.New(clierr.Internal, "a signed request cannot carry a raw JSON body")
		}
		if body, err = c.signBody(req.Body, req.NotSigned); err != nil {
			return nil, err
		}
	}

	if req.File != nil && req.Encoding != EncodingMultipart {
		return nil, clierr.New(clierr.Internal, "a file part needs a multipart body")
	}
	switch req.Encoding {
	case EncodingNone:
	case EncodingJSON:
		p.contentType = "application/json"
		if req.JSONBody != nil {
			p.jsonBody = req.JSONBody
		} else {
			if p.jsonBody, err = jsonObject(body); err != nil {
				return nil, err
			}
			if hasSecret(body) {
				shown := make([]Pair, len(body))
				for i, bp := range body {
					shown[i] = bp
					if bp.Secret && bp.Value != nil {
						shown[i].Value = masked
					}
				}
				if p.jsonDesc, err = jsonObject(shown); err != nil {
					return nil, err
				}
			}
		}
	case EncodingForm, EncodingMultipart:
		if p.form, err = fields(body, req.Auth == AuthSigned); err != nil {
			return nil, err
		}
		for i := range p.form {
			if p.form[i].name == "signature" && req.Auth == AuthSigned {
				p.form[i].secret = true
			}
		}
		if req.Encoding == EncodingForm {
			p.contentType = "application/x-www-form-urlencoded"
		} else {
			p.contentType = "multipart/form-data"
			p.file = req.File
			p.boundary = c.boundary
			if p.boundary == "" {
				p.boundary = multipart.NewWriter(io.Discard).Boundary()
			}
		}
	default:
		return nil, clierr.New(clierr.Internal, fmt.Sprintf("unknown body encoding %d", req.Encoding))
	}
	if p.file != nil {
		if s, ok := p.file.Reader.(io.Seeker); ok {
			pos, err := s.Seek(0, io.SeekCurrent)
			p.fileStart, p.rewindable = pos, err == nil
		} else {
			p.rewindable = false
		}
	}

	for _, h := range req.Headers {
		v, ok := plainValue(h.Value, false)
		if !ok {
			return nil, unsupported(h.Key, h.Value)
		}
		p.header.Add(h.Key, v)
		if h.Secret {
			if p.secretHdr == nil {
				p.secretHdr = map[string]bool{}
			}
			p.secretHdr[http.CanonicalHeaderKey(h.Key)] = true
		}
	}
	p.header.Set("User-Agent", c.UserAgent)
	if c.Referral != "" {
		p.header.Set(ReferralHeader, c.Referral)
	}
	if req.Auth == AuthBasic && !p.bearer {
		p.header.Set("Authorization", "Basic "+basicAuth(c.Creds.APIKey, c.Creds.APISecret))
	}
	switch {
	case p.contentType == "multipart/form-data":
		p.header.Set("Content-Type", "multipart/form-data; boundary="+p.boundary)
	case p.contentType != "":
		p.header.Set("Content-Type", p.contentType)
	}
	return p, nil
}

// signBody returns body with timestamp (unless given), signature and api_key, dropping the
// values the SDK neither sends nor signs (see sign.Serialize) and any signature or api_key the
// caller put in. Every remaining parameter except file, resource_type and cloud_name is signed,
// with the value it is sent with, except the keys in callerNotSigned. A "file" parameter (a remote
// address) is sent last, after api_key, as the SDK sends it.
func (c *Client) signBody(body []Pair, callerNotSigned []string) ([]Pair, error) {
	alg, ok := sign.ParseAlgorithm(c.Creds.Options["signature_algorithm"])
	if !ok {
		e := clierr.New(clierr.Usage, "The signature_algorithm option names an algorithm cld does not support.")
		e.Fix = "Set signature_algorithm to sha1 or sha256 in the credentials, or remove it."
		return nil, e
	}
	out := make([]Pair, 0, len(body)+3)
	var toSign []sign.Param
	var files []Pair
	hasTimestamp := false
	for _, p := range body {
		if p.Key == "signature" || p.Key == "api_key" {
			continue
		}
		v, keep, err := signedValue(p)
		if err != nil {
			return nil, err
		}
		if !keep {
			continue
		}
		if p.Key == "file" {
			files = append(files, p)
			continue
		}
		out = append(out, p)
		if p.Key == "timestamp" {
			hasTimestamp = true
		}
		if !notSigned[p.Key] && !slices.Contains(callerNotSigned, p.Key) {
			toSign = append(toSign, sign.Param{Key: p.Key, Value: v})
		}
	}
	if !hasTimestamp {
		ts := strconv.FormatInt(c.now().Unix(), 10)
		out = append(out, Pair{Key: "timestamp", Value: ts})
		toSign = append(toSign, sign.Param{Key: "timestamp", Value: ts})
	}
	sig := sign.Sign(toSign, c.Creds.APISecret, alg, sign.DefaultVersion)
	// The signature authenticates this request: declared secret so that a server echoing the
	// body back cannot put it on a stream.
	if c.DeclareSecret != nil {
		c.DeclareSecret(sig)
	}
	out = append(out, Pair{Key: "signature", Value: sig}, Pair{Key: "api_key", Value: c.Creds.APIKey})
	return append(out, files...), nil
}

// signedValue returns p's value in the string to sign and whether it is sent at all.
func signedValue(p Pair) (string, bool, error) {
	v := p.Value
	switch x := v.(type) {
	case json.RawMessage:
		v = string(x)
	case json.Number:
		v = string(x)
	}
	s, ok := sign.Serialize(v)
	if !ok && !serializable(v) {
		return "", false, unsupported(p.Key, p.Value)
	}
	return s, ok, nil
}

// serializable reports whether v is a type sign.Serialize understands (whatever it decided).
func serializable(v any) bool {
	switch v.(type) {
	case nil, string, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64,
		float32, float64, []string:
		return true
	}
	return false
}

func unsupported(key string, v any) error {
	return clierr.New(clierr.Internal, fmt.Sprintf("parameter %s has a value of unsupported type %T", key, v))
}

// fields turns pairs into the fields sent in a query, form or multipart body. signed selects the
// Upload API's spelling: booleans as 1 and 0, floats as Python writes them. nil values are left
// out.
func fields(pairs []Pair, signed bool) ([]field, error) {
	out := make([]field, 0, len(pairs))
	for _, p := range pairs {
		if p.Value == nil {
			continue
		}
		if list, ok := p.Value.([]string); ok {
			out = append(out, field{key: p.Key + "[]", name: p.Key, values: list, list: true, secret: p.Secret})
			continue
		}
		v, ok := plainValue(p.Value, signed)
		if !ok {
			return nil, unsupported(p.Key, p.Value)
		}
		out = append(out, field{key: p.Key, name: p.Key, values: []string{v}, secret: p.Secret})
	}
	return out, nil
}

// maskFields returns a copy of fs with each secret field's values replaced by ****.
func maskFields(fs []field) []field {
	out := make([]field, len(fs))
	for i, f := range fs {
		out[i] = f
		if f.secret {
			out[i].values = make([]string, len(f.values))
			for j := range f.values {
				out[i].values[j] = masked
			}
		}
	}
	return out
}

// hasSecret reports whether any pair is marked Secret.
func hasSecret(pairs []Pair) bool {
	for _, p := range pairs {
		if p.Secret {
			return true
		}
	}
	return false
}

// secretTexts returns the text of every Secret pair's value in pairs, as sent in a query, form
// or multipart body (each item of a list), leaving out empty and unsupported values.
func secretTexts(pairs []Pair) []string {
	var out []string
	for _, p := range pairs {
		if !p.Secret || p.Value == nil {
			continue
		}
		if list, ok := p.Value.([]string); ok {
			for _, v := range list {
				if v != "" {
					out = append(out, v)
				}
			}
			continue
		}
		if v, ok := plainValue(p.Value, false); ok && v != "" {
			out = append(out, v)
		}
	}
	return out
}

// plainValue writes a single value as text.
func plainValue(v any, signed bool) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, true
	case json.RawMessage:
		return string(x), true
	case json.Number:
		return string(x), true
	case bool:
		if signed {
			return map[bool]string{true: "1", false: "0"}[x], true
		}
		return strconv.FormatBool(x), true
	case float32:
		return floatText(float64(x), signed), true
	case float64:
		return floatText(x, signed), true
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return fmt.Sprint(x), true
	}
	return "", false
}

func floatText(f float64, signed bool) string {
	if signed {
		return sign.PythonFloat(f)
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// encodeFields writes fields as a URL-encoded string, in order.
func encodeFields(fs []field) string {
	var b strings.Builder
	for _, f := range fs {
		for _, v := range f.values {
			if b.Len() > 0 {
				b.WriteByte('&')
			}
			b.WriteString(url.QueryEscape(f.key))
			b.WriteByte('=')
			b.WriteString(url.QueryEscape(v))
		}
	}
	return b.String()
}

// jsonObject builds a JSON object from pairs, keeping their order.
func jsonObject(pairs []Pair) ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, p := range pairs {
		if i > 0 {
			b.WriteByte(',')
		}
		k, err := marshal(p.Key)
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		v, err := marshal(p.Value)
		if err != nil {
			return nil, unsupported(p.Key, p.Value)
		}
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// marshal encodes v as compact JSON without HTML escaping. A json.RawMessage must be valid.
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// body returns a fresh body reader and its length (-1 when unknown) for one send. For a
// multipart body the file is streamed between a precomputed head and tail, so its length is
// known whenever the file's size is.
func (p *prepared) body() (io.Reader, int64, error) {
	switch {
	case p.jsonBody != nil:
		return bytes.NewReader(p.jsonBody), int64(len(p.jsonBody)), nil
	case p.contentType == "application/x-www-form-urlencoded":
		s := encodeFields(p.form)
		return strings.NewReader(s), int64(len(s)), nil
	case p.contentType == "multipart/form-data":
		return p.multipart()
	}
	return nil, 0, nil
}

// trackedReader passes reads through to the file part and keeps the first read error, so a
// failure to read the file is reported as IO rather than as a network failure.
type trackedReader struct {
	r   io.Reader
	err error
}

func (t *trackedReader) Read(b []byte) (int, error) {
	n, err := t.r.Read(b)
	if err != nil && err != io.EOF && t.err == nil {
		t.err = err
	}
	return n, err
}

// multipartError is the INTERNAL error for a multipart body that could not be built in memory.
func multipartError(err error) error {
	return clierr.New(clierr.Internal, "could not build the multipart body: "+err.Error())
}

// fileReadError is the IO error for a file part that could not be read while sending.
func fileReadError(name string) error {
	e := clierr.New(clierr.IO, "Could not read "+name+" while sending it.")
	e.Fix = "Check that " + name + " is a readable file, then run the same command."
	return e
}

func (p *prepared) multipart() (io.Reader, int64, error) {
	var head bytes.Buffer
	w := multipart.NewWriter(&head)
	if err := w.SetBoundary(p.boundary); err != nil {
		return nil, 0, clierr.New(clierr.Internal, "bad multipart boundary")
	}
	for _, f := range p.form {
		for _, v := range f.values {
			if err := w.WriteField(f.key, v); err != nil {
				return nil, 0, multipartError(err)
			}
		}
	}
	p.fileRead = nil
	if p.file == nil {
		if err := w.Close(); err != nil {
			return nil, 0, multipartError(err)
		}
		return &head, int64(head.Len()), nil
	}
	if _, err := w.CreateFormFile("file", p.file.Name); err != nil {
		return nil, 0, multipartError(err)
	}
	headLen := head.Len()
	if err := w.Close(); err != nil {
		return nil, 0, multipartError(err)
	}
	all := head.Bytes()
	headBytes, tail := all[:headLen], all[headLen:]
	if s, ok := p.file.Reader.(io.Seeker); ok && p.rewindable {
		if _, err := s.Seek(p.fileStart, io.SeekStart); err != nil {
			return nil, 0, clierr.New(clierr.IO, "Could not read "+p.file.Name+" again.")
		}
	}
	p.fileRead = &trackedReader{r: p.file.Reader}
	r := io.MultiReader(bytes.NewReader(headBytes), p.fileRead, bytes.NewReader(tail))
	if p.file.Size < 0 {
		return r, -1, nil
	}
	return r, int64(len(headBytes)) + p.file.Size + int64(len(tail)), nil
}
