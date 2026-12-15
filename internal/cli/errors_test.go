package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

const errorsOutcome = "14 error codes.\n"

func TestErrorsGolden(t *testing.T) {
	t.Parallel()
	cases := []struct {
		args   []string
		golden string
		stderr string
	}{
		{[]string{"errors"}, "table.golden", errorsOutcome},
		{[]string{"errors", "--json"}, "json.golden", `{"ok":true}` + "\n"},
		{[]string{"errors", "--ndjson"}, "ndjson.golden", errorsOutcome},
		{[]string{"errors", "-q"}, "ids.golden", errorsOutcome},
		{[]string{"errors", "-0"}, "null.golden", errorsOutcome},
		{[]string{"errors", "--fields", "code,exit_code"}, "fields.golden", errorsOutcome},
		{[]string{"errors", "--jq", ".[0].code"}, "jq.golden", `{"ok":true}` + "\n"},
	}
	for _, c := range cases {
		check(t, strings.Join(c.args, " "), runArgs(c.args), result{
			stdout: readGolden(t, "errors/"+c.golden),
			stderr: c.stderr,
		})
	}

	// Non-interactive: stdin not a terminal, --no-input, CI=true. Same stdout.
	rc, _, _ := runctx.NewTest("", map[string]string{"CI": "true"})
	check(t, "non-interactive", runWith(context.Background(), rc, []string{"errors", "--no-input"}),
		result{stdout: readGolden(t, "errors/table.golden"), stderr: errorsOutcome})
}

// decodeObjects decodes a JSON array of objects, keeping each object's keys in order.
func decodeObjects(t *testing.T, data string) [][]string {
	t.Helper()
	var raw []json.RawMessage
	if err := json.Unmarshal([]byte(data), &raw); err != nil {
		t.Fatalf("not a JSON array: %v\n%s", err, data)
	}
	keys := make([][]string, len(raw))
	for i, obj := range raw {
		keys[i] = objectKeys(t, obj)
	}
	return keys
}

// objectKeys returns the keys of one JSON object in document order.
func objectKeys(t *testing.T, obj []byte) []string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(obj))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		t.Fatalf("not a JSON object: %s", obj)
	}
	var keys []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, tok.(string))
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			t.Fatal(err)
		}
	}
	return keys
}

func TestErrorsShapes(t *testing.T) {
	t.Parallel()
	jsonOut := runArgs([]string{"errors", "--json"})
	objs := decodeObjects(t, jsonOut.stdout)
	if len(objs) != 14 {
		t.Fatalf("--json: %d objects, want 14", len(objs))
	}
	for i, keys := range objs {
		if want := []string{"code", "exit_code", "meaning", "fix"}; !slices.Equal(keys, want) {
			t.Errorf("--json object %d keys = %v, want %v", i, keys, want)
		}
	}

	// Each --ndjson line is the matching --json array element.
	var elems []json.RawMessage
	if err := json.Unmarshal([]byte(jsonOut.stdout), &elems); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(runArgs([]string{"errors", "--ndjson"}).stdout, "\n"), "\n")
	if len(lines) != len(elems) {
		t.Fatalf("--ndjson: %d lines, want %d", len(lines), len(elems))
	}
	for i, line := range lines {
		if line != string(elems[i]) {
			t.Errorf("--ndjson line %d = %s, want %s", i, line, elems[i])
		}
	}

	// -0 carries the same IDs as -q.
	ids := strings.Split(strings.TrimSuffix(runArgs([]string{"errors", "-q"}).stdout, "\n"), "\n")
	null := strings.Split(strings.TrimSuffix(runArgs([]string{"errors", "-0"}).stdout, "\x00"), "\x00")
	if !slices.Equal(ids, null) {
		t.Errorf("-0 IDs %q differ from -q IDs %q", null, ids)
	}

	// --fields with --json keeps exactly the chosen keys, in order.
	for i, keys := range decodeObjects(t, runArgs([]string{"errors", "--fields", "code,exit_code", "--json"}).stdout) {
		if want := []string{"code", "exit_code"}; !slices.Equal(keys, want) {
			t.Errorf("--fields --json object %d keys = %v, want %v", i, keys, want)
		}
	}
}

func TestErrorsFailures(t *testing.T) {
	t.Parallel()
	cases := []struct {
		args []string
		want []string // substrings of stderr
	}{
		{[]string{"errors", "--fields", "nope"}, []string{
			"Unknown field \"nope\".\nCode: USAGE\nFix: Valid fields: code, exit_code, meaning, fix.\n",
		}},
		{[]string{"errors", "--json", "--ndjson"}, []string{`"code":"USAGE"`, `"exit_code":2`}},
		{[]string{"errors", "extra"}, []string{
			"\"cld errors\" takes no arguments.\nCode: USAGE\nFix: Run `cld errors` with no arguments.\n",
		}},
		{[]string{"errors", "extra", "--json"}, []string{
			`{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":"\"cld errors\" takes no arguments.","fix":"Run ` + "`cld errors`" + ` with no arguments."}}` + "\n",
		}},
	}
	for _, c := range cases {
		name := strings.Join(c.args, " ")
		got := runArgs(c.args)
		if got.code != 2 || got.stdout != "" {
			t.Errorf("%s: exit %d, stdout %q; want exit 2 and empty stdout", name, got.code, got.stdout)
		}
		for _, w := range c.want {
			if !strings.Contains(got.stderr, w) {
				t.Errorf("%s: stderr %q does not contain %q", name, got.stderr, w)
			}
		}
	}
}
