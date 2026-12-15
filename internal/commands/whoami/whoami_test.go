package whoami

import (
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// A dummy key pair; none is real.
const testURL = "cloudinary://123456789012345:abcdefghijklmnopqrstuvwxyz1@demo"

// fakeAPI answers every request with status and body, and records the requests.
type fakeAPI struct {
	status int
	body   string
	reqs   []*http.Request
}

func (f *fakeAPI) Do(req *http.Request) (*http.Response, error) {
	f.reqs = append(f.reqs, req)
	return &http.Response{StatusCode: f.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(f.body))}, nil
}

func setup(env map[string]string, status int, body string) (*runctx.Context, *fakeAPI, func() string) {
	rc, stdout, stderr := runctx.NewTest("", env)
	api := &fakeAPI{status: status, body: body}
	rc.HTTP = api
	return rc, api, func() string { return stdout.String() + stderr.String() }
}

func TestRunChecks(t *testing.T) {
	rc, api, streams := setup(map[string]string{"CLOUDINARY_URL": testURL}, 200, `{"status":"ok"}`)
	res, err := (&Options{}).Run(rc, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != output.KindObject || res.Object.IDField != "cloud_name" || res.Object.ID() != "demo" {
		t.Fatalf("result %+v, want an object with ID cloud_name demo", res)
	}
	if !slices.Equal(res.Object.Names(), KeyFields()) {
		t.Errorf("fields %q, want %q", res.Object.Names(), KeyFields())
	}
	want := map[string]any{
		"api_key": "123456789012345", "api_secret": "****", "source": "env:CLOUDINARY_URL",
		"api_host": "https://api.cloudinary.com", "status": "ok",
	}
	for k, v := range want {
		if got, _ := res.Object.Get(k); got != v {
			t.Errorf("%s = %v, want %v", k, got, v)
		}
	}
	if res.Outcome != "Using demo from env:CLOUDINARY_URL; the service accepts these credentials." || len(res.Warnings) != 0 {
		t.Errorf("outcome %q, warnings %q", res.Outcome, res.Warnings)
	}
	if len(api.reqs) != 1 || api.reqs[0].URL.Path != "/v1_1/demo/ping" || api.reqs[0].Method != http.MethodGet {
		t.Errorf("requests %v, want one GET /v1_1/demo/ping", api.reqs)
	}
	if streams() != "" {
		t.Errorf("Run wrote to a stream: %q", streams())
	}
}

func TestRunNoCheckAndClaimURL(t *testing.T) {
	rc, api, _ := setup(map[string]string{"CLOUDINARY_URL": testURL + "?claim_url=https://example.test/claim/abc"}, 500, ``)
	res, err := (&Options{NoCheck: true}).Run(rc, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := res.Object.Get("status"); s != "not checked" || len(api.reqs) != 0 {
		t.Errorf("status %v, %d requests; want not checked and no request", s, len(api.reqs))
	}
	// claimed unknown: not known to be claimed, which the outcome says (cld cannot ask the
	// service), with how to record a claim.
	if c, _ := res.Object.Get("claimed"); c != ClaimedUnknown || res.Outcome != "Using demo from env:CLOUDINARY_URL; not checked. "+
		"It was created as a claimable cloud; cld cannot tell whether it has been claimed since." {
		t.Errorf("claimed %v outcome %q", c, res.Outcome)
	}
	// A claimable cloud's default view keeps its rows.
	if res.Text != nil {
		t.Errorf("text %q, want the record's rows", res.Text)
	}
	want := "This cloud was created unclaimed, and cld cannot tell whether it has been claimed since. If it has not, media is delivered only to the addresses it was created for (elsewhere a delivery URL answers 401 with x-cld-error: ACL deny) and the cloud is removed; cld init shows the claim link. If it has, add the query option claimed=true to its address (?claimed=true, or &claimed=true after other options) to record that and stop this warning."
	if !slices.Equal(res.Warnings, []string{want}) {
		t.Errorf("warnings %q, want %q", res.Warnings, want)
	}
}

func TestRunFailures(t *testing.T) {
	cases := []struct {
		name   string
		env    map[string]string
		status int
		code   clierr.Code
		fix    string
	}{
		{"401", map[string]string{"CLOUDINARY_URL": testURL}, 401, clierr.AuthInvalid,
			"Check the API key and secret for demo: cld whoami --no-check shows which credentials are in use."},
		{"403", map[string]string{"CLOUDINARY_URL": testURL}, 403, clierr.Forbidden, ""},
		{"no credentials", nil, 200, clierr.AuthMissing, ""},
		{"malformed", map[string]string{"CLOUDINARY_URL": "nonsense"}, 200, clierr.Usage, ""},
	}
	for _, c := range cases {
		rc, api, streams := setup(c.env, c.status, `{"error":{"message":"Invalid credentials"}}`)
		_, err := (&Options{}).Run(rc, nil)
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != c.code {
			t.Errorf("%s: error %v, want %s", c.name, err, c.code)
			continue
		}
		if c.fix != "" && e.Fix != c.fix {
			t.Errorf("%s: fix %q, want %q", c.name, e.Fix, c.fix)
		}
		if c.status == 401 && e.APIMessage != "Invalid credentials" {
			t.Errorf("%s: server message %q, want it kept", c.name, e.APIMessage)
		}
		if c.code == clierr.AuthMissing || c.code == clierr.Usage {
			if len(api.reqs) != 0 {
				t.Errorf("%s: %d requests, want none", c.name, len(api.reqs))
			}
		}
		if streams() != "" {
			t.Errorf("%s: Run wrote to a stream: %q", c.name, streams())
		}
	}
}

func TestHostOnly(t *testing.T) {
	for in, want := range map[string]string{
		"https://api.cloudinary.com":          "https://api.cloudinary.com",
		"https://u:p@api-eu.cloudinary.com?x": "https://api-eu.cloudinary.com",
		"not a url":                           "not a url",
		"user:pass@api.example.test":          "api.example.test",
		"user:pass@api.example.test/v?x#y":    "api.example.test/v",
	} {
		if got := hostOnly(in); got != want {
			t.Errorf("hostOnly(%q) = %q, want %q", in, got, want)
		}
	}
}

// A plain API-key configuration is not a claimable cloud: the default view leaves out the empty
// claimed, expires_at and claim_url rows; the record (--json and the other machine modes, and
// --fields) keeps them, empty, as the contract documents the object. No outcome sentence about
// claims.
func TestPlainKeyHidesClaimRowsInText(t *testing.T) {
	rc, _, _ := setup(map[string]string{"CLOUDINARY_URL": testURL}, 500, ``)
	res, err := (&Options{NoCheck: true}).Run(rc, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.Object.Names(), KeyFields()) {
		t.Errorf("record fields %v, want %v", res.Object.Names(), KeyFields())
	}
	want := "cloud_name: demo\napi_key: 123456789012345\napi_secret: ****\nsource: env:CLOUDINARY_URL\napi_host: https://api.cloudinary.com\nstatus: not checked\n"
	if string(res.Text) != want || !res.TextDefaultOnly {
		t.Errorf("text %q, want %q", res.Text, want)
	}
	if res.Outcome != "Using demo from env:CLOUDINARY_URL; not checked." {
		t.Errorf("outcome %q", res.Outcome)
	}
}

// claimed has three values: true for a recorded claim, unknown for a claimable cloud with no
// record of a claim (cld cannot ask the service), and empty for credentials that are not a
// claimable cloud. Never false: nothing says a cloud is unclaimed.
func TestClaimedValues(t *testing.T) {
	for _, c := range []struct {
		name, query string
		want        any
		outcome     string
		warns       bool
	}{
		{"plain key", "", nil, "", false},
		{"claimable", "?claimable=true", ClaimedUnknown, "cld cannot tell whether it has been claimed since", true},
		{"old CLI's claim link", "?claim_url=https://example.test/claim", ClaimedUnknown, "cld cannot tell", true},
		{"expiry only", "?expires_at=2099-01-01T00:00:00Z", ClaimedUnknown, "cld cannot tell", true},
		{"recorded", "?claimable=true&claimed=true&expires_at=2099-01-01T00:00:00Z", true, "", false},
		{"recorded, old CLI's link", "?claim_url=https://example.test/claim&claimed=true", true, "", false},
		{"expired, not recorded", "?claimable=true&expires_at=2000-01-01T00:00:00Z", ClaimedUnknown, "cld cannot tell", true},
	} {
		rc, _, _ := setup(map[string]string{"CLOUDINARY_URL": testURL + c.query}, 500, ``)
		res, err := (&Options{NoCheck: true}).Run(rc, nil)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got, _ := res.Object.Get("claimed"); got != c.want {
			t.Errorf("%s: claimed %#v, want %#v", c.name, got, c.want)
		}
		if got, _ := res.Object.Get("claimed"); got == false {
			t.Errorf("%s: claimed is false", c.name)
		}
		if (c.outcome == "") == strings.Contains(res.Outcome, "claimed since") || !strings.Contains(res.Outcome, c.outcome) {
			t.Errorf("%s: outcome %q", c.name, res.Outcome)
		}
		if got, _ := res.Object.Get("expires_at"); c.want == true && got != "" {
			t.Errorf("%s: expires_at %v beside a recorded claim", c.name, got)
		}
		if c.warns != (len(res.Warnings) == 1) {
			t.Errorf("%s: warnings %q", c.name, res.Warnings)
		}
	}
}

// The help says how to test claimed: unknown is a string, which jq reads as true.
func TestHelpSaysHowToTestClaimed(t *testing.T) {
	if !strings.Contains(strings.Join(strings.Fields(Long), " "), "test it with == true") {
		t.Errorf("Long: %q", Long)
	}
}
