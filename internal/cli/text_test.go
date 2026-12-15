package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// textEnvURL is CLOUDINARY_URL in every run of the text tests: a fake credential, planted in
// the prepared text to prove the text is masked.
const (
	textSecret = "TEXTresultSECRET01"
	textEnvURL = "cloudinary://333333333333333:" + textSecret + "@textcloud"
)

// textCommand is a test command whose result carries prepared text, as `cld learn` does.
func textCommand() output.Result {
	res := output.Object(output.NewRecord("",
		output.Field{Name: "title", Value: "Guide"},
		output.Field{Name: "rules", Value: []string{"one", "two"}},
	))
	res.Text = []byte("GUIDE\n- one\n- uses " + textEnvURL + "\n")
	res.Outcome = "Guide shown."
	return res
}

// runText runs args with the text command, with the given terminal states.
func runText(args []string, terminals int) result {
	rc, _, _ := runctx.NewTest("", map[string]string{"CLOUDINARY_URL": textEnvURL})
	rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = terminals&1 != 0, terminals&2 != 0, terminals&4 != 0
	return runWith(context.Background(), rc, args,
		withFields(returning("guide", textCommand(), nil), "title", "rules"))
}

// TestResultText checks the runner prints a result's prepared text in the default mode, masked
// and the same whatever the terminal state, and that the machine modes and --fields ignore it.
func TestResultText(t *testing.T) {
	t.Parallel()
	text := "GUIDE\n- one\n- uses ****\n" // CLOUDINARY_URL is registered whole
	want := runText([]string{"guide"}, 0)
	check(t, "default", want, result{stdout: text, stderr: "Guide shown.\n"})
	for terminals := 1; terminals < 8; terminals++ {
		if got := runText([]string{"guide"}, terminals); got.stdout != want.stdout || got.code != 0 {
			t.Errorf("terminals %03b: stdout %q, exit %d; want %q", terminals, got.stdout, got.code, want.stdout)
		}
	}
	check(t, "json", runText([]string{"guide", "--json"}, 0), result{
		stdout: `{"title":"Guide","rules":["one","two"]}` + "\n",
		stderr: `{"ok":true}` + "\n",
	})
	check(t, "jq", runText([]string{"guide", "--jq", ".rules[1]"}, 0), result{
		stdout: `"two"` + "\n",
		stderr: `{"ok":true}` + "\n",
	})
	check(t, "fields", runText([]string{"guide", "--fields", "rules"}, 0), result{
		stdout: `rules: ["one","two"]` + "\n",
		stderr: "Guide shown.\n",
	})
	// -q: the record has no ID, so this is USAGE (exit 2) with a fix and nothing on stdout.
	got := runText([]string{"guide", "-q", "--json"}, 0)
	if got.code != 2 || got.stdout != "" || !strings.Contains(got.stderr, `"code":"USAGE"`) ||
		!strings.Contains(got.stderr, `"fix":`) {
		t.Errorf("-q: %+v; want USAGE with a fix", got)
	}
	for _, args := range [][]string{{"guide"}, {"guide", "--json"}} {
		if got := runText(args, 0); strings.Contains(got.stdout+got.stderr, textSecret) {
			t.Errorf("%q: the secret reached a stream", args)
		}
	}
}
