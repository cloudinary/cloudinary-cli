package compat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// The differential test: every command line in testdata/compat/requests.json, which the old CLI
// (1.18.0) was traced sending, is parsed and built here and sent through the real transport to a
// fake sender; what reaches the sender is compared with what the old CLI sent. The credentials
// are the fixture's dummy key and secret and the clock is the fixture's, so signatures compare
// exactly.

const (
	fixtureKey    = "key"
	fixtureSecret = "secret"
	fixtureCloud  = "demo"
	fixtureFile   = "sample.jpg"
	fixtureSize   = 22
)

var fixtureNow = time.Unix(1700000000, 0)

type fixtureFileT struct {
	Timestamp int64         `json:"timestamp"`
	Cases     []fixtureCase `json:"cases"`
}

type fixtureCase struct {
	ID        string            `json:"id"`
	Family    Family            `json:"family"`
	Method    string            `json:"method"`
	Argv      []string          `json:"argv"`
	ExitCode  int               `json:"exit_code"`
	Requests  []fixtureRequest  `json:"requests"`
	Responses []json.RawMessage `json:"responses"`
	Stderr    string            `json:"stderr"`
}

type fixtureRequest struct {
	Method       string            `json:"method"`
	Path         string            `json:"path"`
	Query        [][2]string       `json:"query"`
	Headers      map[string]string `json:"headers"`
	Auth         string            `json:"auth"`
	BodyEncoding string            `json:"body_encoding"`
	Body         json.RawMessage   `json:"body"`
}

func loadFixture(t *testing.T) []fixtureCase {
	t.Helper()
	data, err := os.ReadFile("../../../testdata/compat/requests.json")
	if err != nil {
		t.Fatal(err)
	}
	var f fixtureFileT
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	if f.Timestamp != fixtureNow.Unix() {
		t.Fatalf("fixture timestamp %d, want %d", f.Timestamp, fixtureNow.Unix())
	}
	return f.Cases
}

// splitArgv drops the root options before the command (-v LEVEL) and the family word; a root
// shortcut (`cld resources ...`) keeps the method as the first word.
func splitArgv(t *testing.T, c fixtureCase) []string {
	t.Helper()
	argv := c.Argv
	for len(argv) >= 2 && argv[0] == "-v" {
		argv = argv[2:]
	}
	if len(argv) > 0 && argv[0] == string(c.Family) {
		return argv[1:]
	}
	if f, ok := RootShortcut(argv[0]); !ok || f != c.Family {
		t.Fatalf("%s: %s is not routed to %s", c.ID, argv[0], c.Family)
	}
	return argv
}

// testReadFile stands for the fixture's 22-byte sample.jpg.
func testReadFile(path string) (string, int64, func() (io.ReadCloser, error), error) {
	if path != fixtureFile {
		e := clierr.New(clierr.IO, "no such file "+path)
		e.Fix = "Use sample.jpg."
		return "", 0, nil, e
	}
	data := bytes.Repeat([]byte("x"), fixtureSize)
	return path, fixtureSize, func() (io.ReadCloser, error) {
		return nopSeekCloser{bytes.NewReader(data)}, nil
	}, nil
}

type nopSeekCloser struct{ *bytes.Reader }

func (nopSeekCloser) Close() error { return nil }

// captured is one request as it reached the sender.
type captured struct {
	method, path, auth, encoding string
	query                        [][2]string
	jsonBody                     any
	fields                       [][2]string
}

type captureDoer struct {
	reqs     []*captured
	err      error
	response string
}

func (d *captureDoer) Do(r *http.Request) (*http.Response, error) {
	c, err := capture(r)
	if err != nil {
		d.err = err
		return nil, err
	}
	d.reqs = append(d.reqs, c)
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(d.response))}, nil
}

func capture(r *http.Request) (*captured, error) {
	c := &captured{method: r.Method, path: r.URL.EscapedPath(), auth: "none", encoding: "none"}
	if a := r.Header.Get("Authorization"); strings.HasPrefix(a, "Basic ") {
		c.auth = "basic"
	} else if strings.HasPrefix(a, "Bearer ") {
		c.auth = "bearer"
	}
	if r.URL.RawQuery != "" {
		for _, part := range strings.Split(r.URL.RawQuery, "&") {
			k, v, _ := strings.Cut(part, "=")
			ku, err1 := url.QueryUnescape(k)
			vu, err2 := url.QueryUnescape(v)
			if err := errors.Join(err1, err2); err != nil {
				return nil, err
			}
			c.query = append(c.query, [2]string{ku, vu})
		}
	}
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	ct := r.Header.Get("Content-Type")
	if ct == "" {
		if len(body) > 0 {
			return nil, errors.New("a body without a Content-Type")
		}
		return c, nil
	}
	mt, params, err := mime.ParseMediaType(ct)
	if err != nil {
		return nil, err
	}
	switch mt {
	case "application/json":
		c.encoding = "json"
		if c.jsonBody, err = decodeJSON(body); err != nil {
			return nil, err
		}
	case "multipart/form-data":
		c.encoding = "multipart"
		mr := multipart.NewReader(bytes.NewReader(body), params["boundary"])
		for {
			p, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, err
			}
			v, _ := io.ReadAll(p)
			if p.FileName() != "" {
				c.fields = append(c.fields, [2]string{p.FormName(), fmt.Sprintf("<file:%s:%d>", p.FileName(), len(v))})
				continue
			}
			c.fields = append(c.fields, [2]string{p.FormName(), string(v)})
		}
	case "application/x-www-form-urlencoded":
		c.encoding = "form"
		for _, part := range strings.Split(string(body), "&") {
			k, v, _ := strings.Cut(part, "=")
			ku, _ := url.QueryUnescape(k)
			vu, _ := url.QueryUnescape(v)
			c.fields = append(c.fields, [2]string{ku, vu})
		}
	default:
		return nil, fmt.Errorf("unexpected Content-Type %s", ct)
	}
	return c, nil
}

func decodeJSON(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	err := dec.Decode(&v)
	return v, err
}

// compare returns how got differs from want, "" when it does not.
func compare(got *captured, want fixtureRequest) string {
	var diffs []string
	if got.method != want.Method {
		diffs = append(diffs, fmt.Sprintf("method %s, want %s", got.method, want.Method))
	}
	if got.path != want.Path {
		diffs = append(diffs, fmt.Sprintf("path %s, want %s", got.path, want.Path))
	}
	wq := want.Query
	if len(wq) == 0 {
		wq = nil
	}
	if !reflect.DeepEqual(got.query, wq) {
		diffs = append(diffs, fmt.Sprintf("query %v, want %v", got.query, wq))
	}
	if got.auth != want.Auth {
		diffs = append(diffs, fmt.Sprintf("auth %s, want %s", got.auth, want.Auth))
	}
	if got.encoding != want.BodyEncoding {
		diffs = append(diffs, fmt.Sprintf("body encoding %s, want %s", got.encoding, want.BodyEncoding))
	}
	switch want.BodyEncoding {
	case "json":
		w, err := decodeJSON(want.Body)
		if err != nil || !reflect.DeepEqual(got.jsonBody, w) {
			g, _ := json.Marshal(got.jsonBody)
			diffs = append(diffs, fmt.Sprintf("body %s, want %s", g, want.Body))
		}
	case "form", "multipart":
		var w [][2]string
		if err := json.Unmarshal(want.Body, &w); err != nil || !reflect.DeepEqual(got.fields, w) {
			diffs = append(diffs, fmt.Sprintf("body %v, want %s", got.fields, want.Body))
		}
	}
	return strings.Join(diffs, "; ")
}

// The fixture's account credentials (CLOUDINARY_ACCOUNT_URL=account://pkey:psecret@acct1), for
// provisioning.
const (
	fixtureAccount       = "acct1"
	fixtureAccountKey    = "pkey"
	fixtureAccountSecret = "psecret"
)

func fixtureClient(d *captureDoer) *transport.Client {
	return familyClient(d, Admin)
}

// familyClient is the client a family's command uses: the account's for provisioning, the
// cloud's otherwise.
func familyClient(d *captureDoer, f Family) *transport.Client {
	creds := config.Credentials{CloudName: fixtureCloud, APIKey: fixtureKey, APISecret: fixtureSecret,
		APIHost: "https://api.cloudinary.com", Options: map[string]string{}}
	if f == Provisioning {
		creds.CloudName, creds.APIKey, creds.APISecret = fixtureAccount, fixtureAccountKey, fixtureAccountSecret
	}
	return &transport.Client{
		Creds: creds,
		HTTP:  d, UserAgent: "test", Now: func() time.Time { return fixtureNow },
		MaxWait: time.Second, DefaultTimeout: time.Minute,
	}
}

func buildOpts(cursor string) BuildOptions {
	return BuildOptions{CloudName: fixtureCloud, Now: func() time.Time { return fixtureNow }, ReadFile: testReadFile, Cursor: cursor}
}

// familyOpts is buildOpts for family f: the account ID is the cloud name of provisioning.
func familyOpts(f Family, cursor string) BuildOptions {
	o := buildOpts(cursor)
	if f == Provisioning {
		o.CloudName = fixtureAccount
	}
	return o
}

// runCase builds and sends a case's command line the way the old CLI ran it (following cursors
// with -A -F, as the old CLI did) and compares each request. It returns "" when every compared
// request matches, and how many requests it compared.
func runCase(t *testing.T, c fixtureCase) (string, int) {
	t.Helper()
	inv, fl, err := ParseArgv(c.Family, splitArgv(t, c))
	if err != nil {
		return "parse: " + err.Error(), 0
	}
	cursor := ""
	for page := 0; ; page++ {
		plan, err := build(inv, familyOpts(c.Family, cursor), true)
		if err != nil {
			return fmt.Sprintf("page %d: build: %v", page, err), page
		}
		if len(plan.Requests) != 1 {
			return fmt.Sprintf("page %d: %d requests, want 1", page, len(plan.Requests)), page
		}
		req := plan.Requests[0]
		if plan.Large {
			// The upload engine sends the file in parts; the first part is compared here.
			part := min(plan.ChunkSize, req.File.Size)
			req.File = &transport.FilePart{Name: req.File.Name, Reader: io.LimitReader(req.File.Reader, part), Size: part}
		}
		response := `{"resources":[]}`
		if c.Family == Uploader || c.Family == Utils {
			response = `{"public_id":"x"}`
		}
		if page < len(c.Responses) {
			response = string(c.Responses[page])
		}
		d := &captureDoer{response: response}
		_, err = familyClient(d, c.Family).Do(context.Background(), req)
		_ = plan.Close()
		if err != nil || d.err != nil {
			return fmt.Sprintf("page %d: send: %v %v", page, err, d.err), page
		}
		if page >= len(c.Requests) {
			return fmt.Sprintf("sent %d requests, the old CLI sent %d", page+1, len(c.Requests)), page
		}
		if diff := compare(d.reqs[0], c.Requests[page]); diff != "" {
			return fmt.Sprintf("request %d: %s", page, diff), page + 1
		}
		if followCursors := fl.AutoPaginate && fl.Force; plan.Large || !followCursors {
			return "", page + 1
		}
		var res map[string]any
		_ = json.Unmarshal([]byte(response), &res)
		next, _ := res[plan.CursorField].(string)
		if next == "" {
			if page+1 != len(c.Requests) {
				return fmt.Sprintf("sent %d requests, the old CLI sent %d", page+1, len(c.Requests)), page + 1
			}
			return "", page + 1
		}
		cursor = next
	}
}

// failingCaseSkips are old-CLI failures that are not argument errors: Build accepts them, and the
// old CLI's refusal is reproduced by the command (the confirmation).
var confirmationCases = map[string]bool{
	"admin.delete_resources_by_prefix.no-force": true,
	"admin.delete_all_resources.no-force":       true,
}

// sentNothingCases are cases the old CLI ran with exit 0 and no request, and what cld does with
// them instead.
var sentNothingCases = map[string]string{
	"admin.only.not-listed":      "a callable -ls hid: an unknown method in cld (USAGE)",
	"admin.config.root-shortcut": "config is a root command: not routed to admin",
}

func TestDifferential(t *testing.T) {
	cases := loadFixture(t)
	if len(cases) < 250 {
		t.Fatalf("%d cases loaded, want at least 250", len(cases))
	}
	type tally struct {
		cases, matched int
		diffs          []string
	}
	perMethod := map[string]*tally{}
	key := func(c fixtureCase) string { return string(c.Family) + " " + c.Method }
	compared, matched, requests := 0, 0, 0
	var skipped []string
	for _, c := range cases {
		switch {
		case c.Family == Utils:
			continue // sends nothing: TestUtilsDifferential compares what it prints
		case c.ExitCode == 0 && len(c.Requests) > 0:
			m, ok := Lookup(c.Family, c.Method)
			if !ok {
				t.Errorf("%s: method %s not in the table", c.ID, key(c))
				continue
			}
			tl := perMethod[key(c)]
			if tl == nil {
				tl = &tally{}
				perMethod[key(c)] = tl
			}
			tl.cases++
			compared++
			diff, n := runCase(t, c)
			requests += n
			if diff == "" {
				tl.matched++
				matched++
			} else {
				tl.diffs = append(tl.diffs, c.ID+": "+diff)
			}
			if m.Mapped && diff == "" {
				// A mapped method's case must also go through Build itself.
				inv, _, _ := ParseArgv(c.Family, splitArgv(t, c))
				if _, err := Build(inv, familyOpts(c.Family, "")); err != nil {
					t.Errorf("%s: Build: %v", c.ID, err)
				}
			}
		case c.ExitCode != 0:
			inv, fl, err := ParseArgv(c.Family, splitArgv(t, c))
			if err == nil {
				var plan Plan
				plan, err = build(inv, familyOpts(c.Family, ""), true)
				if confirmationCases[c.ID] {
					if err != nil || !plan.Destructive || fl.Force {
						t.Errorf("%s: want a destructive plan without -F, got %v destructive=%v", c.ID, err, plan.Destructive)
					}
					skipped = append(skipped, c.ID+": the old CLI's confirmation refused; Plan.Destructive asks the command to confirm")
					continue
				}
			}
			var ce *clierr.Error
			if !errors.As(err, &ce) {
				t.Errorf("%s: the old CLI failed (%s) but Build returned %v", c.ID, c.Stderr, err)
				continue
			}
			if ce.Fix == "" {
				t.Errorf("%s: %s error without a fix", c.ID, ce.Code)
			}
		case c.ID == "admin.config.root-shortcut":
			if _, ok := RootShortcut("config"); ok {
				t.Errorf("config must not be routed to admin")
			}
			skipped = append(skipped, c.ID+": "+sentNothingCases[c.ID])
		default:
			inv, fl, err := ParseArgv(c.Family, splitArgv(t, c))
			switch {
			case err != nil:
				t.Errorf("%s: %v", c.ID, err)
			case fl.List || fl.Doc:
				// -ls, -d and no method send nothing.
			case sentNothingCases[c.ID] != "":
				if _, err := Build(inv, buildOpts("")); err == nil {
					t.Errorf("%s: want an error", c.ID)
				}
				skipped = append(skipped, c.ID+": "+sentNothingCases[c.ID])
			default:
				m, ok := Lookup(inv.Family, inv.Method)
				if !ok || m.Mapped {
					t.Errorf("%s: sent nothing in the old CLI; want an unmapped method", c.ID)
				}
				if _, err := Build(inv, buildOpts("")); err == nil {
					t.Errorf("%s: an unmapped method built", c.ID)
				}
				skipped = append(skipped, c.ID+": local-only method, unmapped")
			}
		}
	}

	for k, tl := range perMethod {
		f, name, _ := strings.Cut(k, " ")
		m, _ := Lookup(Family(f), name)
		switch {
		case m.Mapped && tl.matched != tl.cases:
			t.Errorf("%s is mapped but %d of %d cases differ:\n  %s", k, tl.cases-tl.matched, tl.cases, strings.Join(tl.diffs, "\n  "))
		case !m.Mapped && tl.matched == tl.cases:
			t.Errorf("%s is unmapped (%s) but all %d cases match: mark it mapped", k, m.Reason, tl.cases)
		}
	}

	var lines []string
	for _, f := range Families() {
		mapped, total := 0, 0
		var un []string
		for _, mi := range Methods(f) {
			total++
			if mi.Mapped {
				mapped++
				continue
			}
			m, _ := Lookup(f, mi.Name)
			un = append(un, mi.Name+" ("+m.Reason+")")
		}
		lines = append(lines, fmt.Sprintf("%s: %d of %d methods mapped; unmapped: %s", f, mapped, total, strings.Join(un, ", ")))
	}
	sort.Strings(skipped)
	t.Logf("compat summary:\n  %s\n  cases loaded: %d; compared (exit 0 with requests): %d, matched: %d; requests compared: %d\n  skipped:\n    %s",
		strings.Join(lines, "\n  "), len(cases), compared, matched, requests, strings.Join(skipped, "\n    "))
}

// TestTableMatchesMethodsJSON: the frozen table has exactly the methods -ls listed, in order,
// with the signature facts the trace recorded.
func TestTableMatchesMethodsJSON(t *testing.T) {
	data, err := os.ReadFile("../../../testdata/compat/methods.json")
	if err != nil {
		t.Fatal(err)
	}
	var mj struct {
		Families map[Family]struct {
			Listed  []string `json:"listed"`
			Methods map[string]struct {
				PrintedParams string         `json:"printed_params"`
				Args          []string       `json:"args"`
				Required      int            `json:"required"`
				Defaults      map[string]any `json:"defaults"`
				ListParams    []string       `json:"list_params"`
				RootShortcut  string         `json:"root_shortcut"`
			} `json:"methods"`
		} `json:"families"`
	}
	if err := json.Unmarshal(data, &mj); err != nil {
		t.Fatal(err)
	}
	listed := 0
	for _, f := range Families() {
		listed += len(mj.Families[f].Listed)
	}
	if len(table) != listed {
		t.Errorf("table has %d methods, methods.json lists %d", len(table), listed)
	}
	for _, f := range Families() {
		var names []string
		for _, mi := range Methods(f) {
			names = append(names, mi.Name)
		}
		if !slices.Equal(names, mj.Families[f].Listed) {
			t.Errorf("%s methods differ from methods.json's listed:\n got %v\nwant %v", f, names, mj.Families[f].Listed)
		}
		for _, mi := range Methods(f) {
			m, _ := Lookup(f, mi.Name)
			want := mj.Families[f].Methods[mi.Name]
			if mi.Params != want.PrintedParams {
				t.Errorf("%s %s: printed params %q, want %q", f, m.Name, mi.Params, want.PrintedParams)
			}
			if !slices.Equal(m.Args, want.Args) && len(m.Args)+len(want.Args) > 0 {
				t.Errorf("%s %s: args %v, want %v", f, m.Name, m.Args, want.Args)
			}
			if m.Required != want.Required {
				t.Errorf("%s %s: required %d, want %d", f, m.Name, m.Required, want.Required)
			}
			if len(m.Defaults) != len(want.Args)-want.Required {
				t.Errorf("%s %s: %d defaults, want %d", f, m.Name, len(m.Defaults), len(want.Args)-want.Required)
			}
			for i, d := range m.Defaults {
				wd := want.Defaults[want.Args[want.Required+i]]
				if n, ok := wd.(float64); ok {
					wd = pyInt(fmt.Sprint(int64(n))) // a JSON number default is a Python int
				}
				if !reflect.DeepEqual(d, wd) {
					t.Errorf("%s %s: default %d %v, want %v", f, m.Name, i, d, wd)
				}
			}
			if !slices.Equal(m.ListParams, want.ListParams) && len(m.ListParams)+len(want.ListParams) > 0 {
				t.Errorf("%s %s: list params %v, want %v", f, m.Name, m.ListParams, want.ListParams)
			}
			if (f == Admin || f == Uploader) && m.NotShortcut != (want.RootShortcut != string(f)) {
				t.Errorf("%s %s: root shortcut %q", f, m.Name, want.RootShortcut)
			}
			if !m.Mapped && m.Reason == "" {
				t.Errorf("%s %s: unmapped without a reason", f, m.Name)
			}
		}
	}
}
