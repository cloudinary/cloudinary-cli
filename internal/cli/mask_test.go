package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/debugcmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	nt "github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/notifytest"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// Fake credentials for the masking tests. None is real; each is long enough not to occur by
// chance in other output.
const (
	maskEnvURLSecret = "fakeMASKurlSECRET0011"
	maskEnvURL       = "cloudinary://222222222222222:" + maskEnvURLSecret + "@democloud"
	maskAPISecret    = "fakeMASKapiSECRET0012"
	// plantedURLSecret is the secret part of debugcmd.PlantedURL.
	plantedURLSecret = "PLANTEDurlSECRETnotREAL99"
)

// maskEnv is the environment of the masking runs: both secret variables set to fake values.
var maskEnv = map[string]string{"CLOUDINARY_URL": maskEnvURL, "CLOUDINARY_API_SECRET": maskAPISecret}

// plantedValues are the values `--emit-secret` places in its output, in maskEnv; none may
// reach either stream.
var plantedValues = []string{
	debugcmd.PlantedSecret, debugcmd.PlantedURL, plantedURLSecret,
	maskEnvURL, maskEnvURLSecret, maskAPISecret,
}

// leaked returns the planted values found in got's stdout or stderr.
func leaked(got result) []string {
	var found []string
	for _, v := range plantedValues {
		if strings.Contains(got.stdout, v) || strings.Contains(got.stderr, v) {
			found = append(found, v)
		}
	}
	return found
}

// emitSecretRun runs `cld debug contract --emit-secret` with args in maskEnv.
func emitSecretRun(args ...string) result {
	rc, _, _ := runctx.NewTest("", maskEnv)
	return runWith(context.Background(), rc, debugArgs(append([]string{"--emit-secret"}, args...)...))
}

func TestMaskEmitSecretEveryMode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		args    []string
		code    int
		masked  string // must appear: proof the value was there and was masked
		summary bool   // stderr ends with the summary line
	}{
		{"table", nil, 0, "secret-****", false},
		{"json", []string{"--json"}, 0, `"id":"secret-****"`, true},
		{"ndjson", []string{"--ndjson"}, 0, `"id":"secret-****"`, false},
		{"ids", []string{"-q"}, 0, "secret-****\n", false},
		{"null", []string{"-0"}, 0, "secret-****\x00", false},
		{"jq", []string{"--jq", ".[3]"}, 0, `"name":"cloudinary://****@democloud"`, true},
		{"fields", []string{"--fields", "note,id"}, 0, "secret ****, URL cloudinary://****@democloud", false},
		{"fields json", []string{"--fields", "note", "--json"}, 0, "CLOUDINARY_URL ****", true},
		{"quiet", []string{"--quiet"}, 0, "secret-****", false},
		{"json quiet", []string{"--json", "--quiet"}, 0, "secret-****", false},
		{"fail text", []string{"--fail", "API"}, 6, "Simulated API failure (secret ****", false},
		{"fail json", []string{"--fail", "API", "--json"}, 6, "CLOUDINARY_API_SECRET ****", true},
		{"fail http json", []string{"--fail", "NOT_FOUND", "--http-status", "404", "--json"}, 4, `"api_message":"Simulated server message. (secret ****`, true},
		{"batch text", []string{"--batch", "3", "--fail-items", "1"}, 11, "Simulated item failure: secret ****", false},
		{"batch json", []string{"--batch", "3", "--fail-items", "1", "--json"}, 11, "its secret ****", true},
	}
	for _, c := range cases {
		got := emitSecretRun(c.args...)
		where := fmt.Sprintf("%s (%q)", c.name, c.args)
		if got.code != c.code {
			t.Errorf("%s: exit %d, want %d; stderr %q", where, got.code, c.code, got.stderr)
		}
		if l := leaked(got); l != nil {
			t.Errorf("%s: leaked %q\nstdout %q\nstderr %q", where, l, got.stdout, got.stderr)
		}
		if !strings.Contains(got.stdout+got.stderr, c.masked) {
			t.Errorf("%s: %q missing\nstdout %q\nstderr %q", where, c.masked, got.stdout, got.stderr)
		}
		if c.summary {
			lines := strings.Split(strings.TrimSuffix(got.stderr, "\n"), "\n")
			if err := checkSummaryLine(lines[len(lines)-1]); err != nil {
				t.Errorf("%s: masked summary line breaks the schema: %v\n%q", where, err, got.stderr)
			}
		}
	}
}

// TestMaskEnvSecretOnItsOwn checks the runner registers the variables' values, not only the
// cloudinary:// rule: each value, and the URL's secret part on its own, is masked where no URL
// surrounds it.
func TestMaskEnvSecretOnItsOwn(t *testing.T) {
	t.Parallel()
	text := "url " + maskEnvURL + " part " + maskEnvURLSecret + " api " + maskAPISecret + "."
	echo := func() *cobra.Command {
		res := output.Object(output.NewRecord("v", output.Field{Name: "v", Value: maskEnvURLSecret + " " + maskAPISecret}))
		res.Outcome = text
		return returning("echo", res, nil)
	}
	rc, _, _ := runctx.NewTest("", maskEnv)
	got := runWith(context.Background(), rc, []string{"echo"}, echo())
	check(t, "env secrets", got, result{stdout: "v: **** ****\n", stderr: "url **** part **** api ****.\n"})

	// Surrounding spaces in a variable do not stop its value being masked.
	rc, _, _ = runctx.NewTest("", map[string]string{"CLOUDINARY_API_SECRET": " " + maskAPISecret + "\n"})
	got = runWith(context.Background(), rc, []string{"echo"}, echo())
	if strings.Contains(got.stdout+got.stderr, maskAPISecret) {
		t.Errorf("padded CLOUDINARY_API_SECRET leaked: %q %q", got.stdout, got.stderr)
	}
}

// The warnings for a secret too short to mask (F6).
const (
	shortAPISecretWarning = "CLOUDINARY_API_SECRET is shorter than 8 characters, so it is not masked in output."
	shortURLSecretWarning = "The secret in CLOUDINARY_URL is shorter than 8 characters, so it is not masked where it appears on its own."
)

// TestMaskShortSecretWarning checks a set secret too short to mask adds one warning naming
// the variable, never the value: where warnings go (text and the summary line), on success
// and on failure, never on stdout and not with --quiet; and none at 8 bytes or when unset.
func TestMaskShortSecretWarning(t *testing.T) {
	t.Parallel()
	const short = "zq7byte" // 7 bytes
	cases := []struct {
		name string
		env  map[string]string
		want []string
	}{
		{"unset", nil, nil},
		{"empty", map[string]string{"CLOUDINARY_API_SECRET": ""}, nil},
		{"8 bytes", map[string]string{"CLOUDINARY_API_SECRET": "zq8bytes"}, nil},
		{"7 bytes", map[string]string{"CLOUDINARY_API_SECRET": short}, []string{shortAPISecretWarning}},
		{"7 bytes padded", map[string]string{"CLOUDINARY_API_SECRET": "  " + short + "  "}, []string{shortAPISecretWarning}},
		{"URL, 8-byte secret", map[string]string{"CLOUDINARY_URL": "cloudinary://key:zq8bytes@cloud"}, nil},
		{"URL, 7-byte secret", map[string]string{"CLOUDINARY_URL": "cloudinary://key:" + short + "@cloud"}, []string{shortURLSecretWarning}},
		{"URL without a secret", map[string]string{"CLOUDINARY_URL": "cloudinary://democloud"}, nil},
		{"both", map[string]string{"CLOUDINARY_URL": "cloudinary://key:abc@cloud", "CLOUDINARY_API_SECRET": "abc"},
			[]string{shortURLSecretWarning, shortAPISecretWarning}},
	}
	for _, c := range cases {
		for _, run := range []struct {
			args []string
			code int
		}{
			{debugArgs(), 0}, {debugArgs("--json"), 0},
			{debugArgs("--fail", "NOT_FOUND"), 4}, {debugArgs("--fail", "NOT_FOUND", "--json"), 4},
			{debugArgs("--quiet"), 0}, {debugArgs("--fail", "NOT_FOUND", "--quiet"), 4},
		} {
			where := fmt.Sprintf("%s %q", c.name, run.args)
			want := runArgs(run.args) // the run without the variables
			rc, _, _ := runctx.NewTest("", c.env)
			got := runWith(context.Background(), rc, run.args)
			if got.stdout != want.stdout || got.code != run.code {
				t.Errorf("%s: stdout %q, exit %d; want %q, %d", where, got.stdout, got.code, want.stdout, run.code)
			}
			if strings.Contains(got.stdout, "shorter than") {
				t.Errorf("%s: the warning is on stdout", where)
			}
			if c.env["CLOUDINARY_API_SECRET"] != "" && strings.Contains(got.stderr, strings.TrimSpace(c.env["CLOUDINARY_API_SECRET"])) {
				t.Errorf("%s: the value is in the warning: %q", where, got.stderr)
			}
			switch {
			case slices.Contains(run.args, "--quiet") || c.want == nil:
				if got.stderr != want.stderr {
					t.Errorf("%s: stderr %q, want %q", where, got.stderr, want.stderr)
				}
			case slices.Contains(run.args, "--json"):
				if err := checkSummaryLine(strings.TrimSuffix(got.stderr, "\n")); err != nil {
					t.Errorf("%s: summary line: %v", where, err)
				}
				var line struct {
					Warnings []string `json:"warnings"`
				}
				if err := json.Unmarshal([]byte(got.stderr), &line); err != nil || !slices.Equal(line.Warnings, c.want) {
					t.Errorf("%s: warnings %q (%v), want %q", where, line.Warnings, err, c.want)
				}
			default:
				var lines string
				for _, w := range c.want {
					lines += "Warning: " + w + "\n"
				}
				// The text after the outcome or the error, before any other hint.
				if !strings.HasSuffix(got.stderr, lines) || got.stderr != want.stderr+lines {
					t.Errorf("%s: stderr %q, want %q", where, got.stderr, want.stderr+lines)
				}
			}
		}
	}
}

// TestMaskShortValueNotRegistered checks the runner registers no value shorter than
// minSecretLen bytes: a short CLOUDINARY_API_SECRET leaves every --json run, failing or not,
// exactly as it is without the variable apart from the warning that says so, so the summary
// line stays valid JSON (a value of 1 used to turn "exit_code":1 into "exit_code":****).
func TestMaskShortValueNotRegistered(t *testing.T) {
	t.Parallel()
	runs := [][]string{
		debugArgs("--fail", "INTERNAL", "--json"),
		debugArgs("--fail", "API", "--json"),
		debugArgs("--json"),
		{"errors", "--json"},
	}
	// "INTERNA" is 7 bytes and occurs in the output, inside INTERNAL.
	for _, value := range []string{"1", "zq", "INTERNA", " 1234567 "} {
		for _, args := range runs {
			where := fmt.Sprintf("CLOUDINARY_API_SECRET=%q %q", value, args)
			want := runArgs(args)
			rc, _, _ := runctx.NewTest("", map[string]string{"CLOUDINARY_API_SECRET": value})
			got := runWith(context.Background(), rc, args)
			if got.stdout != want.stdout || got.code != want.code {
				t.Errorf("%s: stdout %q, exit %d; want %q, %d", where, got.stdout, got.code, want.stdout, want.code)
			}
			lines := strings.Split(strings.TrimSuffix(got.stderr, "\n"), "\n")
			if err := checkSummaryLine(lines[len(lines)-1]); err != nil {
				t.Errorf("%s: summary line: %v\n%q", where, err, got.stderr)
			}
			// The summary line is the one without the variable, plus the warning.
			var gotLine, wantLine map[string]any
			if json.Unmarshal([]byte(got.stderr), &gotLine) != nil || json.Unmarshal([]byte(want.stderr), &wantLine) != nil {
				t.Fatalf("%s: stderr is not one summary line: %q, %q", where, got.stderr, want.stderr)
			}
			if w := gotLine["warnings"]; !reflect.DeepEqual(w, []any{shortAPISecretWarning}) {
				t.Errorf("%s: warnings %v, want only %q", where, w, shortAPISecretWarning)
			}
			delete(gotLine, "warnings")
			if !reflect.DeepEqual(gotLine, wantLine) {
				t.Errorf("%s: summary line %q, want %q plus the warning", where, got.stderr, want.stderr)
			}
		}
	}
}

// TestMaskShortValueBoundary checks a value of exactly minSecretLen bytes is masked, and one
// byte less is not.
func TestMaskShortValueBoundary(t *testing.T) {
	t.Parallel()
	const eight, seven = "zq8bytes", "zq7byte"
	if len(eight) != minSecretLen || len(seven) != minSecretLen-1 {
		t.Fatalf("test values: %d and %d bytes", len(eight), len(seven))
	}
	res := output.Object(output.NewRecord("v", output.Field{Name: "v", Value: eight + " " + seven}))
	for _, c := range []struct{ value, want, stderr string }{
		{eight, "v: **** " + seven + "\n", ""},
		{seven, "v: " + eight + " " + seven + "\n", "Warning: " + shortAPISecretWarning + "\n"},
	} {
		rc, _, _ := runctx.NewTest("", map[string]string{"CLOUDINARY_API_SECRET": c.value})
		got := runWith(context.Background(), rc, []string{"short"}, returning("short", res, nil))
		check(t, "CLOUDINARY_API_SECRET="+c.value, got, result{stdout: c.want, stderr: c.stderr})
	}
}

// TestMaskShortURLSecret checks a short secret inside CLOUDINARY_URL is still masked wherever
// a URL carries it: the whole value is long enough to be registered, and the cloudinary://
// rule masks the credential part of any other URL, though "abc" is not registered on its own.
func TestMaskShortURLSecret(t *testing.T) {
	t.Parallel()
	const url, other = "cloudinary://key:abc@cloud", "cloudinary://key:abc@othercloud"
	res := output.Object(output.NewRecord("v", output.Field{Name: "v", Value: url + " " + other}))
	res.Outcome = "Used " + url + "; abc on its own."
	rc, _, _ := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": url})
	got := runWith(context.Background(), rc, []string{"u"}, returning("u", res, nil))
	check(t, "short URL secret", got, result{
		stdout: "v: **** cloudinary://****@othercloud\n",
		stderr: "Used ****; abc on its own.\nWarning: " + shortURLSecretWarning + "\n",
	})
}

// TestMaskShortDeclaredSecret checks DeclareSecret goes through the same minimum: a 7-byte
// value is not masked, an 8-byte one is.
func TestMaskShortDeclaredSecret(t *testing.T) {
	t.Parallel()
	declaring := func(secret string) *cobra.Command {
		return command("declare", "Declares a secret.", func(rc *runctx.Context, _ []string) (output.Result, error) {
			rc.DeclareSecret(secret)
			return output.Object(output.NewRecord("v", output.Field{Name: "v", Value: "token " + secret})), nil
		})
	}
	check(t, "7 bytes", runArgs([]string{"declare"}, declaring("tok7byt")), result{stdout: "v: token tok7byt\n"})
	check(t, "8 bytes", runArgs([]string{"declare"}, declaring("tok8byte")), result{stdout: "v: token ****\n"})
}

// TestMaskRegistryIsPerRun runs two commands that each declare a different secret and print
// both: each run masks only its own, so nothing registered in one run carries to the next.
func TestMaskRegistryIsPerRun(t *testing.T) {
	t.Parallel()
	const one, two = "fakeDECLAREDone0001", "fakeDECLAREDtwo0002"
	declaring := func(secret string) *cobra.Command {
		return command("declare", "Declares a secret.", func(rc *runctx.Context, _ []string) (output.Result, error) {
			rc.DeclareSecret(secret)
			res := output.Object(output.NewRecord("v", output.Field{Name: "v", Value: one + " " + two}))
			res.Warnings = []string{"saw " + one + " and " + two}
			return res, nil
		})
	}
	for _, c := range []struct {
		secret, kept string
		want         result
	}{
		{one, two, result{stdout: "v: **** " + two + "\n", stderr: "Warning: saw **** and " + two + "\n"}},
		{two, one, result{stdout: "v: " + one + " ****\n", stderr: "Warning: saw " + one + " and ****\n"}},
	} {
		rc, _, _ := runctx.NewTest("", nil)
		check(t, "declared "+c.secret, runWith(context.Background(), rc, []string{"declare"}, declaring(c.secret)), c.want)
		if rc.SecretSink != nil {
			t.Error("the runner set the caller's SecretSink")
		}
	}

	// Environment secrets are per run too.
	echo := output.Object(output.NewRecord("v", output.Field{Name: "v", Value: maskAPISecret}))
	rc, _, _ := runctx.NewTest("", maskEnv)
	check(t, "with env", runWith(context.Background(), rc, []string{"e"}, returning("e", echo, nil)), result{stdout: "v: ****\n"})
	check(t, "without env", runArgs([]string{"e"}, returning("e", echo, nil)), result{stdout: "v: " + maskAPISecret + "\n"})
}

// TestMaskDeclaredBeforeFailure checks a secret declared by a command that then fails is masked
// in the error text and the summary line.
func TestMaskDeclaredBeforeFailure(t *testing.T) {
	t.Parallel()
	const secret = "fakeDECLAREDfail0003"
	failing := func() *cobra.Command {
		return command("boom", "Fails.", func(rc *runctx.Context, _ []string) (output.Result, error) {
			rc.DeclareSecret(secret)
			return output.Result{}, usageError("Bad token "+secret+".", "Pass a token other than "+secret+".")
		})
	}
	check(t, "text", runArgs([]string{"boom"}, failing()), result{
		stderr: "Bad token ****.\nCode: USAGE\nFix: Pass a token other than ****.\n", code: 2,
	})
	got := runArgs([]string{"boom", "--json"}, failing())
	check(t, "json", got, result{
		stderr: `{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":"Bad token ****.","fix":"Pass a token other than ****."}}` + "\n",
		code:   2,
	})
	if err := checkSummaryLine(strings.TrimSuffix(got.stderr, "\n")); err != nil {
		t.Error(err)
	}
}

// jsonEscaped is s as it appears inside a JSON string: quoted by encoding/json without HTML
// escaping, quotes removed.
func jsonEscaped(s string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		panic(err)
	}
	return strings.TrimSuffix(strings.TrimPrefix(strings.TrimSuffix(b.String(), "\n"), `"`), `"`)
}

// secretForms are the ways secret can be written out: as is, JSON-escaped once (a JSON
// string), twice (a JSON string holding JSON, as --jq tostring gives) and HTML-escaped as
// encoding/json does by default, and flattened as a table cell (tabs and line breaks as
// spaces). Duplicates are dropped.
func secretForms(secret string) []string {
	html, _ := json.Marshal(secret)
	flat := strings.NewReplacer("\n", " ", "\r", " ", "\t", " ").Replace(secret)
	forms := []string{secret, jsonEscaped(secret), jsonEscaped(jsonEscaped(secret)), strings.Trim(string(html), `"`), flat}
	slices.Sort(forms)
	return slices.Compact(forms)
}

// TestMaskTableAlignedOnMaskedText checks a table is laid out on the masked values: each
// column is as wide as its widest masked cell, so rows line up and the width does not give
// away a secret's length.
func TestMaskTableAlignedOnMaskedText(t *testing.T) {
	t.Parallel()
	const note = "secret ****, URL cloudinary://****@democloud, CLOUDINARY_URL ****, its secret ****, CLOUDINARY_API_SECRET ****"
	table := "" +
		"ID           NAME                         SIZE  NOTE\n" +
		"rec-1        alpha                        42    plain\n" +
		"rec-2        beta                         7     <&> tag\n" +
		"rec-3        gamma                        1234  café\n" +
		"secret-****  cloudinary://****@democloud  0     " + note + "\n"
	pad := func(s string) string { return s + strings.Repeat(" ", len(note)+2-len(s)) }
	fields := "" +
		pad("NOTE") + "ID\n" +
		pad("plain") + "rec-1\n" +
		pad("<&> tag") + "rec-2\n" +
		pad("café") + strings.Repeat(" ", 1) + "rec-3\n" + // é is two bytes, one column
		note + "  secret-****\n"
	check := func(name string, got result, want string) {
		t.Helper()
		if got.code != 0 || got.stdout != want {
			t.Errorf("%s: exit %d\n got %q\nwant %q", name, got.code, got.stdout, want)
		}
	}
	check("table", emitSecretRun(), table)
	check("--fields note,id", emitSecretRun("--fields", "note,id"), fields)

	// Secrets of different lengths give the same bytes.
	for _, env := range []map[string]string{
		{"CLOUDINARY_URL": "cloudinary://1:shortSEC@democloud", "CLOUDINARY_API_SECRET": "short8by"},
		{"CLOUDINARY_URL": "cloudinary://123456789012345:aMuchLongerFakeURLsecretValue0000000000@democloud",
			"CLOUDINARY_API_SECRET": "aMuchLongerFakeAPIsecretValueThan8Bytes0000000000"},
	} {
		for _, args := range [][]string{nil, {"--fields", "note,id"}} {
			rc, _, _ := runctx.NewTest("", env)
			got := runWith(context.Background(), rc, debugArgs(append([]string{"--emit-secret"}, args...)...))
			want := table
			if args != nil {
				want = fields
			}
			check(fmt.Sprintf("%q %q", env, args), got, want)
		}
	}
}

// Declared secrets that JSON escapes or that are not ASCII. Fake, 8 bytes or more.
var trickySecrets = []string{
	"tok\"en\\with\x01ctl8",
	"quote\"only\"secret",
	"tab\tand\nnewline00",
	"sécrétValeur✓0001",
	"lt<amp&gt>secret01",
}

// leakyCommands returns test commands that declare secret and then carry it in a record
// value and ID, a nested value, the hints and outcome (leaky), in a failure's message, fix
// and server message (leakyfail), and in a batch item's ID and error (leakybatch).
func leakyCommands(secret string) []*cobra.Command {
	ok := command("leaky", "Declares a secret and returns it.", func(rc *runctx.Context, _ []string) (output.Result, error) {
		rc.DeclareSecret(secret)
		res := output.List(
			output.NewRecord("id",
				output.Field{Name: "id", Value: "rec-" + secret},
				output.Field{Name: "note", Value: "note " + secret},
				output.Field{Name: "tags", Value: []any{"t-" + secret, map[string]any{"k": secret}}},
			),
			output.NewRecord("id",
				output.Field{Name: "id", Value: "rec-2"},
				output.Field{Name: "note", Value: "plain"},
				output.Field{Name: "tags", Value: []string{"x"}},
			),
		)
		res.Outcome = "Got " + secret + "."
		res.Warnings = []string{"warn " + secret}
		res.Tips = []string{"tip " + secret}
		res.NextActions = []output.NextAction{{Command: "cld x " + secret, Kind: output.ActionRun, Description: "desc " + secret}}
		return res, nil
	})
	fail := command("leakyfail", "Declares a secret and fails with it.", func(rc *runctx.Context, _ []string) (output.Result, error) {
		rc.DeclareSecret(secret)
		e := clierr.FromHTTP(404, "server says "+secret, nil)
		e.Message = "Bad token " + secret + "."
		e.Fix = "Replace " + secret + "."
		return output.Result{}, e
	})
	batch := command("leakybatch", "Declares a secret and fails one item with it.", func(rc *runctx.Context, _ []string) (output.Result, error) {
		rc.DeclareSecret(secret)
		res := output.Batch(
			output.ItemOutcome{ID: "item-" + secret, OK: true},
			output.ItemOutcome{ID: "item-2", OK: false, Error: &output.ItemError{Code: "NOT_FOUND", Message: "lost " + secret}},
		)
		res.Warnings = []string{"warn " + secret}
		return res, nil
	})
	return []*cobra.Command{ok, fail, batch}
}

// TestMaskEscapedSecret checks a declared secret that JSON escapes, or that is not ASCII, is
// masked in every output mode and on both streams: neither its raw nor any escaped form
// appears, the summary line stays valid, and --jq cannot pull it out.
func TestMaskEscapedSecret(t *testing.T) {
	t.Parallel()
	modes := [][]string{
		nil, {"--json"}, {"--ndjson"}, {"-q"}, {"-0"}, {"--jq", ".[].note"}, {"--jq", "tostring"},
		{"--jq", ".[0].tags"}, {"--fields", "note,id"}, {"--fields", "note", "--json"},
		{"--quiet"}, {"--json", "--quiet"},
	}
	failModes := [][]string{nil, {"--json"}, {"--quiet"}, {"--json", "--quiet"}}
	type run struct {
		args []string
		code int
	}
	var runs []run
	for _, m := range modes {
		runs = append(runs, run{append([]string{"leaky"}, m...), 0})
	}
	for _, m := range failModes {
		runs = append(runs, run{append([]string{"leakyfail"}, m...), 4})
	}
	for _, m := range append(failModes, []string{"--ndjson"}, []string{"-q"}, []string{"--jq", "tostring"}) {
		runs = append(runs, run{append([]string{"leakybatch"}, m...), 11})
	}
	for _, secret := range trickySecrets {
		forms := secretForms(secret)
		for _, r := range runs {
			where := fmt.Sprintf("secret %q, %q", secret, r.args)
			got := runArgs(r.args, leakyCommands(secret)...)
			if got.code != r.code {
				t.Errorf("%s: exit %d, want %d; stderr %q", where, got.code, r.code, got.stderr)
			}
			for _, f := range forms {
				if strings.Contains(got.stdout, f) || strings.Contains(got.stderr, f) {
					t.Errorf("%s: %q leaked\nstdout %q\nstderr %q", where, f, got.stdout, got.stderr)
				}
			}
			if !strings.Contains(got.stdout+got.stderr, "****") && got.stdout+got.stderr != "" {
				t.Errorf("%s: nothing masked: stdout %q, stderr %q", where, got.stdout, got.stderr)
			}
			if slices.Contains(r.args, "--json") && !slices.Contains(r.args, "--quiet") {
				lines := strings.Split(strings.TrimSuffix(got.stderr, "\n"), "\n")
				if err := checkSummaryLine(lines[len(lines)-1]); err != nil {
					t.Errorf("%s: summary line: %v\n%q", where, err, got.stderr)
				}
			}
		}
	}
}

// TestMaskEscapedSecretExact pins the output for the secret with a quote, a backslash and a
// control character: JSON and the summary line are built from the masked text.
func TestMaskEscapedSecretExact(t *testing.T) {
	t.Parallel()
	secret := trickySecrets[0]
	check(t, "json", runArgs([]string{"leaky", "--json"}, leakyCommands(secret)...), result{
		stdout: `[{"id":"rec-****","note":"note ****","tags":["t-****",{"k":"****"}]},{"id":"rec-2","note":"plain","tags":["x"]}]` + "\n",
		stderr: `{"ok":true,"warnings":["warn ****"],"tips":["tip ****"],"next_actions":[{"command":"cld x ****","kind":"run","description":"desc ****"}]}` + "\n",
	})
	check(t, "jq", runArgs([]string{"leaky", "--jq", ".[].note"}, leakyCommands(secret)...), result{
		stdout: "\"note ****\"\n\"plain\"\n",
		stderr: `{"ok":true,"warnings":["warn ****"],"tips":["tip ****"],"next_actions":[{"command":"cld x ****","kind":"run","description":"desc ****"}]}` + "\n",
	})
	got := runArgs([]string{"leakyfail", "--json"}, leakyCommands(secret)...)
	if !strings.Contains(got.stderr, `"message":"Bad token ****.","fix":"Replace ****.","http_status":404,"api_message":"server says ****"`) {
		t.Errorf("failure summary: %q", got.stderr)
	}
	check(t, "table", runArgs([]string{"leaky", "--fields", "id,note"}, leakyCommands(secret)...), result{
		stdout: "ID        NOTE\nrec-****  note ****\nrec-2     plain\n",
		stderr: "Got ****.\nWarning: warn ****\nTip: tip ****\nNext: cld x **** (desc ****)\n",
	})
}

// TestMaskErrorNotMutated checks the runner masks a copy of the command's error: the error
// value the command returned keeps its text.
func TestMaskErrorNotMutated(t *testing.T) {
	t.Parallel()
	const secret = "fakeSHAREDerror0004"
	e := usageError("Bad "+secret+".", "Fix "+secret+".")
	cmd := command("shared", "Fails with a shared error.", func(rc *runctx.Context, _ []string) (output.Result, error) {
		rc.DeclareSecret(secret)
		return output.Result{}, e
	})
	got := runArgs([]string{"shared"}, cmd)
	check(t, "masked", got, result{stderr: "Bad ****.\nCode: USAGE\nFix: Fix ****.\n", code: 2})
	if e.Message != "Bad "+secret+"." || e.Fix != "Fix "+secret+"." {
		t.Errorf("the command's error was changed: %+v", e)
	}
}

// TestMaskQuotedSecretInErrors checks a secret holding a quote, a backslash and HTML
// characters is masked where an error quotes it with %q (unknown command, unknown field,
// --fail, pflag's invalid-argument message): neither the raw value nor its Go-quoted or
// JSON-escaped form reaches either stream, in text and with --json.
func TestMaskQuotedSecretInErrors(t *testing.T) {
	t.Parallel()
	const secret = `ab"cd\ef<gh>&ij`
	goQuoted := strings.Trim(strconv.Quote(secret), `"`)
	forms := append(secretForms(secret), goQuoted, jsonEscaped(goQuoted))
	env := map[string]string{"CLOUDINARY_API_SECRET": secret}
	for _, args := range [][]string{
		{secret},
		{"errors", "--fields", secret},
		{"debug", "contract", "--fail", secret},
		{"debug", "contract", "--batch", secret},
		{"errors", "--nope=" + secret},
		{"errors", "--" + secret},
	} {
		for _, extra := range [][]string{nil, {"--json"}} {
			all := append(append([]string{}, args...), extra...)
			rc, _, _ := runctx.NewTest("", env)
			got := runWith(context.Background(), rc, all)
			if got.code != 2 {
				t.Errorf("%q: exit %d, want 2; stderr %q", all, got.code, got.stderr)
			}
			for _, f := range forms {
				if strings.Contains(got.stdout, f) || strings.Contains(got.stderr, f) {
					t.Errorf("%q: %q leaked\nstdout %q\nstderr %q", all, f, got.stdout, got.stderr)
				}
			}
			if extra != nil {
				if err := checkSummaryLine(strings.TrimSuffix(got.stderr, "\n")); err != nil {
					t.Errorf("%q: summary line: %v", all, err)
				}
			}
		}
	}
}

func TestQuotedForms(t *testing.T) {
	t.Parallel()
	got := quotedForms(`ab"cd\ef<gh>&ij`)
	u := `\` + "u00" // the start of a JSON \u00XX escape
	want := []string{`ab"cd\ef<gh>&ij`, `ab\"cd\\ef<gh>&ij`, `ab\"cd\\ef` + u + "3cgh" + u + "3e" + u + "26ij"}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("quotedForms = %q, want %q", got, want)
	}
	if got := quotedForms("plainSecretValue"); !slices.Equal(got, []string{"plainSecretValue"}) {
		t.Errorf("quotedForms of a plain value = %q, want only the value", got)
	}
}

// archiveService answers generate_archive with work in the background and files its
// notification with the stand-in at once; it sends everything else to next.
type archiveService struct {
	fake *nt.Fake
	next *waitService
}

func (s *archiveService) Do(req *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(req.URL.Path, "/generate_archive") {
		return s.next.Do(req)
	}
	_ = req.ParseMultipartForm(1 << 20)
	b := req.FormValue("batch_id")
	if b == "" {
		var m map[string]any
		_ = json.NewDecoder(req.Body).Decode(&m)
		b, _ = m["batch_id"].(string)
	}
	s.fake.Publish(b, nt.Notification("generate_archive", nt.HeldKey, `"public_id":"x.zip"`))
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{"status":"processing","batch_id":"` + b + `"}`))}, nil
}

// TestMaskNotifications: the API secret, the Basic credentials and any signature made
// with the secret reach neither stream from the three commands that read notifications and from
// ack, whether the run succeeds or times out. (cld has no --debug flag, so there is no debug
// output to cover; the progress events are on stderr and covered.)
func TestMaskNotifications(t *testing.T) {
	t.Parallel()
	basic := base64.StdEncoding.EncodeToString([]byte(nt.HeldKey + ":" + nt.Secret))
	for _, args := range [][]string{
		{"upload", "FILE", "--param", "eager=w_10", "--param", "eager_async=true", "--wait", "--json"},
		{"upload", "FILE", "--param", "eager=w_10", "--wait", "--timeout", "3", "--json"},
		{"api", "assets", "generate-archive", "--resource-type", "image", "--public-ids", "a", "--async", "--wait", "--json"},
		{"notifications", "receive", "--batch-id", "b1", "--ack", "--signed-payload", "--json"},
		{"notifications", "ack", "h-1"},
	} {
		eagerAfter := 4 * time.Second
		if slices.Contains(args, "--timeout") {
			eagerAfter = 0
		}
		rc, svc, f := waitTest(t, eagerAfter)
		rc.HTTP = &archiveService{fake: svc.fake, next: svc}
		if args[0] == "notifications" {
			svc.fake.OnCall = nil // receive --ack and ack acknowledge before printing, by design
		}
		svc.fake.Publish("b1", nt.Notification("upload", nt.HeldKey, `"public_id":"a"`))
		run := slices.Clone(args)
		for i, a := range run {
			if a == "FILE" {
				run[i] = f
			}
		}
		got := runWith(context.Background(), rc, run)
		if got.code != 0 && got.code != 9 && got.code != 11 {
			t.Errorf("%q: exit %d stderr %s", args[:2], got.code, got.stderr)
		}
		var sigs []string
		for _, c := range svc.fake.Calls() {
			// The stand-in's answers carry the messages' signatures, made with the secret.
			var read struct {
				Messages []struct{ Signature string } `json:"messages"`
			}
			if json.Unmarshal([]byte(c.Answer), &read) == nil {
				for _, m := range read.Messages {
					sigs = append(sigs, m.Signature)
				}
			}
		}
		if len(sigs) == 0 && args[1] != "ack" {
			t.Errorf("%q: no message was read", args[:2])
		}
		for _, v := range append([]string{nt.Secret, basic}, sigs...) {
			if strings.Contains(got.stdout, v) || strings.Contains(got.stderr, v) {
				t.Errorf("%q: %q reached a stream", args[:2], v)
			}
		}
	}
}
