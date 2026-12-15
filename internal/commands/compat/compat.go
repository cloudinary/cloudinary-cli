// Package compat runs the old Python CLI's `cld admin <method> ...` and `cld uploader <method>
// ...` command lines (cloudinary-cli 1.18.0 on cloudinary-python 1.47.0): it parses the old
// grammar and builds the exact HTTP request the old CLI sent, for the transport to sign and
// send. The same grammar runs `cld collections`,
// `cld provisioning` (with the account's credentials) and `cld utils`, which builds its URL or
// signature locally and sends nothing (methods_more.go, more.go; docs/compatibility.md lists
// their differences).
//
// The method table (methods.go) is frozen: one entry per method the old `-ls` listed, with its
// Python signature facts and the port of what the SDK function did with its arguments. A method
// is mapped only when the differential test (differential_test.go) reproduces every request the
// old CLI was recorded sending for it (testdata/compat/requests.json); the others fail with
// USAGE naming the closest new command.
//
// Deliberate differences from the old CLI:
//
//   - Options the SDK used to change the connection (api_key, api_secret, oauth_token,
//     upload_prefix, api_version, signature_algorithm, signature_version, module, extra_headers,
//     http_headers, non_signable, return_error) and keywords that collided with the SDK's own
//     parameters (which raised a TypeError) are USAGE. cloud_name and timeout are honoured.
//   - Values the SDK could not send (a float or an object in a signed upload body, an object in
//     a query, a non-string where a path segment or a joined list needs one) are USAGE before
//     anything is sent, as are Python repr() values (str() of a list or a dict).
//   - JSON NaN and Infinity, which Python's json.loads accepted, are kept as strings.
//   - The account's default upload_preset (config upload_preset) is not added to uploads.
//   - visual_search with image_file, and an uploader path segment (cloud name or resource type)
//     with characters outside [A-Za-z0-9_.-], are USAGE.
//   - Callables the old module held but -ls hid (only, call_api, ...) are unknown methods.
//   - download_generated_sprite and download_multi, which signed a URL locally, are unmapped.
//
// command.go is the `cld admin` and `cld uploader` command built on this: it sends the plan
// through the run's API client, confirms destructive calls, follows -A, writes --save and adds
// the hint naming the new command. Some differences from the old CLI's command are deliberate:
// stdout is the server's JSON unchanged, -F also works on uploader, and others.
//
// The package writes to no stream and reads the environment only through the run context.
package compat

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/api/ops"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/cldurl"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/suggest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// ReadFileFunc gives a local file for an upload: the name to send it under, its size and a way
// to open it.
type ReadFileFunc func(path string) (name string, size int64, open func() (io.ReadCloser, error), err error)

// BuildOptions are what Build needs besides the command line.
type BuildOptions struct {
	// CloudName is the product environment (the cloud_name option overrides it, as it did).
	CloudName string
	// Now is the clock for upload timestamps; nil uses time.Now.
	Now func() time.Time
	// ReadFile gives local files; nil reads the file system.
	ReadFile ReadFileFunc
	// Cursor, when not empty, builds the next page as -A did: max_results=500 and the
	// method's cursor field (Plan.CursorField) set to Cursor.
	Cursor string

	// The utils family's configuration: the key, secret and signature_algorithm that sign, the
	// API host (upload_prefix, "" for the default) and the delivery configuration of
	// cloudinary_url. NeedSecret, when set, is the error for a configuration with no secret
	// (a sign-in has none); what says what needed it.
	APIKey, APISecret, SignatureAlgorithm, APIHost string
	Delivery                                       cldurl.Config
	NeedSecret                                     func(what string) error
}

// Plan is what an old command line does.
type Plan struct {
	// Requests are the calls to send, in order: one, or none for a local method.
	Requests []transport.Request
	// Large is true for upload_large: Requests[0] carries the whole file, and the upload engine
	// sends it in parts of ChunkSize bytes, each with Content-Range and X-Unique-Upload-Id, the
	// parts after the first with the public_id the first response returned.
	Large     bool
	ChunkSize int64
	// File is, for Large, the local path of the file to send.
	File string
	// LocalOnly is true for a method that builds its result locally and sends nothing (utils);
	// LocalOutput is that result, or Verified a verification's outcome when not nil.
	LocalOnly   bool
	LocalOutput string
	Verified    *bool
	// Operation is the API operation ID the call corresponds to, "" if none.
	Operation string
	// NewCommand is the new command to suggest in the hint, "" if none.
	NewCommand string
	// Destructive is true for the bulk deletes the old CLI confirmed unless -F.
	Destructive bool
	// CursorField is the response field -A follows ("" for uploader methods).
	CursorField string
	// Secrets are the values of a raw JSON body whose names look like secrets, to declare for
	// masking; the pairs of the requests are marked transport.Pair.Secret instead.
	Secrets []string

	closers []io.Closer
}

// Close releases the files the plan opened.
func (p *Plan) Close() error {
	var errs []error
	for _, c := range p.closers {
		errs = append(errs, c.Close())
	}
	p.closers = nil
	return errors.Join(errs...)
}

// MethodInfo is one line of -ls.
type MethodInfo struct {
	Name string
	// Params is the parameter list -ls printed.
	Params string
	Mapped bool
}

// Methods returns family f's methods in the order -ls printed them.
func Methods(f Family) []MethodInfo {
	var out []MethodInfo
	for i := range table {
		m := &table[i]
		if m.Family == f {
			out = append(out, MethodInfo{Name: m.Name, Params: m.printedParams(), Mapped: m.Mapped})
		}
	}
	return out
}

// Lookup returns family f's method called name.
func Lookup(f Family, name string) (*Method, bool) {
	for i := range table {
		if table[i].Family == f && table[i].Name == name {
			return &table[i], true
		}
	}
	return nil, false
}

// RootShortcut returns the family the old CLI routed `cld <name>` to, when name is a method it
// routed (a root command of that name, such as config or search, wins).
func RootShortcut(name string) (Family, bool) {
	for _, f := range []Family{Admin, Uploader} {
		if m, ok := Lookup(f, name); ok && !m.NotShortcut {
			return f, true
		}
	}
	return "", false
}

// Build turns an old command line into the requests the old CLI sent. It needs no credentials
// besides the cloud name: the transport authenticates the requests.
func Build(inv Invocation, opts BuildOptions) (Plan, error) {
	return build(inv, opts, false)
}

func build(inv Invocation, opts BuildOptions, ignoreMapped bool) (Plan, error) {
	m, ok := Lookup(inv.Family, inv.Method)
	if !ok {
		return Plan{}, unknownMethod(inv.Family, inv.Method)
	}
	if !m.Mapped && !ignoreMapped {
		return Plan{}, unmapped(m)
	}
	kwargs := groupParams(inv.Raw, inv.Parsed)
	args, err := parseArgsKwargs(m, inv.Args, kwargs)
	if err != nil {
		return Plan{}, err
	}
	if opts.Cursor != "" {
		if m.CursorField() == "" {
			return Plan{}, usageErr(fmt.Sprintf("cld %s %s does not page.", m.Family, m.Name),
				"Run it without -A.")
		}
		kwargs.Set("max_results", pyInt("500"))
		kwargs.Set(m.CursorField(), opts.Cursor)
	}
	named, options, err := bind(m, args, kwargs)
	if err != nil {
		return Plan{}, err
	}
	now := time.Now
	if opts.Now != nil {
		now = opts.Now
	}
	read := opts.ReadFile
	if read == nil {
		read = readLocalFile
	}
	c := &call{m: m, a: named, o: options, cloud: opts.CloudName, now: fmt.Sprint(now().Unix()), read: read, opts: opts}
	plan := Plan{Operation: m.Operation, Destructive: m.Destructive, CursorField: m.CursorField()}
	reqs, err := m.build(c)
	if err != nil {
		_ = closeAll(c.closers)
		return Plan{}, err
	}
	for i := range reqs {
		transport.MarkSecrets(reqs[i].Query)
		transport.MarkSecrets(reqs[i].Body)
		plan.Secrets = append(plan.Secrets, transport.SecretValues(reqs[i].JSONBody)...)
	}
	plan.Requests, plan.closers = reqs, c.closers
	plan.Secrets = append(plan.Secrets, c.secrets...)
	if c.local != nil {
		plan.LocalOnly, plan.LocalOutput, plan.Verified = true, c.local.text, c.local.verified
	}
	plan.Large, plan.ChunkSize, plan.File = c.large, c.chunk, c.largePath
	if c.operation != "" {
		plan.Operation = c.operation
	}
	plan.NewCommand = newCommand(plan.Operation)
	return plan, nil
}

func closeAll(cs []io.Closer) error {
	var errs []error
	for _, c := range cs {
		errs = append(errs, c.Close())
	}
	return errors.Join(errs...)
}

// newCommand is the `cld api` command for an operation ID.
func newCommand(opID string) string {
	if opID == "" {
		return ""
	}
	op, ok := ops.ByID(opID)
	if !ok {
		return ""
	}
	return "cld api " + op.Group + " " + op.Name
}

func unknownMethod(f Family, name string) error {
	var names []string
	for _, mi := range Methods(f) {
		names = append(names, mi.Name)
	}
	fix := fmt.Sprintf("Run cld %s -ls to list the methods.", f)
	if close := suggest.Closest(name, names); len(close) > 0 {
		fix = fmt.Sprintf("Did you mean %s? Run cld %s -ls to list the methods.", strings.Join(close, ", "), f)
	}
	e := clierr.New(clierr.Usage, fmt.Sprintf("The old method %s %s does not exist.", f, name))
	e.Fix = fix
	return e
}

func unmapped(m *Method) error {
	fix := fmt.Sprintf("Run cld %s -ls to see the supported methods.", m.Family)
	if m.Instead != "" {
		fix = m.Instead
	} else if nc := newCommand(m.Operation); nc != "" {
		fix = fmt.Sprintf("Use %s instead (cld %s --help shows its flags).", nc, strings.TrimPrefix(nc, "cld "))
	}
	e := clierr.New(clierr.Usage, fmt.Sprintf("The old method %s %s is not supported yet.", m.Family, m.Name))
	e.Fix = fix
	return e
}

// readLocalFile is the default ReadFileFunc: the path as given is the name sent, as the SDK sent
// it.
func readLocalFile(path string) (string, int64, func() (io.ReadCloser, error), error) {
	st, err := os.Stat(path)
	if err != nil {
		e := clierr.New(clierr.IO, fmt.Sprintf("Could not read %s.", path))
		e.Fix = "Check the path and that the file can be read."
		return "", 0, nil, e
	}
	if st.IsDir() {
		e := clierr.New(clierr.Usage, fmt.Sprintf("%s is a folder, not a file.", path))
		e.Fix = "Give a file path; cld upload uploads folders."
		return "", 0, nil, e
	}
	return path, st.Size(), func() (io.ReadCloser, error) { return os.Open(path) }, nil
}

// call is one call of an SDK function: its named parameters, its **options and what Build
// knows.
type call struct {
	m       *Method
	a       map[string]any
	o       *Dict
	cloud   string
	now     string
	read    ReadFileFunc
	closers []io.Closer

	large     bool
	chunk     int64
	largePath string
	operation string // overrides the table's operation

	opts    BuildOptions
	local   *localResult // a utils method's result
	secrets []string     // values to declare secret (a secret given on the command line)
}

func (c *call) arg(name string) any { return c.a[name] }

// Options the SDK took from **options to change how it connected, or that collided with its
// own parameters. They are refused rather than guessed.
var (
	adminReserved = []string{"method", "uri", "params", "body", "headers", "extra_headers", "module",
		"upload_prefix", "api_key", "api_secret", "oauth_token", "api_version", "http_connector", "auth", "api_url"}
	uploaderReserved = []string{"action", "params", "http_headers", "return_error", "file", "extra_headers",
		"oauth_token", "api_key", "api_secret", "signature_algorithm", "signature_version", "non_signable",
		"upload_prefix"}
)

func (c *call) checkReserved(reserved []string) error {
	for _, k := range c.o.keys {
		if slices.Contains(reserved, k) {
			return usageErr(fmt.Sprintf("The option %s of cld %s %s is not supported.", k, c.m.Family, c.m.Name),
				fmt.Sprintf("Remove %s; credentials and the API host come from the configuration and the global flags (cld --help).", k))
		}
	}
	return nil
}

// timeout reads the timeout option: seconds, a positive number.
func (c *call) timeout() (time.Duration, error) {
	v := c.o.Get("timeout", nil)
	bad := usageErr(fmt.Sprintf("The timeout of cld %s %s must be a positive number of seconds.", c.m.Family, c.m.Name),
		"Give it typed, for example timeout=30 or -O timeout 30.")
	switch x := v.(type) {
	case nil:
		return 0, nil
	case pyInt:
		var n int64
		if _, err := fmt.Sscan(string(x), &n); err != nil || n <= 0 {
			return 0, bad
		}
		return time.Duration(n) * time.Second, nil
	case float64:
		if x <= 0 || x > 1e9 {
			return 0, bad
		}
		return time.Duration(x * float64(time.Second)), nil
	}
	return 0, bad
}

// cloudName is the cloud_name option, or the configured cloud.
func (c *call) cloudName(pop bool) (string, error) {
	var v any
	if pop {
		v = c.o.Pop("cloud_name", c.cloud)
	} else {
		v = c.o.Get("cloud_name", c.cloud)
	}
	if !truthy(v) {
		e := clierr.New(clierr.AuthMissing, "No cloud name is configured.")
		e.Fix = "Set CLOUDINARY_URL, pass --profile <name>, or pass cloud_name=NAME."
		return "", e
	}
	s, ok := v.(string)
	if !ok {
		return "", c.pyError(fmt.Sprintf("cloud_name must be a string, not %s", typeName(v)))
	}
	return s, nil
}

// adminPath joins the URL segments as _call_api did, leaving out the falsy ones, then escapes the
// result as execute_request did (unquote, then smart_escape). A segment wrapped in oneSegment
// (an ID of the collections API, the cloud_name option) is escaped on its own, "/" included, so
// it stays one segment. A path with a "." or ".." segment is refused: it would reach another
// endpoint with the same credentials.
func (c *call) adminPath(segments []any) (string, error) {
	parts := []string{}
	for _, s := range segments {
		if one, ok := s.(oneSegment); ok {
			seg, err := c.segment(one.v)
			if err != nil {
				return "", err
			}
			parts = append(parts, seg)
			continue
		}
		if !truthy(s) {
			continue
		}
		str, ok := s.(string)
		if !ok {
			return "", c.pyError(fmt.Sprintf("sequence item %d: expected str instance, %s found", len(parts)+1, typeName(s)))
		}
		parts = append(parts, smartEscape(pyUnquote(str)))
	}
	path := "/" + strings.Join(parts, "/")
	if err := c.checkDotSegments(path); err != nil {
		return "", err
	}
	return path, nil
}

// oneSegment marks a value that must stay one path segment.
type oneSegment struct{ v any }

// segment escapes v as one path segment: unquoted then escaped as execute_request did, and "/"
// escaped too. An empty value, one with a "." or ".." part, or anything but a string is refused.
func (c *call) segment(v any) (string, error) {
	str, ok := v.(string)
	if !ok {
		return "", c.pyError(fmt.Sprintf("expected str instance, %s found", typeName(v)))
	}
	u := pyUnquote(str)
	dots := false
	for _, piece := range strings.Split(u, "/") {
		dots = dots || piece == "." || piece == ".."
	}
	if u == "" || dots { // a server that decodes %2F must not see a way out either
		return "", usageErr(fmt.Sprintf("cld %s %s: %q cannot be an ID in an address.", c.m.Family, c.m.Name, str),
			"Give the ID itself; it is sent as one part of the address.")
	}
	return strings.ReplaceAll(smartEscape(u), "/", "%2F"), nil
}

// checkDotSegments refuses a path with a "." or ".." segment, as a value with "/" in it (a public
// ID in a folder) is kept with its slashes but must not climb out of its endpoint.
func (c *call) checkDotSegments(path string) error {
	for _, seg := range strings.Split(path, "/") {
		if seg == "." || seg == ".." || strings.EqualFold(seg, "%2e") || strings.EqualFold(seg, "%2e%2e") ||
			strings.EqualFold(seg, ".%2e") || strings.EqualFold(seg, "%2e.") {
			return usageErr(fmt.Sprintf("cld %s %s: a value would put %q in the address.", c.m.Family, c.m.Name, seg),
				transport.DotSegmentFix)
		}
	}
	return nil
}

// adminKind is how an Admin API call is sent.
type adminKind int

const (
	jsonV1 adminKind = iota // call_json_api
	jsonV2                  // _call_v2_api
	formV1                  // call_api (form fields, multipart)
)

// admin builds an Admin API request as call_json_api, _call_v2_api or call_api did.
func (c *call) admin(method string, kind adminKind, module string, uri []any, params any) ([]transport.Request, error) {
	if err := c.checkReserved(adminReserved); err != nil {
		return nil, err
	}
	cloud, err := c.cloudName(true)
	if err != nil {
		return nil, err
	}
	timeout, err := c.timeout()
	if err != nil {
		return nil, err
	}
	version := "v1_1"
	if kind == jsonV2 {
		version = "v2"
	}
	segs := append([]any{version, module, oneSegment{cloud}}, uri...)
	path, err := c.adminPath(segs)
	if err != nil {
		return nil, err
	}
	method = strings.ToUpper(method)
	req := transport.Request{
		Method: method, Path: path, Auth: transport.AuthBasic, Timeout: timeout,
		Write: method != "GET" && !c.m.Read, Idempotent: method == "GET" || method == "PUT" || method == "DELETE",
	}
	switch {
	case method == "GET":
		q, err := c.query(params)
		if err != nil {
			return nil, err
		}
		req.Query = q
	case kind == formV1:
		body, err := c.formFields(params)
		if err != nil {
			return nil, err
		}
		if len(body) > 0 {
			req.Body, req.Encoding = body, transport.EncodingMultipart
		}
	default:
		req.Encoding = transport.EncodingJSON
		req.JSONBody = []byte(pyDumps(params, false))
	}
	return []transport.Request{req}, nil
}

// normalized is normalize_params: None and "" dropped, booleans as true and false.
func normalized(d *Dict) *Dict {
	out := newDict()
	for _, k := range d.keys {
		v := d.vals[k]
		if v == nil || v == any("") {
			continue
		}
		if b, ok := v.(bool); ok {
			if b {
				v = "true"
			} else {
				v = "false"
			}
		}
		out.Set(k, v)
	}
	return out
}

// query is the query string of a GET as execute_request built it: normalised, a list as
// repeated name[] values (each item as str()).
func (c *call) query(params any) ([]transport.Pair, error) {
	d, ok := params.(*Dict)
	if !ok {
		if !truthy(params) && params != nil {
			return nil, nil
		}
		return nil, c.pyError("the query parameters must be a JSON object")
	}
	var out []transport.Pair
	for _, k := range normalized(d).keys {
		v := d.vals[k]
		if b, isBool := v.(bool); isBool {
			v = map[bool]string{true: "true", false: "false"}[b]
		}
		switch x := v.(type) {
		case []any:
			items := make([]string, len(x))
			for i, item := range x {
				s, err := c.str(item)
				if err != nil {
					return nil, err
				}
				items[i] = s
			}
			out = append(out, transport.Pair{Key: k, Value: items})
		default:
			s, err := c.str(x)
			if err != nil {
				return nil, err
			}
			out = append(out, transport.Pair{Key: k, Value: s})
		}
	}
	return out, nil
}

// formFields are the form fields of a non-JSON Admin API call (process_params): a list as
// name[0], name[1], ...; integers as text; other values the SDK could not send are refused.
func (c *call) formFields(params any) ([]transport.Pair, error) {
	d, ok := params.(*Dict)
	if !ok {
		return nil, c.pyError("the parameters must be a JSON object")
	}
	field := func(v any) (string, error) {
		switch x := v.(type) {
		case string:
			return x, nil
		case pyInt:
			return string(x), nil
		case bool:
			s, _ := pyStr(x)
			return s, nil
		}
		return "", c.pyError(fmt.Sprintf("a %s value cannot be sent as a form field", typeName(v)))
	}
	var out []transport.Pair
	nd := normalized(d)
	for _, k := range nd.keys {
		v := nd.vals[k]
		if list, isList := v.([]any); isList {
			for i, item := range list {
				s, err := field(item)
				if err != nil {
					return nil, err
				}
				out = append(out, transport.Pair{Key: fmt.Sprintf("%s[%d]", k, i), Value: s})
			}
			continue
		}
		s, err := field(v)
		if err != nil {
			return nil, err
		}
		out = append(out, transport.Pair{Key: k, Value: s})
	}
	return out, nil
}

// remoteURL is the SDK's REMOTE_URL_RE test (re.match: anchored at the start only).
func remoteURL(s string) bool {
	for _, p := range []string{"ftp:", "http:", "https:", "s3:", "gs:"} {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return dataURIRE.MatchString(s)
}

const segmentChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.-"

// segmentOK reports whether s can be a segment of an Upload API URL as the SDK wrote it
// (unescaped).
func segmentOK(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if ch := s[i]; !strings.ContainsRune(segmentChars, rune(ch)) {
			return false
		}
	}
	return true
}

// filePart is the file argument of an upload: either a remote address sent as a field, or a
// local file.
type filePart struct {
	set   bool
	value any    // the file argument
	name  string // a local file's name override (upload_large's filename)
}

// uploadRequest builds an Upload API request as uploader.call_api did: parameters cleaned,
// signed unless unsigned is set, lists sent as name[] values, the file last.
func (c *call) uploadRequest(action string, params *Dict, file filePart, notSigned []string) ([]transport.Request, error) {
	if err := c.checkReserved(uploaderReserved); err != nil {
		return nil, err
	}
	timeout, err := c.timeout()
	if err != nil {
		return nil, err
	}
	cloud, err := c.cloudName(false)
	if err != nil {
		return nil, err
	}
	rt := c.o.Get("resource_type", "image")
	rts, ok := rt.(string)
	if !ok {
		return nil, c.pyError(fmt.Sprintf("sequence item 3: expected str instance, %s found", typeName(rt)))
	}
	for i, s := range []string{cloud, rts} {
		// "." and ".." are segmentOK's characters but climb out of the endpoint: refused as
		// admin refuses them, naming the option.
		what := fmt.Sprintf("cld %s %s: the %s", c.m.Family, c.m.Name, []string{"cloud_name", "resource_type"}[i])
		if err := transport.CheckPathValueFor(what, s); err != nil {
			return nil, err
		}
		if !segmentOK(s) {
			return nil, usageErr(fmt.Sprintf("cld %s %s: %q is not supported in an Upload API address.", c.m.Family, c.m.Name, s),
				"Use a cloud name and resource type made of letters, digits, '_', '.' and '-'.")
		}
	}
	signed := !truthy(c.o.Get("unsigned", nil))
	body, err := c.uploadBody(params, signed)
	if err != nil {
		return nil, err
	}

	req := transport.Request{
		Method: "POST", Path: "/v1_1/" + cloud + "/" + rts + "/" + action, Body: body,
		Encoding: transport.EncodingMultipart, Auth: transport.AuthSigned, Write: true, Timeout: timeout,
	}
	if signed {
		req.NotSigned = notSigned
	} else {
		req.Auth = transport.AuthNone
	}
	if file.set && truthy(file.value) {
		switch f := file.value.(type) {
		case string:
			if remoteURL(f) {
				req.Body = append(req.Body, transport.Pair{Key: "file", Value: f})
				break
			}
			name, size, open, err := c.read(f)
			if err != nil {
				return nil, err
			}
			if file.name != "" {
				name = file.name
			} else if fn := c.o.Get("filename", nil); truthy(fn) {
				s, ok := fn.(string)
				if !ok {
					return nil, c.pyError("filename must be a string")
				}
				name = s
			}
			lf := &lazyFile{open: open}
			c.closers = append(c.closers, lf)
			req.File = &transport.FilePart{Name: name, Reader: lf, Size: size}
		default:
			return nil, c.pyError(fmt.Sprintf("the file must be a path or an address, not %s", typeName(f)))
		}
	}
	return []transport.Request{req}, nil
}

// uploadBody is the body of an Upload API call as call_api sent it: params cleaned, booleans as
// 1 and 0, lists as name[] values, falsy values dropped. A signed call refuses a list item that
// is not a string, as str.join did while signing.
func (c *call) uploadBody(params *Dict, signed bool) ([]transport.Pair, error) {
	var body []transport.Pair
	for _, k := range cleanupParams(params).keys {
		v := params.vals[k]
		if b, isBool := v.(bool); isBool {
			v = map[bool]string{true: "1", false: "0"}[b]
		}
		switch x := v.(type) {
		case []any:
			items := make([]string, len(x))
			for i, item := range x {
				switch it := item.(type) {
				case string:
					items[i] = it
				case pyInt, bool:
					if signed {
						return nil, c.pyError(fmt.Sprintf("sequence item %d: expected str instance, %s found", i, typeName(item)))
					}
					items[i], _ = pyStr(it)
				default:
					return nil, c.pyError(fmt.Sprintf("sequence item %d: expected str instance, %s found", i, typeName(item)))
				}
			}
			body = append(body, transport.Pair{Key: k, Value: items})
		default:
			if !truthy(x) {
				continue
			}
			switch y := x.(type) {
			case string:
				body = append(body, transport.Pair{Key: k, Value: y})
			case pyInt:
				body = append(body, transport.Pair{Key: k, Value: string(y)})
			default:
				return nil, c.pyError(fmt.Sprintf("a %s value cannot be sent in an upload (parameter %s)", typeName(x), k))
			}
		}
	}
	return body, nil
}

// lazyFile opens its file on first use, so a plan that is never sent opens nothing. Once closed
// it stays closed: a read after Close (the HTTP transport can still be reading a request body
// after the answer came) fails rather than opening the file again, which would leave it open
// with nothing to close it (on Windows the file then cannot be deleted or replaced).
type lazyFile struct {
	open func() (io.ReadCloser, error)

	mu     sync.Mutex // Close can come from another goroutine than the reads
	rc     io.ReadCloser
	err    error
	closed bool
}

func (l *lazyFile) get() (io.ReadCloser, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, os.ErrClosed
	}
	if l.rc == nil && l.err == nil {
		l.rc, l.err = l.open()
	}
	return l.rc, l.err
}

func (l *lazyFile) Read(p []byte) (int, error) {
	rc, err := l.get()
	if err != nil {
		return 0, err
	}
	return rc.Read(p)
}

func (l *lazyFile) Seek(offset int64, whence int) (int64, error) {
	rc, err := l.get()
	if err != nil {
		return 0, err
	}
	s, ok := rc.(io.Seeker)
	if !ok {
		return 0, errors.New("file cannot seek")
	}
	return s.Seek(offset, whence)
}

func (l *lazyFile) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	if l.rc == nil {
		return nil
	}
	err := l.rc.Close()
	l.rc = nil
	return err
}
