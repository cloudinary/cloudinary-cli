package cli

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// thirdPartyToken is a dummy secret-valued parameter: a token for a third-party add-on.
const thirdPartyToken = "tok_THIRDPARTYSECRET"

// sampleJPG is the test image, from the package directory.
var sampleJPG = filepath.Join("..", "..", "testdata", "assets", "sample.jpg")

// keepBody is a respond function that keeps a copy of each request (body included, so it can
// be parsed after the run) and answers with status and body.
func keepBody(t *testing.T, kept *[]*http.Request, status int, body string) func(*http.Request) (*http.Response, error) {
	return func(req *http.Request) (*http.Response, error) {
		r := req.Clone(context.Background())
		if req.Body != nil {
			data, err := io.ReadAll(req.Body)
			if err != nil {
				t.Errorf("reading the body: %v", err)
			}
			r.Body = io.NopCloser(bytes.NewReader(data))
		}
		*kept = append(*kept, r)
		return jsonResponse(req, status, body), nil
	}
}

// noToken fails when the token is on either stream.
func noToken(t *testing.T, where string, got result, token string) {
	t.Helper()
	if strings.Contains(got.stdout, token) || strings.Contains(got.stderr, token) {
		t.Errorf("%s: the token is shown: stdout %q, stderr %q", where, got.stdout, got.stderr)
	}
}

// TestSecretParamsMaskedInAPI: a parameter whose name looks like a secret (spec edge case: a
// token for a third-party add-on) is **** in a dry run in every output mode, in an error that
// echoes it and in a next-action line, and is still sent and signed unchanged.
func TestSecretParamsMaskedInAPI(t *testing.T) {
	t.Parallel()
	upload := []string{"api", "upload", "upload", "--resource-type", "image", "--file", sampleJPG, "--access-token", thirdPartyToken}
	for _, mode := range [][]string{{"--json"}, nil, {"--jq", "."}, {"--quiet"}} {
		args := append(append(append([]string{}, upload...), "--dry-run"), mode...)
		got, api := apiRun(nil, noRequest(t), args...)
		if got.code != 0 || len(api.requests()) != 0 {
			t.Errorf("%q: exit %d, stderr %q", args, got.code, got.stderr)
		}
		noToken(t, strings.Join(mode, " "), got, thirdPartyToken)
		if mode == nil && !strings.Contains(got.stdout, `"access_token":"****"`) {
			t.Errorf("dry run: stdout %q", got.stdout)
		}
	}

	// Sent unchanged and in the signature.
	var kept []*http.Request
	got, _ := apiRun(nil, keepBody(t, &kept, 200, `{"public_id":"sample"}`), upload...)
	if got.code != 0 || len(kept) != 1 {
		t.Fatalf("exit %d, stderr %q", got.code, got.stderr)
	}
	if err := kept[0].ParseMultipartForm(1 << 20); err != nil {
		t.Fatal(err)
	}
	checkSignature(t, kept[0].MultipartForm.Value, map[string]string{"access_token": thirdPartyToken})

	// An error whose server message echoes the value, in both modes; an unknown parameter.
	for _, mode := range [][]string{{"--json"}, nil} {
		kept = nil
		echo := `{"error":{"message":"Invalid token ` + thirdPartyToken + `"}}`
		args := append([]string{"api", "usage", "get-usage", "--partner-token", thirdPartyToken, "--allow-unknown"}, mode...)
		got, _ = apiRun(nil, keepBody(t, &kept, 400, echo), args...)
		if got.code == 0 || len(kept) != 1 || kept[0].URL.Query().Get("partner_token") != thirdPartyToken {
			t.Fatalf("%q: exit %d, sent %v, stderr %q", args, got.code, kept, got.stderr)
		}
		noToken(t, "400 echo", got, thirdPartyToken)
	}

	// The next-action line masks the value itself, also one too short for the run's masking.
	const short = "tok_abc"
	got, _ = apiRun(nil, listPages(t), "api", "assets", "list-images", "--auth-token", short, "--allow-unknown", "--json")
	if got.code != 0 {
		t.Fatalf("list: exit %d, stderr %q", got.code, got.stderr)
	}
	summary := got.stderr[strings.LastIndex(strings.TrimSuffix(got.stderr, "\n"), "\n")+1:]
	if !strings.Contains(summary, "--auth-token=****") || strings.Contains(summary, short) {
		t.Errorf("next action: %q", summary)
	}
}

// TestSecretParamsMaskedInOldGrammar: an old method that forwards its parameters as they are
// (call_metadata_rules_api) masks a secret-named one in the JSON body of a dry run and in an
// error that echoes it from the query, and sends it unchanged.
func TestSecretParamsMaskedInOldGrammar(t *testing.T) {
	t.Parallel()
	got, _ := compatRun(t, nil, noRequest(t), "admin", "call_metadata_rules_api", "post", "[]",
		`{"api_token":"`+thirdPartyToken+`","name":"n"}`, "--dry-run", "--json")
	if got.code != 0 || !strings.Contains(got.stdout, `"api_token":"****"`) {
		t.Errorf("dry run: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	noToken(t, "old dry run", got, thirdPartyToken)

	var kept []*http.Request
	echo := `{"error":{"message":"Invalid token ` + thirdPartyToken + `"}}`
	got, _ = compatRun(t, nil, keepBody(t, &kept, 400, echo), "admin", "call_metadata_rules_api", "get", "[]",
		`{"api_token":"`+thirdPartyToken+`"}`)
	if got.code == 0 || len(kept) != 1 || kept[0].URL.Query().Get("api_token") != thirdPartyToken {
		t.Fatalf("exit %d, sent %v, stderr %q", got.code, kept, got.stderr)
	}
	noToken(t, "old 400 echo", got, thirdPartyToken)
}

// TestSecretParamsMaskedInUpload: cld upload --param some_token=... is masked in a dry run and
// sent and signed unchanged.
func TestSecretParamsMaskedInUpload(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "a.jpg")
	if err := os.WriteFile(file, []byte("\xff\xd8jpeg"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range [][]string{{"--json"}, nil} {
		args := append([]string{"upload", file, "--param", "some_token=" + thirdPartyToken, "--dry-run"}, mode...)
		got, api := apiRun(nil, noRequest(t), args...)
		if got.code != 0 || len(api.requests()) != 0 {
			t.Errorf("%q: exit %d, stderr %q", args, got.code, got.stderr)
		}
		noToken(t, "upload dry run", got, thirdPartyToken)
	}
	var kept []*http.Request
	rc, _ := apiCtx(nil, keepBody(t, &kept, 200, `{"public_id":"a","existing":false}`))
	rc.Now = func() time.Time { return apiFixedNow }
	got := runWith(context.Background(), rc, []string{"upload", file, "--param", "some_token=" + thirdPartyToken, "--json"})
	if got.code != 0 || len(kept) != 1 {
		t.Fatalf("exit %d, stderr %q", got.code, got.stderr)
	}
	if err := kept[0].ParseMultipartForm(1 << 20); err != nil {
		t.Fatal(err)
	}
	checkSignature(t, kept[0].MultipartForm.Value, map[string]string{"some_token": thirdPartyToken})
}
