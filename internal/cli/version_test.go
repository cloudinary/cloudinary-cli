package cli

import (
	"context"
	"os"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// readGolden reads a golden file under testdata/ at the repository root.
func readGolden(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../../testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestVersion(t *testing.T) {
	t.Parallel()
	check(t, "text", runArgs([]string{"--version"}), result{stdout: readGolden(t, "version/text.golden")})
	check(t, "json", runArgs([]string{"--version", "--json"}), result{
		stdout: readGolden(t, "version/json.golden"),
		stderr: `{"ok":true}` + "\n",
	})

	// Non-interactive: stdin not a terminal, --no-input, CI=true. Same stdout.
	rc, _, _ := runctx.NewTest("", map[string]string{"CI": "true"})
	check(t, "non-interactive", runWith(context.Background(), rc, []string{"--version", "--no-input"}),
		result{stdout: readGolden(t, "version/text.golden")})

	check(t, "extra argument", runArgs([]string{"--version", "extra"}), result{
		stderr: "unknown command \"extra\" for \"cld\"\nCode: USAGE\nFix: Run `cld --help` to see the commands.\n",
		code:   2,
	})
}
