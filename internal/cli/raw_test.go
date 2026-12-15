package cli

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// rawBodies are server-like bodies whose bytes must reach stdout unchanged with no machine
// flag and with --json: odd spacing, keys out of order, unknown keys, escapes, non-ASCII and
// HTML-like text, with and without a trailing newline.
var rawBodies = []struct {
	name, body string
}{
	{"odd spacing, no newline", `{ "zeta" :1,   "resources":[ {"public_id":"a/1" , "bytes":12} ,{"public_id":"b","bytes":7.50} ],"next_cursor":"c"}`},
	{"key order and unknown keys", `{"b":{"y":2,"x":1},"resources":[{"x_unknown":{"deep":[true,null]},"public_id":"p"}],"_":0}`},
	{"unicode and escapes", `{"resources":[{"public_id":"café/日本 <&>","note":"é\n\"q\"\/"}]}`},
	{"trailing newline", "{\"resources\":[{\"public_id\":\"x\"}]}\n"},
	{"pretty with newlines", "{\n  \"resources\": [\n    {\"public_id\": \"x\"}\n  ]\n}\n\n"},
	{"top-level array", `[ {"public_id":"t1"}, {"public_id":"t2"} ]`},
}

// rawTerminalStates are the terminal masks (stdin|stdout<<1|stderr<<2) and environments a raw
// run is repeated in; stdout must be the same in every one.
var rawEnvs = []map[string]string{nil, {"CI": "true"}, {"CLD_NO_SUMMARY": "1"}, {"NO_COLOR": "1", "TERM": "dumb"}}

// TestContractRawIdentity requires a raw result's bytes on stdout unchanged with no machine
// flag and with --json, plus a newline only when they lack one, in every terminal state and
// environment; and the item modes to give the same bytes everywhere too.
func TestContractRawIdentity(t *testing.T) {
	t.Parallel()
	for _, b := range rawBodies {
		want := b.body
		if !strings.HasSuffix(want, "\n") {
			want += "\n"
		}
		listKey := "resources"
		if strings.HasPrefix(b.body, "[") {
			listKey = ""
		}
		base := debugArgs("--raw", b.body, "--raw-list-key", listKey, "--raw-id-field", "public_id")
		modes := []struct {
			name string
			args []string
			want string // "" means the first run is the reference
		}{
			{"default", nil, want},
			{"json", []string{"--json"}, want},
			{"ndjson", []string{"--ndjson"}, ""},
			{"ids", []string{"-q"}, ""},
			{"null", []string{"-0"}, ""},
			{"jq", []string{"--jq", "."}, ""},
			{"fields", []string{"--fields", "public_id"}, ""},
			{"fields json", []string{"--fields", "public_id", "--json"}, ""},
			{"fields ndjson", []string{"--fields", "public_id", "--ndjson"}, ""},
		}
		for _, m := range modes {
			ref := m.want
			for _, env := range rawEnvs {
				for mask := 0; mask < 8; mask++ {
					where := fmt.Sprintf("%s, %s, env %v, terminals %03b", b.name, m.name, env, mask)
					rc, _, _ := runctx.NewTest("", env)
					rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = mask&1 != 0, mask&2 != 0, mask&4 != 0
					got := runWith(context.Background(), rc, append(append([]string{}, base...), m.args...))
					if got.code != 0 || got.stdout == "" {
						t.Errorf("%s: exit %d, stdout %q, stderr %q", where, got.code, got.stdout, got.stderr)
						continue
					}
					if ref == "" {
						ref = got.stdout
					} else if got.stdout != ref {
						t.Errorf("%s: stdout\n got %q\nwant %q", where, got.stdout, ref)
					}
				}
			}
		}
	}
}

func TestRawModes(t *testing.T) {
	t.Parallel()
	body := `{"zeta":1, "items":[{"id":"a", "n":1,"x_new":{"b":2,"a":1}}, {"n":2.50,"id":7}],"next":"c"}`
	raw := func(args ...string) []string {
		return debugArgs(append([]string{"--raw", body, "--raw-list-key", "items", "--raw-id-field", "id"}, args...)...)
	}
	const ndjson = `{"id":"a","n":1,"x_new":{"b":2,"a":1}}` + "\n" + `{"n":2.50,"id":7}` + "\n"
	cases := []struct {
		name string
		args []string
		want result
	}{
		{"default", raw(), result{stdout: body + "\n"}},
		{"json", raw("--json"), result{stdout: body + "\n", stderr: okLine}},
		{"ndjson", raw("--ndjson"), result{stdout: ndjson}},
		{"ids", raw("-q"), result{stdout: "a\n7\n"}},
		{"null", raw("-0"), result{stdout: "a\x007\x00"}},
		{"jq", raw("--jq", ".items[1].id"), result{stdout: "7\n", stderr: okLine}},
		{"jq on the document", raw("--jq", ".zeta"), result{stdout: "1\n", stderr: okLine}},
		{"fields", raw("--fields", "n,id"), result{stdout: `[{"n":1,"id":"a"},{"n":2.50,"id":7}]` + "\n"}},
		{"fields json", raw("--fields", "x_new,id", "--json"), result{
			stdout: `[{"x_new":{"b":2,"a":1},"id":"a"},{"id":7}]` + "\n", stderr: okLine}},
		{"fields ndjson", raw("--fields", "id", "--ndjson"), result{stdout: `{"id":"a"}` + "\n" + `{"id":7}` + "\n"}},
		{"fields jq", raw("--fields", "id", "--jq", ".[0]"), result{stdout: `{"id":"a"}` + "\n", stderr: okLine}},
		// An unknown field is not an error for a raw result: responses carry optional fields.
		{"unknown field", raw("--fields", "nope", "--json"), result{stdout: "[{},{}]\n", stderr: okLine}},
		{"duplicate field", raw("--fields", "id,id"), result{
			stderr: completedText("", "Field \"id\" is listed more than once.", "List each field once in --fields."), code: 2}},
		{"one object", debugArgs("--raw", `{"b": 2, "a": 1}`, "--fields", "a,b"), result{stdout: `{"a":1,"b":2}` + "\n"}},
		{"one object ndjson", debugArgs("--raw", `{"b": 2, "a": 1}`, "--ndjson"), result{stdout: `{"b":2,"a":1}` + "\n"}},
		{"no ID field", debugArgs("--raw", `[{"id":"a"}]`, "-q"), result{
			stderr: completedText("", "This command's data has no ID field, so -q and -0 cannot be used.", "Use --json or --jq instead."), code: 2}},
		{"item without the ID", raw("-q", "--raw-id-field", "nope"), result{
			stderr: completedText("", "Item 1 has no \"nope\" to print with -q or -0.", "Use --json or --jq instead."), code: 2}},
		{"not JSON, default", debugArgs("--raw", "plain text"), result{stdout: "plain text\n"}},
		{"raw-list-key without raw", debugArgs("--raw-list-key", "items"), result{
			stderr: "--raw-list-key needs --raw.\nCode: USAGE\nFix: Add --raw <json>, for example --raw '{\"items\":[]}' --raw-list-key items.\n", code: 2}},
	}
	for _, c := range cases {
		check(t, c.name, runArgs(c.args), c.want)
	}
}

// An empty body, such as an HTTP 204, prints nothing on stdout in every mode.
func TestRawEmptyBody(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"", " \n"} {
		for _, mode := range [][]string{nil, {"--json"}, {"--ndjson"}, {"-q"}, {"-0"}, {"--jq", ".x"}, {"--fields", "a"},
			{"--fields", "a", "--json"}, {"--fields", "a", "--ndjson"}} {
			args := debugArgs(append([]string{"--raw", body, "--raw-id-field", "id"}, mode...)...)
			got := runArgs(args)
			if got.stdout != "" || got.code != 0 {
				t.Errorf("%q: stdout %q exit %d stderr %q, want nothing and exit 0", args, got.stdout, got.code, got.stderr)
			}
		}
	}
}

// A registered secret inside a raw body is masked on stdout in every mode, although the body
// is not mapped by MapStrings.
func TestRawMasking(t *testing.T) {
	t.Parallel()
	const secret = "RAWsecretNOTreal0042xyz"
	body := `{"items":[{"id":"` + secret + `","note":"has ` + secret + ` in it"}]}`
	env := map[string]string{"CLOUDINARY_API_SECRET": secret}
	for _, mode := range [][]string{nil, {"--json"}, {"--ndjson"}, {"-q"}, {"-0"}, {"--jq", ".items[0].note"},
		{"--fields", "note"}, {"--fields", "id", "--ndjson"}} {
		rc, _, _ := runctx.NewTest("", env)
		args := debugArgs(append([]string{"--raw", body, "--raw-list-key", "items", "--raw-id-field", "id"}, mode...)...)
		got := runWith(context.Background(), rc, args)
		if got.code != 0 || strings.Contains(got.stdout+got.stderr, secret) || !strings.Contains(got.stdout, "****") {
			t.Errorf("%q: exit %d stdout %q stderr %q, want the secret masked", mode, got.code, got.stdout, got.stderr)
		}
	}
}

// lenientRaw is a command that declares its fields leniently and returns res.
func lenientRaw(res output.Result, calls *atomic.Int32) *cobra.Command {
	return withLenientFields(command("lenient", "Declares its fields leniently.", func(*runctx.Context, []string) (output.Result, error) {
		calls.Add(1)
		return res, nil
	}), "id", "n")
}

func TestLenientFields(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	check(t, "unknown name passes", runArgs([]string{"lenient", "--fields", "id,x_new", "--json"},
		lenientRaw(output.RawJSON([]byte(`[{"id":"a","x_new":1},{"id":"b"}]`), "", "id"), &calls)),
		result{stdout: `[{"id":"a","x_new":1},{"id":"b"}]` + "\n", stderr: okLine})
	if n := calls.Load(); n != 1 {
		t.Errorf("the command ran %d times, want 1", n)
	}
	// An empty --fields is still rejected before the command runs, listing the declared names.
	calls.Store(0)
	check(t, "empty fields", runArgs([]string{"lenient", "--fields="}, lenientRaw(output.RawJSON(nil, "", ""), &calls)),
		result{stderr: "--fields needs at least one field.\nCode: USAGE\nFix: Pass one or more field names, comma-separated. Valid fields: id, n.\n", code: 2})
	if n := calls.Load(); n != 0 {
		t.Errorf("empty fields: the command ran %d times, want 0", n)
	}
	// A list result still checks the names against its records after it runs.
	check(t, "list result", runArgs([]string{"lenient", "--fields", "nope"}, lenientRaw(sampleList(), &calls)),
		result{stderr: completedText("Listed 3.", "Unknown field \"nope\".", "Did you mean note? Valid fields: id, size, note."), code: 2})

	cmd := withLenientFields(&cobra.Command{Use: "x"}, "a", "b")
	if got := declaredFields(cmd); strings.Join(got, "|") != "a|b" || !lenientFields(cmd) {
		t.Errorf("withLenientFields: declared %q lenient %v", got, lenientFields(cmd))
	}
	if lenientFields(withFields(&cobra.Command{Use: "y"}, "a")) {
		t.Error("withFields is lenient")
	}
}

// The debug contract's built-in records stay strict; only --raw is lenient.
func TestDebugContractFieldsStrictWithoutRaw(t *testing.T) {
	t.Parallel()
	check(t, "strict", runArgs(debugArgs("--fields", "nope", "--pages", "2", "--ndjson")), result{
		stderr: "Unknown field \"nope\".\nCode: USAGE\nFix: Did you mean note? Valid fields: id, name, size, note.\n", code: 2})
}
