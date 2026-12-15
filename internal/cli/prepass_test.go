package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

func TestPrepass(t *testing.T) {
	t.Parallel()
	const url = "cloudinary://1:fakePREPASSsecret01@c"
	var opts runctx.Options
	valueFlags := rootValueFlags(newRoot(&opts))
	cases := []struct {
		name    string
		args    []string
		want    []string
		profile string
		url     string
		errMsg  string // "" means no error
		errFix  string
	}{
		{"nothing", []string{"errors", "--json"}, []string{"errors", "--json"}, "", "", "", ""},
		{"-C", []string{"-C", "p", "whoami"}, []string{"whoami"}, "p", "", "", ""},
		{"--config_saved", []string{"--config_saved", "p", "whoami"}, []string{"whoami"}, "p", "", "", ""},
		{"--config_saved=", []string{"--config_saved=p", "whoami"}, []string{"whoami"}, "p", "", "", ""},
		{"-c", []string{"-c", url, "whoami"}, []string{"whoami"}, "", url, "", ""},
		{"--config", []string{"--config", url, "whoami"}, []string{"whoami"}, "", url, "", ""},
		{"--config=", []string{"--config=" + url, "whoami"}, []string{"whoami"}, "", url, "", ""},
		{"after other root flags", []string{"--json", "-q0", "-C", "p", "whoami"}, []string{"--json", "-q0", "whoami"}, "p", "", "", ""},
		{"after a root value flag", []string{"--fields", "a,b", "-C", "p", "whoami"}, []string{"--fields", "a,b", "whoami"}, "p", "", "", ""},
		{"value of a root flag is not a command", []string{"--jq", "-c", "errors"}, []string{"--jq", "-c", "errors"}, "", "", "", ""},
		{"after the command word", []string{"search", "-c", "CURSOR"}, []string{"search", "-c", "CURSOR"}, "", "", "", ""},
		{"-C after the command word", []string{"whoami", "-C", "p"}, []string{"whoami", "-C", "p"}, "", "", "", ""},
		{"after --", []string{"--", "-C", "p"}, []string{"--", "-C", "p"}, "", "", "", ""},
		{"shorthand cluster", []string{"-q0", "errors"}, []string{"-q0", "errors"}, "", "", "", ""},
		{"-C glued is not the old option", []string{"-Cp", "errors"}, []string{"-Cp", "errors"}, "", "", "", ""},
		{"-C last wins", []string{"-C", "a", "-C", "b", "x"}, []string{"x"}, "b", "", "", ""},
		{"-C missing", []string{"-C"}, nil, "", "", "-C needs the name of a saved configuration.", "Pass a value: -C <name>."},
		{"-C then a flag", []string{"-C", "--json", "errors"}, nil, "", "", "-C needs the name of a saved configuration.", "Pass a value: -C <name>."},
		{"--config_saved= empty", []string{"--config_saved=", "x"}, nil, "", "", "--config_saved needs the name of a saved configuration.",
			"Pass a value: --config_saved <name>."},
		{"-c missing", []string{"-c"}, nil, "", "", "-c needs a cloudinary:// address.",
			"Pass a value: -c cloudinary://<api_key>:<api_secret>@<cloud_name>."},
		{"--config missing", []string{"--config", "-q", "x"}, nil, "", "", "--config needs a cloudinary:// address.",
			"Pass a value: --config cloudinary://<api_key>:<api_secret>@<cloud_name>."},
		{"-C with -c", []string{"-C", "a", "-c", url, "x"}, nil, "", "", "-C and -c both choose the credentials.", conflictFix},
		{"-c with --config_saved", []string{"-c", url, "--config_saved", "a", "x"}, nil, "", "", "--config_saved and -c both choose the credentials.", conflictFix},
		// The old multi-letter and two-value flags, only under the command that had them.
		{"url -rt", []string{"url", "x", "-rt", "video"}, []string{"url", "x", "--resource_type", "video"}, "", "", "", ""},
		{"url -rt=", []string{"--json", "url", "-rt=raw", "x"}, []string{"--json", "url", "--resource_type=raw", "x"}, "", "", "", ""},
		{"url -rt after a root value flag", []string{"--fields", "url", "url", "x", "-rt", "video"},
			[]string{"--fields", "url", "url", "x", "--resource_type", "video"}, "", "", "", ""},
		{"-rt under another command", []string{"search", "-rt", "x"}, []string{"search", "-rt", "x"}, "", "", "", ""},
		{"-rt before the command word", []string{"-rt", "url", "x"}, []string{"-rt", "url", "x"}, "", "", "", ""},
		{"search -fi -ff", []string{"search", "cat", "-fi", "tags", "-ff", "public_id"},
			[]string{"search", "cat", "--return-field", "tags", "--filter_fields", "public_id"}, "", "", "", ""},
		{"-fi under url", []string{"url", "x", "-fi", "y"}, []string{"url", "x", "-fi", "y"}, "", "", "", ""},
		{"search -s FIELD DIR", []string{"search", "-s", "public_id", "asc", "cat"},
			[]string{"search", "--sort_by", "public_id:asc", "cat"}, "", "", "", ""},
		{"search --sort_by FIELD DESC", []string{"search", "--sort_by", "created_at", "DESC"},
			[]string{"search", "--sort_by", "created_at:DESC"}, "", "", "", ""},
		{"search --sort-by FIELD Asc", []string{"search", "--sort-by", "bytes", "Asc", "-q0"},
			[]string{"search", "--sort_by", "bytes:Asc", "-q0"}, "", "", "", ""},
		{"search -s FIELD then a word", []string{"search", "-s", "public_id", "cat"}, []string{"search", "-s", "public_id", "cat"}, "", "", "", ""},
		{"search -s FIELD:DIR then asc", []string{"search", "-s", "a:desc", "asc"}, []string{"search", "-s", "a:desc", "asc"}, "", "", "", ""},
		{"search -s at the end", []string{"search", "-s", "public_id"}, []string{"search", "-s", "public_id"}, "", "", "", ""},
		{"search -s then a flag", []string{"search", "-s", "-q", "asc"}, []string{"search", "-s", "-q", "asc"}, "", "", "", ""},
		{"-s under another command", []string{"url", "x", "-s", "a", "asc"}, []string{"url", "x", "-s", "a", "asc"}, "", "", "", ""},
		{"search flags after --", []string{"search", "--", "-fi", "-s", "a", "asc"}, []string{"search", "--", "-fi", "-s", "a", "asc"}, "", "", "", ""},
		{"global cluster under search", []string{"search", "-q0", "x"}, []string{"search", "-q0", "x"}, "", "", "", ""},
	}
	for _, c := range cases {
		var declared []string
		got, pre, err := prepass(c.args, valueFlags, prepassEnv{declare: func(s string) { declared = append(declared, s) }})
		if c.errMsg != "" {
			var e *clierr.Error
			if !errors.As(err, &e) || e.Code != clierr.Usage || e.Message != c.errMsg || e.Fix != c.errFix {
				t.Errorf("%s: error %v, want USAGE %q with fix %q", c.name, err, c.errMsg, c.errFix)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if !slices.Equal(got, c.want) || pre.profile != c.profile || pre.url != c.url {
			t.Errorf("%s: %q, profile %q, url %q; want %q, %q, %q", c.name, got, pre.profile, pre.url, c.want, c.profile, c.url)
		}
		if c.url != "" && !slices.Contains(declared, c.url) {
			t.Errorf("%s: the -c address was not declared secret", c.name)
		}
	}
}

// TestPrepassLeavesCommandFlags: a command's own -c (the old `search -c CURSOR`) reaches it,
// and is not read as the root-position -c.
func TestPrepassLeavesCommandFlags(t *testing.T) {
	t.Parallel()
	var body string
	rc, _ := offlineTest(nil)
	rc.HTTP = &fakeAPI{respond: func(req *http.Request) (*http.Response, error) {
		data, _ := io.ReadAll(req.Body)
		body = string(data)
		return jsonResponse(req, 200, `{"total_count":0,"resources":[]}`), nil
	}}
	got := runWith(context.Background(), rc, []string{"--json", "search", "-c", "CURSOR"})
	check(t, "search -c", got, result{stdout: "[]\n", stderr: `{"ok":true}` + "\n"})
	if !strings.Contains(body, `"next_cursor":"CURSOR"`) {
		t.Errorf("request body %s does not carry the cursor", body)
	}
}

// TestPrepassURLMaskedOnEveryPath: the -c address and its secret never reach a stream, even
// when the run fails before or after flag parsing.
func TestPrepassURLMaskedOnEveryPath(t *testing.T) {
	t.Parallel()
	const secret = "fakePREPASSsecret0002"
	const url = "cloudinary://444444444444444:" + secret + "@pcloud"
	for _, args := range [][]string{
		{"-c", url, "nope"},
		{"-c", url, "nope", "--json"},
		{"-c", url, "errors", "--bogus"},
		{"-c", url, "--profile", "x", "whoami"},
		{"-c", url, "-C", "x", "whoami"},
		{"-c", url, "whoami", "--json"},
		{"--config=" + url, "whoami"},
		{"-c", url, "whoami", "--jq", ".api_secret"},
	} {
		got := runOffline(nil, args)
		for _, f := range append(secretForms(url), secretForms(secret)...) {
			if strings.Contains(got.stdout+got.stderr, f) {
				t.Errorf("%q: %q shown: stdout %q, stderr %q", args, f, got.stdout, got.stderr)
			}
		}
	}
}

func TestSecondsFlags(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		args          []string
		timeout, wait time.Duration
		tSet, wSet    bool
	}{
		{nil, 0, 0, false, false},
		{[]string{"--timeout", "30"}, 30 * time.Second, 0, true, false},
		{[]string{"--timeout=2.5", "--max-wait", "0"}, 2500 * time.Millisecond, 0, true, true},
		{[]string{"--max-wait", "0.25"}, 0, 250 * time.Millisecond, false, true},
	} {
		var opts runctx.Options
		if err := newRoot(&opts).ParseFlags(c.args); err != nil {
			t.Fatalf("%q: %v", c.args, err)
		}
		if opts.Timeout != c.timeout || opts.TimeoutSet != c.tSet || opts.MaxWait != c.wait || opts.MaxWaitSet != c.wSet {
			t.Errorf("%q: timeout %v (%v), max-wait %v (%v)", c.args, opts.Timeout, opts.TimeoutSet, opts.MaxWait, opts.MaxWaitSet)
		}
	}

	for _, c := range []struct {
		args []string
		fix  string
	}{
		{[]string{"--timeout", "0"}, "--timeout takes a number of seconds greater than 0"},
		{[]string{"--timeout", "-1"}, "--timeout takes a number of seconds greater than 0"},
		{[]string{"--timeout", "abc"}, "--timeout takes a number of seconds greater than 0"},
		{[]string{"--timeout", "NaN"}, "--timeout takes a number of seconds greater than 0"},
		{[]string{"--timeout", "1e-12"}, "--timeout takes a number of seconds greater than 0"},
		{[]string{"--timeout", "1e12"}, "--timeout takes a number of seconds greater than 0"},
		{[]string{"--max-wait", "-1"}, "--max-wait takes a number of seconds, 0 or more"},
		{[]string{"--max-wait", "soon"}, "--max-wait takes a number of seconds, 0 or more"},
		{[]string{"--profile", ""}, "Pass a value: --profile <name>."},
		{[]string{"--profile="}, "Pass a value: --profile <name>."},
	} {
		args := append(c.args, "whoami", "--json")
		rc, api := offlineTest(nil)
		got := runWith(context.Background(), rc, args)
		s := wantError(t, fmt.Sprintf("%q", args), got, clierr.Usage)
		if !strings.HasPrefix(s.Error.Fix, c.fix) {
			t.Errorf("%q: fix %q, want it to start %q", args, s.Error.Fix, c.fix)
		}
		if len(api.requests()) != 0 {
			t.Errorf("%q: a request was sent", args)
		}
	}
}

// TestRunnerTimeout: a request that does not finish within --timeout ends as TIMEOUT. The
// fake sender blocks until the request's own context ends, so the deadline is the
// transport's, armed inside the request after flags are parsed.
func TestRunnerTimeout(t *testing.T) {
	t.Parallel()
	rc, api := offlineTest(nil)
	api.respond = blockUntilDone(nil)
	got := runWith(context.Background(), rc, []string{"--timeout", "0.05", "whoami", "--json"})
	s := wantError(t, "timeout", got, clierr.Timeout)
	if !strings.Contains(s.Error.Fix, "--timeout") {
		t.Errorf("fix %q does not name --timeout", s.Error.Fix)
	}
	if n := len(api.requests()); n != 1 {
		t.Errorf("%d requests, want 1 (a timed-out read is not retried)", n)
	}
}

// TestRunnerCancelled: a run cancelled while a request is in flight ends as CANCELLED. The
// fake sender cancels the run itself, from inside the request, so nothing races flag parsing.
func TestRunnerCancelled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rc, api := offlineTest(nil)
	api.respond = blockUntilDone(cancel)
	got := runWith(ctx, rc, []string{"whoami", "--json"})
	wantError(t, "cancelled", got, clierr.Cancelled)
}

// TestClientWarningsInSummary: a warning the API client raises (a rate-limit wait) reaches the
// summary line.
func TestClientWarningsInSummary(t *testing.T) {
	t.Parallel()
	rc, api := offlineTest(nil)
	calls := 0
	api.respond = func(req *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			r := jsonResponse(req, 429, `{"error":{"message":"Rate limited"}}`)
			r.Header.Set("Retry-After", "2")
			return r, nil
		}
		return pingOK(req)
	}
	var slept []time.Duration
	rc.Sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	got := runWith(context.Background(), rc, []string{"whoami", "--json"})
	if got.code != 0 || !strings.Contains(got.stderr, `"warnings":["Rate limited; waiting 2 seconds before trying again."]`) {
		t.Errorf("exit %d, stderr %q; want the wait as a warning", got.code, got.stderr)
	}
	if !slices.Equal(slept, []time.Duration{2 * time.Second}) {
		t.Errorf("slept %v, want 2s", slept)
	}
}

// TestPrepassSkipsFlagValues: a scoped rule never rewrites a token that is the value of a
// preceding value flag of the command or a global value flag, and a rewritten flag's own value
// is passed through.
func TestPrepassSkipsFlagValues(t *testing.T) {
	t.Parallel()
	var opts runctx.Options
	root := newRoot(&opts)
	valueFlags := rootValueFlags(root)
	env := prepassEnv{declare: func(string) {}, commandValueFlags: func(name string) map[string]bool { return commandValueFlags(root, name) }}
	cases := []struct {
		args, want []string
	}{
		{[]string{"url", "sample", "-t", "-rt"}, []string{"url", "sample", "-t", "-rt"}},
		{[]string{"url", "sample", "--type", "-rt", "-rt", "video"}, []string{"url", "sample", "--type", "-rt", "--resource_type", "video"}},
		{[]string{"url", "sample", "--format", "-rt"}, []string{"url", "sample", "--format", "-rt"}},
		{[]string{"url", "sample", "--jq", "-rt"}, []string{"url", "sample", "--jq", "-rt"}},
		{[]string{"url", "sample", "-rt", "-rt"}, []string{"url", "sample", "--resource_type", "-rt"}},
		{[]string{"url", "sample", "-s", "-rt", "raw"}, []string{"url", "sample", "-s", "--resource_type", "raw"}}, // -s is a bool there
		{[]string{"search", "-c", "-fi", "x"}, []string{"search", "-c", "-fi", "x"}},
		{[]string{"search", "-n", "5", "-s", "a", "asc"}, []string{"search", "-n", "5", "--sort_by", "a:asc"}},
		{[]string{"search", "--fields", "-ff", "-ff", "a"}, []string{"search", "--fields", "-ff", "--filter_fields", "a"}},
		{[]string{"search", "-fi", "-s", "a", "asc"}, []string{"search", "--return-field", "-s", "a", "asc"}},
		{[]string{"search", "-f", "-s", "a", "desc"}, []string{"search", "-f", "-s", "a", "desc"}},
		{[]string{"search", "-A", "-s", "a", "desc"}, []string{"search", "-A", "--sort_by", "a:desc"}}, // -A is a bool
	}
	for _, c := range cases {
		got, _, err := prepass(c.args, valueFlags, env)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%q: %q (%v), want %q", c.args, got, err, c.want)
		}
	}
	if commandValueFlags(root, "nope") != nil || !commandValueFlags(root, "url")["-t"] || commandValueFlags(root, "url")["-s"] {
		t.Error("commandValueFlags")
	}
	// Through the runner: -t gets the value -rt, which is not a delivery type.
	got := runOffline(nil, []string{"url", "sample", "-t", "-rt"})
	if got.code != 2 || !strings.Contains(got.stderr, `--type "-rt" is not one of`) {
		t.Errorf("url -t -rt: exit %d, stderr %q", got.code, got.stderr)
	}
}
