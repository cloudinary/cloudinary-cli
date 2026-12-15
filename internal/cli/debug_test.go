package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

const (
	debugTable = "ID     NAME   SIZE  NOTE\nrec-1  alpha  42    plain\nrec-2  beta   7     <&> tag\nrec-3  gamma  1234  café\n"
	debugJSON  = `[{"id":"rec-1","name":"alpha","size":42,"note":"plain"},{"id":"rec-2","name":"beta","size":7,"note":"<&> tag"},` +
		`{"id":"rec-3","name":"gamma","size":1234,"note":"café"}]` + "\n"
	debugOutcome = "3 records.\n"
	okLine       = `{"ok":true}` + "\n"

	debugExtrasText = "Warning: This is a simulated warning; nothing is wrong.\n" +
		"Tip: Pass --json to get these hints in the summary line.\n" +
		"Next: cld errors (List the error codes.)\n" +
		"Next (fill in the placeholders): cld debug contract --fail <CODE> (Simulate a failure with a code of your choice.)\n" +
		"Next (by hand): Open the Cloudinary console and check the asset. (A step for a person; there is nothing to run.)\n"
	debugExtrasJSON = `"warnings":["This is a simulated warning; nothing is wrong."],` +
		`"tips":["Pass --json to get these hints in the summary line."],` +
		`"next_actions":[{"command":"cld errors","kind":"run","description":"List the error codes."},` +
		`{"command":"cld debug contract --fail <CODE>","kind":"template","description":"Simulate a failure with a code of your choice."},` +
		`{"command":"Open the Cloudinary console and check the asset.","kind":"human","description":"A step for a person; there is nothing to run."}]`

	batchJSON = `[{"id":"item-1","ok":true,"error":null},{"id":"item-2","ok":true,"error":null},{"id":"item-3","ok":true,"error":null},` +
		`{"id":"item-4","ok":false,"error":{"code":"NOT_FOUND","message":"Simulated item failure."}},` +
		`{"id":"item-5","ok":false,"error":{"code":"NOT_FOUND","message":"Simulated item failure."}}]` + "\n"
	batchTable = "ID      OK     ERROR\nitem-1  true\nitem-2  true\nitem-3  true\n" +
		"item-4  false  NOT_FOUND: Simulated item failure.\nitem-5  false  NOT_FOUND: Simulated item failure.\n"
	// The PARTIAL example of the summary line, plus: the
	// simulated failures are NOT_FOUND, which a retry does not fix, so the fix says so; and each
	// failed item's code and message are listed as warnings whatever stdout shows.
	partialFix      = "Running the same command again is likely to fail the same way. Fix each failed item as its error says (listed in the warnings), then run the command for those items."
	partialFailures = `"Failed: 2 items (item-4, item-5): NOT_FOUND: Simulated item failure."`
	partialSummary  = `{"ok":false,"error":{"code":"PARTIAL","exit_code":11,"message":"2 of 5 items failed.","fix":"` + partialFix +
		`"},"items":{"total":5,"succeeded":3,"failed":2},"warnings":[` + partialFailures + `]}`
	partialHead = "2 of 5 items failed.\nCode: PARTIAL\nFix: " + partialFix + "\n"
	partialText = partialHead + "Warning: Failed: 2 items (item-4, item-5): NOT_FOUND: Simulated item failure.\n"
)

func debugArgs(args ...string) []string {
	return append([]string{"debug", "contract"}, args...)
}

func TestDebugContractRecords(t *testing.T) {
	t.Parallel()
	cases := []struct {
		args []string
		want result
	}{
		{nil, result{stdout: debugTable, stderr: debugOutcome}},
		{[]string{"--json"}, result{stdout: debugJSON, stderr: okLine}},
		{[]string{"--ndjson"}, result{stdout: strings.ReplaceAll(strings.Trim(debugJSON, "[]\n"), "},{", "}\n{") + "\n", stderr: debugOutcome}},
		{[]string{"-q"}, result{stdout: "rec-1\nrec-2\nrec-3\n", stderr: debugOutcome}},
		{[]string{"--fields", "note,id", "--json"}, result{
			stdout: `[{"note":"plain","id":"rec-1"},{"note":"<&> tag","id":"rec-2"},{"note":"café","id":"rec-3"}]` + "\n", stderr: okLine}},
		{[]string{"--fields", "ok"}, result{
			stderr: "Unknown field \"ok\".\nCode: USAGE\nFix: Valid fields: id, name, size, note.\n", code: 2}},
		{[]string{"extra"}, result{
			stderr: "\"cld debug contract\" takes no arguments.\nCode: USAGE\nFix: Run `cld debug contract` with no arguments.\n", code: 2}},
	}
	for _, c := range cases {
		check(t, strings.Join(c.args, " "), runArgs(debugArgs(c.args...)), c.want)
	}

	// Non-interactive: stdin not a terminal, --no-input, CI=true. Same stdout.
	rc, _, _ := runctx.NewTest("", map[string]string{"CI": "true"})
	check(t, "non-interactive", runWith(context.Background(), rc, debugArgs("--no-input")),
		result{stdout: debugTable, stderr: debugOutcome})
	rc, _, _ = runctx.NewTest("", map[string]string{"CI": "true"})
	check(t, "non-interactive failure", runWith(context.Background(), rc, debugArgs("--fail", "NOT_FOUND", "--non-interactive")),
		result{stderr: "Simulated NOT_FOUND failure.\nCode: NOT_FOUND\nFix: Check the name; list what exists.\n", code: 4})
}

func TestDebugIsHidden(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{nil, {"--help"}} {
		got := runArgs(args)
		if got.code != 0 || strings.Contains(got.stdout, "debug") {
			t.Errorf("%q: exit %d; root help mentions debug:\n%s", args, got.code, got.stdout)
		}
	}

	// `cld debug` alone and `cld debug contract --help` show help and succeed.
	got := runArgs([]string{"debug"})
	if got.code != 0 || got.stderr != "" || !strings.HasPrefix(got.stdout, "Usage:\n  cld debug <command> [flags]\n\nDiagnostic commands.") ||
		!strings.Contains(got.stdout, "\n  contract  Diagnostic: exercise the output contract. Not a product command.\n") {
		t.Errorf("cld debug: exit %d, stderr %q, stdout:\n%s", got.code, got.stderr, got.stdout)
	}
	got = runArgs(debugArgs("--help"))
	if got.code != 0 || got.stderr != "" || !strings.HasPrefix(got.stdout, "Usage:\n  cld debug contract [flags]\n\nDiagnostic:") ||
		!strings.Contains(got.stdout, "--fail CODE") || !strings.Contains(got.stdout, "--batch n") {
		t.Errorf("cld debug contract --help: exit %d, stderr %q, stdout:\n%s", got.code, got.stderr, got.stdout)
	}
}

func TestDebugContractFail(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args []string
		want result
	}{
		{"text", []string{"--fail", "NOT_FOUND"}, result{
			stderr: "Simulated NOT_FOUND failure.\nCode: NOT_FOUND\nFix: Check the name; list what exists.\n", code: 4}},
		{"json", []string{"--fail", "NOT_FOUND", "--json"}, result{
			stderr: `{"ok":false,"error":{"code":"NOT_FOUND","exit_code":4,"message":"Simulated NOT_FOUND failure.","fix":"Check the name; list what exists."}}` + "\n", code: 4}},
		{"json quiet", []string{"--fail", "NOT_FOUND", "--json", "--quiet"}, result{code: 4}},
		{"http status", []string{"--fail", "NOT_FOUND", "--http-status", "404", "--json"}, result{
			stderr: `{"ok":false,"error":{"code":"NOT_FOUND","exit_code":4,"message":"The named thing does not exist.","fix":"Check the name; list what exists.","http_status":404,"api_message":"Simulated server message."}}` + "\n",
			code:   4}},
		{"usage fix", []string{"--fail", "USAGE"}, result{
			stderr: "Simulated USAGE failure.\nCode: USAGE\nFix: Run `cld debug contract` without --fail.\n", code: 2}},
		{"cancelled", []string{"--fail", "CANCELLED", "--json"}, result{
			stderr: `{"ok":false,"error":{"code":"CANCELLED","exit_code":130,"message":"Simulated CANCELLED failure.","fix":"Run the command again."}}` + "\n", code: 130}},
		{"unknown code", []string{"--fail", "NOPE"}, result{
			stderr: "Unknown error code \"NOPE\".\nCode: USAGE\nFix: Run `cld errors -q` to list the codes.\n", code: 2}},
		{"status mismatch", []string{"--fail", "API", "--http-status", "404"}, result{
			stderr: "HTTP 404 maps to NOT_FOUND, not API.\nCode: USAGE\nFix: Pass --fail NOT_FOUND with --http-status 404.\n", code: 2}},
		{"bad status value", []string{"--fail", "API", "--http-status", "x"}, result{
			stderr: "invalid argument \"x\" for \"--http-status\" flag: strconv.Atoi: parsing \"x\": invalid syntax\nCode: USAGE\nFix: --http-status takes a whole number. Run `cld debug contract --help` to see the flags.\n", code: 2}},
		// --emit-extras does not apply to a failure.
		{"extras ignored", []string{"--fail", "NOT_FOUND", "--emit-extras"}, result{
			stderr: "Simulated NOT_FOUND failure.\nCode: NOT_FOUND\nFix: Check the name; list what exists.\n", code: 4}},
	}
	for _, c := range cases {
		check(t, c.name, runArgs(debugArgs(c.args...)), c.want)
	}
}

func TestDebugContractBatch(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args []string
		want result
	}{
		{"partial json", []string{"--batch", "5", "--fail-items", "2", "--json"}, result{stdout: batchJSON, stderr: partialSummary + "\n", code: 11}},
		{"partial table", []string{"--batch", "5", "--fail-items", "2"}, result{stdout: batchTable, stderr: partialText, code: 11}},
		{"partial ids", []string{"--batch", "5", "--fail-items", "2", "-q"}, result{
			stdout: "item-1\nitem-2\nitem-3\nitem-4\nitem-5\n", stderr: partialText, code: 11}},
		{"partial fields", []string{"--batch", "5", "--fail-items", "2", "--fields", "id,ok", "--ndjson"}, result{
			stdout: `{"id":"item-1","ok":true}` + "\n" + `{"id":"item-2","ok":true}` + "\n" + `{"id":"item-3","ok":true}` + "\n" +
				`{"id":"item-4","ok":false}` + "\n" + `{"id":"item-5","ok":false}` + "\n",
			stderr: partialText, code: 11}},
		{"success", []string{"--batch", "2", "--json"}, result{
			stdout: `[{"id":"item-1","ok":true,"error":null},{"id":"item-2","ok":true,"error":null}]` + "\n",
			stderr: `{"ok":true,"items":{"total":2,"succeeded":2,"failed":0}}` + "\n"}},
		{"success text", []string{"--batch", "2", "--fail-items", "0"}, result{
			stdout: "ID      OK    ERROR\nitem-1  true\nitem-2  true\n", stderr: "Processed 2 items.\n"}},
		{"unknown batch field", []string{"--batch", "2", "--fields", "name"}, result{
			stderr: "Unknown field \"name\".\nCode: USAGE\nFix: Valid fields: id, ok, error.\n", code: 2}},
		{"batch too small", []string{"--batch", "0"}, result{
			stderr: "--batch 0 is too small; a batch needs at least 1 item.\nCode: USAGE\nFix: Pass --batch 1 or more.\n", code: 2}},
		{"negative fail-items", []string{"--batch", "2", "--fail-items", "-1"}, result{
			stderr: "--fail-items -1 is negative.\nCode: USAGE\nFix: Pass --fail-items 0 or more.\n", code: 2}},
		{"too many fail-items", []string{"--batch", "2", "--fail-items", "3", "--json"}, result{
			stderr: `{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":"--fail-items 3 is more than --batch 2.","fix":"Pass --fail-items from 0 to 2."}}` + "\n", code: 2}},
		{"fail-items alone", []string{"--fail-items", "1"}, result{
			stderr: "--fail-items needs --batch.\nCode: USAGE\nFix: Add --batch <n>, for example --batch 5 --fail-items 2.\n", code: 2}},
		{"batch with fail", []string{"--batch", "2", "--fail", "API"}, result{
			stderr: "--batch and --fail cannot be used together.\nCode: USAGE\nFix: Pass only one of --batch and --fail.\n", code: 2}},
	}
	for _, c := range cases {
		check(t, c.name, runArgs(debugArgs(c.args...)), c.want)
	}
}

// summaryLine is the parsed summary line, enough to check the hints.
type summaryLine struct {
	OK          bool     `json:"ok"`
	Warnings    []string `json:"warnings"`
	Tips        []string `json:"tips"`
	NextActions []struct {
		Command     string `json:"command"`
		Kind        string `json:"kind"`
		Description string `json:"description"`
	} `json:"next_actions"`
	Error *struct {
		Code string `json:"code"`
	} `json:"error"`
}

func TestDebugContractEmitExtras(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args []string
		want result
	}{
		{"text", []string{"--emit-extras"}, result{stdout: debugTable, stderr: debugOutcome + debugExtrasText}},
		{"json", []string{"--emit-extras", "--json"}, result{stdout: debugJSON, stderr: `{"ok":true,` + debugExtrasJSON + "}\n"}},
		{"quiet", []string{"--emit-extras", "--quiet"}, result{stdout: debugTable}},
		{"json quiet", []string{"--emit-extras", "--json", "--quiet"}, result{stdout: debugJSON}},
		// The command's own warning first, then the failed items.
		{"partial text", []string{"--emit-extras", "--batch", "5", "--fail-items", "2"}, result{
			stdout: batchTable, stderr: partialHead + "Warning: This is a simulated warning; nothing is wrong.\n" +
				strings.TrimPrefix(partialText, partialHead) + strings.TrimPrefix(debugExtrasText, "Warning: This is a simulated warning; nothing is wrong.\n"), code: 11}},
		{"partial json", []string{"--emit-extras", "--batch", "5", "--fail-items", "2", "--json"}, result{
			stdout: batchJSON, stderr: strings.TrimSuffix(partialSummary, `,"warnings":[`+partialFailures+`]}`) + "," +
				strings.Replace(debugExtrasJSON, `nothing is wrong."]`, `nothing is wrong.",`+partialFailures+`]`, 1) + "}\n", code: 11}},
		// --quiet keeps the error text and drops the hints.
		{"partial quiet", []string{"--emit-extras", "--batch", "5", "--fail-items", "2", "--quiet"}, result{
			stdout: batchTable, stderr: partialHead, code: 11}},
	}
	for _, c := range cases {
		check(t, c.name, runArgs(debugArgs(c.args...)), c.want)
	}

	// The summary line parses, carries every hint and one next action of each kind.
	for _, args := range [][]string{{"--emit-extras", "--json"}, {"--emit-extras", "--json", "--batch", "3", "--fail-items", "1"}} {
		got := runArgs(debugArgs(args...))
		var s summaryLine
		if err := json.Unmarshal([]byte(got.stderr), &s); err != nil {
			t.Fatalf("%q: summary line %q: %v", args, got.stderr, err)
		}
		var kinds []string
		for _, a := range s.NextActions {
			kinds = append(kinds, a.Kind)
			if a.Command == "" || a.Description == "" {
				t.Errorf("%q: next action %+v has no command or description", args, a)
			}
		}
		if len(s.Warnings) == 0 || len(s.Tips) == 0 || !slices.Equal(kinds, []string{"run", "template", "human"}) {
			t.Errorf("%q: warnings %q, tips %q, kinds %q", args, s.Warnings, s.Tips, kinds)
		}
	}

	// Stdout is identical with and without the extras, in every mode.
	for _, mode := range [][]string{nil, {"--json"}, {"--ndjson"}, {"-q"}, {"-0"}, {"--batch", "4", "--fail-items", "1", "--json"}} {
		plain := runArgs(debugArgs(mode...))
		extra := runArgs(debugArgs(append(slices.Clone(mode), "--emit-extras")...))
		if plain.stdout != extra.stdout || plain.code != extra.code {
			t.Errorf("%q: --emit-extras changed stdout or exit:\n%q (%d)\n%q (%d)", mode, plain.stdout, plain.code, extra.stdout, extra.code)
		}
	}
}

const (
	askTable   = "name: x\ngreeting: Hello, x.\n"
	askJSON    = `{"name":"x","greeting":"Hello, x."}` + "\n"
	askOutcome = "Greeted x.\n"
	askNeeded  = "Input needed: Name.\nCode: USAGE\nFix: Pass --name <value>.\n"
	askSummary = `{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":"Input needed: Name.","fix":"Pass --name <value>."}}` + "\n"
)

// unreadStdin is a stdin that fails the test if anything reads it.
type unreadStdin struct{ t *testing.T }

func (r unreadStdin) Read([]byte) (int, error) {
	r.t.Helper()
	r.t.Error("stdin was read in a run that must not read it")
	return 0, io.EOF
}

// askRun runs `cld debug contract` with args on a context whose stdin must not be read.
func askRun(t *testing.T, terminal bool, env map[string]string, args ...string) result {
	rc, _, _ := runctx.NewTest("", env)
	rc.Stdin = unreadStdin{t}
	rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = terminal, terminal, terminal
	return unstyled(runWith(context.Background(), rc, debugArgs(args...))) // the text; styling is TestStyle*'s
}

func TestDebugContractAskWithName(t *testing.T) {
	t.Parallel()
	for _, terminal := range []bool{false, true} {
		check(t, "table", askRun(t, terminal, nil, "--ask", "--name", "x", "--no-input"), result{stdout: askTable, stderr: askOutcome})
		check(t, "json", askRun(t, terminal, nil, "--ask", "--name", "x", "--no-input", "--json"), result{stdout: askJSON, stderr: okLine})
		check(t, "ids", askRun(t, terminal, nil, "--ask", "--name", "x", "-q"), result{stdout: "x\n", stderr: askOutcome})
		check(t, "fields", askRun(t, terminal, nil, "--ask", "--name", "x", "--fields", "greeting", "--json"),
			result{stdout: `{"greeting":"Hello, x."}` + "\n", stderr: okLine})
		// --fields is checked against the --ask fields before the command runs (and prompts).
		check(t, "unknown field", askRun(t, terminal, nil, "--ask", "--fields", "id"),
			result{stderr: "Unknown field \"id\".\nCode: USAGE\nFix: Valid fields: name, greeting.\n", code: 2})
	}
}

func TestDebugContractAskNonInteractive(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		terminal bool
		env      map[string]string
		args     []string
	}{
		{"stdin not a terminal", false, nil, nil},
		{"no-input", true, nil, []string{"--no-input"}},
		{"non-interactive", true, nil, []string{"--non-interactive"}},
		{"CI=true", true, map[string]string{"CI": "true"}, nil},
		{"CI=1", true, map[string]string{"CI": "1"}, nil},
	}
	for _, c := range cases {
		args := append([]string{"--ask"}, c.args...)
		check(t, c.name, askRun(t, c.terminal, c.env, args...), result{stderr: askNeeded, code: 2})
		check(t, c.name+" json", askRun(t, c.terminal, c.env, append(args, "--json")...), result{stderr: askSummary, code: 2})
	}
}

func TestDebugContractAskUsage(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args []string
		want result
	}{
		{"name without ask", []string{"--name", "x"}, result{
			stderr: "--name needs --ask.\nCode: USAGE\nFix: Add --ask, for example --ask --name alice.\n", code: 2}},
		{"ask with fail", []string{"--ask", "--fail", "API"}, result{
			stderr: "--ask and --fail cannot be used together.\nCode: USAGE\nFix: Pass only one of --ask and --fail.\n", code: 2}},
		{"ask with batch", []string{"--ask", "--batch", "2"}, result{
			stderr: "--ask and --batch cannot be used together.\nCode: USAGE\nFix: Pass only one of --ask and --batch.\n", code: 2}},
		{"empty name", []string{"--ask", "--name", ""}, result{
			stderr: "--name is empty.\nCode: USAGE\nFix: Pass a name, for example --name alice.\n", code: 2}},
	}
	for _, c := range cases {
		check(t, c.name, askRun(t, true, nil, c.args...), c.want)
	}
}

// promptFirst is a terminal stdin that records what the caller's stderr held when it was
// first read: the prompt must have reached it through the runner's line-buffered writer.
type promptFirst struct {
	r      io.Reader
	stderr *bytes.Buffer
	seen   *string
	read   bool
}

func (p *promptFirst) Read(b []byte) (int, error) {
	if !p.read {
		p.read = true
		*p.seen = p.stderr.String()
	}
	return p.r.Read(b)
}

func TestDebugContractAskPrompts(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		args []string
		want result
	}{
		// On a terminal a record's names are bold (output.TableForTerminal).
		{"table", nil, result{stdout: keysBold(askTable), stderr: "Name: " + askOutcome}},
		{"json", []string{"--json"}, result{stdout: askJSON, stderr: "Name: " + okLine}},
	} {
		rc, _, stderr := runctx.NewTest("", nil)
		rc.GOOS = "linux" // a terminal styled by the Unix rules, on every machine
		var seen string
		rc.Stdin = &promptFirst{r: strings.NewReader("x\n"), stderr: stderr, seen: &seen}
		rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = true, true, true
		check(t, c.name, runWith(context.Background(), rc, debugArgs(append([]string{"--ask"}, c.args...)...)), c.want)
		if seen != "Name: " {
			t.Errorf("%s: stderr when stdin was first read = %q, want the prompt \"Name: \"", c.name, seen)
		}
	}
}

// destroyDir is a fresh state directory holding one file, as the end-to-end checks prepare it.
func destroyDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "existing.txt"), []byte("present before the run\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// dirBytes is the name and bytes of every entry directly in dir.
func dirBytes(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	snap := map[string]string{}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		snap[e.Name()] = string(b)
	}
	return snap
}

// destroyJSON is the --destroy record as JSON for dir.
func destroyJSON(dir, action string, done bool) string {
	b, _ := json.Marshal(filepath.Join(dir, "cld-debug-contract.state"))
	return `{"file":` + string(b) + `,"action":"` + action + `","done":` + fmt.Sprint(done) + "}\n"
}

// jsonKeys returns the keys of the JSON object in data, in order.
func jsonKeys(t *testing.T, data string) []string {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(data))
	var keys []string
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		t.Fatalf("%q is not a JSON object", data)
	}
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, tok.(string))
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			t.Fatal(err)
		}
	}
	return keys
}

func TestDebugContractDestroyConfirm(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		answer string
		done   bool
	}{{"y\n", true}, {"n\n", false}} {
		dir := destroyDir(t)
		before := dirBytes(t, dir)
		rc, _, _ := runctx.NewTest(c.answer, nil)
		rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = true, true, true
		got := runWith(context.Background(), rc, debugArgs("--destroy", "--state-dir", dir, "--json"))
		prompt := "Destroy the state in " + dir + "? [y/N] "
		check(t, "answer "+c.answer, got, result{stdout: destroyJSON(dir, "create", c.done), stderr: prompt + okLine})
		after := dirBytes(t, dir)
		if c.done {
			if after["cld-debug-contract.state"] != "destroyed by cld debug contract\n" || len(after) != 2 {
				t.Errorf("answer y: directory %v", after)
			}
			continue
		}
		if !reflect.DeepEqual(after, before) {
			t.Errorf("answer n: the directory changed: %v -> %v", before, after)
		}
		// Declining is not an error: the outcome says nothing was destroyed. Stderr is not the
		// terminal that echoed the answer, so the prompt's line is ended there.
		rc, _, _ = runctx.NewTest("n\n", nil)
		rc.StdinIsTerminal = true
		got = runWith(context.Background(), rc, debugArgs("--destroy", "--state-dir", dir))
		if got.code != 0 || !strings.HasSuffix(got.stderr, "[y/N] \nNothing destroyed.\n") {
			t.Errorf("answer n, text: exit %d, stderr %q", got.code, got.stderr)
		}
	}
}

func TestDebugContractDestroyNeedsYes(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		terminal bool
		env      map[string]string
		args     []string
	}{
		{"stdin not a terminal", false, nil, nil},
		{"no-input", true, nil, []string{"--no-input"}},
		{"non-interactive", true, nil, []string{"--non-interactive"}},
		{"CI=true", true, map[string]string{"CI": "true"}, nil},
		{"CI=1", true, map[string]string{"CI": "1"}, nil},
	} {
		dir := destroyDir(t)
		before := dirBytes(t, dir)
		args := append([]string{"--destroy", "--state-dir", dir}, c.args...)
		msg := "Confirmation needed: Destroy the state in " + dir + "."
		check(t, c.name, askRun(t, c.terminal, c.env, args...),
			result{stderr: msg + "\nCode: USAGE\nFix: Pass --yes to confirm.\n", code: 2})
		got := askRun(t, c.terminal, c.env, append(args, "--json")...)
		want, _ := json.Marshal(msg)
		check(t, c.name+" json", got, result{
			stderr: `{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":` + string(want) + `,"fix":"Pass --yes to confirm."}}` + "\n",
			code:   2,
		})
		if err := checkSummaryLine(strings.TrimSuffix(got.stderr, "\n")); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if after := dirBytes(t, dir); !reflect.DeepEqual(after, before) {
			t.Errorf("%s: the directory changed: %v -> %v", c.name, before, after)
		}
	}
}

func TestDebugContractDestroyYesAndDryRun(t *testing.T) {
	t.Parallel()
	dir := destroyDir(t)
	realRun := askRun(t, false, nil, "--destroy", "--state-dir", dir, "--yes", "--json")
	check(t, "--yes", realRun, result{stdout: destroyJSON(dir, "create", true), stderr: okLine})
	if got := dirBytes(t, dir); got["cld-debug-contract.state"] != "destroyed by cld debug contract\n" ||
		got["existing.txt"] != "present before the run\n" || len(got) != 2 {
		t.Errorf("--yes: directory %v", got)
	}
	text := askRun(t, false, nil, "--destroy", "--state-dir", dir, "--yes")
	check(t, "--yes text", text, result{
		stdout: "file: " + filepath.Join(dir, "cld-debug-contract.state") + "\naction: overwrite\ndone: true\n",
		stderr: "Destroyed the state in " + dir + ".\n",
	})

	// --dry-run needs no --yes, interactive or not, and changes nothing.
	for _, terminal := range []bool{false, true} {
		for _, extra := range [][]string{nil, {"--yes"}, {"--no-input"}} {
			dir := destroyDir(t)
			before := dirBytes(t, dir)
			args := append([]string{"--destroy", "--state-dir", dir, "--dry-run", "--json"}, extra...)
			got := askRun(t, terminal, nil, args...)
			where := fmt.Sprintf("terminal %v, %q", terminal, args)
			check(t, where, got, result{stdout: destroyJSON(dir, "create", false), stderr: `{"ok":true,"dry_run":true}` + "\n"})
			if !slices.Equal(jsonKeys(t, got.stdout), jsonKeys(t, realRun.stdout)) {
				t.Errorf("%s: keys %v, want a real run's %v", where, jsonKeys(t, got.stdout), jsonKeys(t, realRun.stdout))
			}
			if after := dirBytes(t, dir); !reflect.DeepEqual(after, before) {
				t.Errorf("%s: the directory changed: %v -> %v", where, before, after)
			}
		}
	}
}

func TestDebugContractDestroyErrors(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "missing")
	check(t, "missing dir", askRun(t, false, nil, "--destroy", "--state-dir", missing, "--yes"), result{
		stderr: "The state directory " + missing + " does not exist.\nCode: IO\n" +
			"Fix: Create the directory first, or pass an existing one to --state-dir.\n",
		code: 10,
	})
	check(t, "no state dir", askRun(t, true, nil, "--destroy"), result{
		stderr: "--destroy needs --state-dir.\nCode: USAGE\nFix: Add --state-dir <dir>, for example --destroy --state-dir ./state.\n",
		code:   2,
	})
	// --fields is checked against the --destroy record's fields.
	check(t, "unknown field", askRun(t, true, nil, "--destroy", "--state-dir", missing, "--fields", "id"), result{
		stderr: "Unknown field \"id\".\nCode: USAGE\nFix: Valid fields: file, action, done.\n",
		code:   2,
	})
}
