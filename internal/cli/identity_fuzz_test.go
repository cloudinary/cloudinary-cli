package cli

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// The global output flags FuzzStdoutIdentity combines, one bit each in its flags input.
const (
	idJSON   = 1 << iota // --json
	idNDJSON             // --ndjson
	idIDs                // -q
	idNull               // -0
	idFields             // --fields, with the selection fieldsSel picks
	idJQ                 // --jq, with the expression jqSel picks
	idQuiet              // --quiet
	idAfter              // the flags go after the command name rather than before it
)

// identityFieldSets are the --fields selections, for `cld errors` and for
// `cld debug contract`: valid ones, unknown names, a duplicate, and the other command's names.
var identityFieldSets = []struct{ errors, debug string }{
	{"code", "id"},
	{"exit_code,code", "note,name"},
	{" fix ", "size "},
	{"nope", "nope"},
	{"code,code", "id,id"},
	{"id", "code"},
	{"cod", "nam"},
}

// identityJQ are the --jq expressions: valid ones, ones that do not compile and ones that fail
// on the data.
var identityJQ = []string{".", ".[0]", "length", "empty", ".[] | keys", ".[", "nope(", ".code", `error("x")`}

// identityCommands are the command lines the flags are added to.
var identityCommands = [][]string{{"errors"}, {"debug", "contract"}}

// FuzzStdoutIdentity checks that stdout depends only on the command line. The input picks a
// command (`cld errors` or `cld debug contract`) and any
// combination of --json, --ndjson, -q, -0, --fields (a valid or invalid selection), --jq (a
// valid or invalid expression) and --quiet, before or after the command name. That command
// line is run in all 8 combinations of the three terminal states, in each environment of
// contractEnvs (CI, NO_COLOR, CLD_NO_SUMMARY, TERM). Then:
//
//   - the exit code is the same in every run;
//   - either every run fails with USAGE (exit 2) and an empty stdout, or every run exits 0
//     with byte-identical stdout, apart from the bold header row of a table on a terminal
//     (only a table on a terminal has an escape sequence); never a mix, and no other exit code;
//   - a combination the contract rejects (more than one of --json, --ndjson and -q, counting
//     --jq as --json and -0 as -q; or --fields with -q or -0) is USAGE;
//   - stdout never carries the summary line or the outcome sentence.
func FuzzStdoutIdentity(f *testing.F) {
	// Each flag alone, for each command.
	for _, cmd := range []uint8{0, 1} {
		f.Add(cmd, uint8(0), uint8(0), uint8(0))
		for bit := uint8(0); bit < 7; bit++ {
			f.Add(cmd, uint8(1)<<bit, uint8(0), uint8(0))
		}
	}
	// Each rejected pair.
	for _, pair := range []uint8{idJSON | idNDJSON, idJSON | idIDs, idNDJSON | idIDs, idJSON | idNull,
		idNDJSON | idNull, idFields | idIDs, idFields | idNull, idJQ | idNDJSON, idJQ | idIDs, idJQ | idNull} {
		f.Add(uint8(0), pair, uint8(0), uint8(0))
		f.Add(uint8(1), pair|idAfter, uint8(1), uint8(2))
	}
	// Invalid --fields and --jq on their own.
	f.Add(uint8(0), uint8(idFields), uint8(3), uint8(0))
	f.Add(uint8(1), uint8(idFields|idAfter), uint8(4), uint8(0))
	f.Add(uint8(0), uint8(idJQ), uint8(0), uint8(5))
	f.Add(uint8(1), uint8(idJQ|idAfter), uint8(0), uint8(7))
	// Valid combinations.
	f.Add(uint8(0), uint8(idJSON|idFields|idQuiet), uint8(1), uint8(0))
	f.Add(uint8(1), uint8(idFields|idJQ|idAfter), uint8(2), uint8(4))
	f.Add(uint8(0), uint8(idIDs|idNull|idQuiet|idAfter), uint8(0), uint8(0))
	f.Add(uint8(1), uint8(idNDJSON|idFields), uint8(1), uint8(0))

	// The outcome sentence of each command, from a plain run.
	outcomes := make([]string, len(identityCommands))
	for i, cmd := range identityCommands {
		got := runArgs(cmd)
		if got.code != 0 || got.stderr == "" {
			f.Fatalf("%q: exit %d, stderr %q", cmd, got.code, got.stderr)
		}
		outcomes[i] = strings.TrimSuffix(got.stderr, "\n")
	}

	f.Fuzz(func(t *testing.T, cmdSel, flags, fieldsSel, jqSel uint8) {
		ci := int(cmdSel) % len(identityCommands)
		fieldSet := identityFieldSets[int(fieldsSel)%len(identityFieldSets)]
		var flagArgs []string
		if flags&idJSON != 0 {
			flagArgs = append(flagArgs, "--json")
		}
		if flags&idNDJSON != 0 {
			flagArgs = append(flagArgs, "--ndjson")
		}
		if flags&idIDs != 0 {
			flagArgs = append(flagArgs, "-q")
		}
		if flags&idNull != 0 {
			flagArgs = append(flagArgs, "-0")
		}
		if flags&idFields != 0 {
			sel := fieldSet.errors
			if ci == 1 {
				sel = fieldSet.debug
			}
			flagArgs = append(flagArgs, "--fields", sel)
		}
		if flags&idJQ != 0 {
			flagArgs = append(flagArgs, "--jq", identityJQ[int(jqSel)%len(identityJQ)])
		}
		if flags&idQuiet != 0 {
			flagArgs = append(flagArgs, "--quiet")
		}
		var args []string
		if flags&idAfter != 0 {
			args = append(append(args, identityCommands[ci]...), flagArgs...)
		} else {
			args = append(append(args, flagArgs...), identityCommands[ci]...)
		}

		jsonOn, idsOn := flags&(idJSON|idJQ) != 0, flags&(idIDs|idNull) != 0
		modes := 0
		for _, on := range []bool{jsonOn, flags&idNDJSON != 0, idsOn} {
			if on {
				modes++
			}
		}
		rejected := modes > 1 || (flags&idFields != 0 && idsOn)

		var ref result
		for ei, e := range contractEnvs {
			for terminals := 0; terminals < 8; terminals++ {
				where := fmt.Sprintf("%q, env %s, terminals %03b", args, e.name, terminals)
				rc, _, _ := runctx.NewTest("", e.env)
				rc.StdinIsTerminal, rc.StdoutIsTerminal, rc.StderrIsTerminal = terminals&1 != 0, terminals&2 != 0, terminals&4 != 0
				got := runWith(context.Background(), rc, args)
				// Only a table on a terminal where styling is allowed (decided here from the
				// environment, not by the code under test) is styled, and only its header row:
				// with no terminal width in tests nothing is shortened. Everywhere else stdout is
				// compared byte for byte.
				table := flags&(idJSON|idNDJSON|idIDs|idNull|idJQ) == 0
				styledTable := table && styleAllowed(e.env, rc.StdoutIsTerminal)
				if strings.Contains(got.stdout, "\x1b") {
					if !styledTable {
						t.Fatalf("%s: stdout styled: %q", where, got.stdout)
					}
					if plain := style.Strip(got.stdout); got.stdout != tableHeaderBold(plain) {
						t.Fatalf("%s: more than the header row styled: %q", where, got.stdout)
					}
					got.stdout = style.Strip(got.stdout)
				} else if styledTable && got.code == 0 && got.stdout != "" {
					t.Fatalf("%s: a table on a styled terminal has no bold header: %q", where, got.stdout)
				}

				if strings.Contains(got.stdout, `{"ok":`) || strings.Contains(got.stdout, outcomes[ci]) {
					t.Fatalf("%s: the summary line or the outcome reached stdout: %q", where, got.stdout)
				}
				if ei == 0 && terminals == 0 {
					ref = got
					switch {
					case got.code == 2:
						if got.stdout != "" {
							t.Fatalf("%s: USAGE with stdout %q", where, got.stdout)
						}
						// --quiet with --json writes nothing to stderr, even on failure.
						silent := flags&idQuiet != 0 && jsonOn
						if !silent && !strings.Contains(got.stderr, "Code: USAGE\n") && !strings.Contains(got.stderr, `"code":"USAGE"`) {
							t.Fatalf("%s: exit 2 without USAGE on stderr: %q", where, got.stderr)
						}
					case got.code != 0:
						t.Fatalf("%s: exit %d, want 0 or 2; stderr %q", where, got.code, got.stderr)
					case rejected:
						t.Fatalf("%s: a rejected combination exited 0; stdout %q", where, got.stdout)
					}
					continue
				}
				if got.code != ref.code {
					t.Fatalf("%s: exit %d, but %d in the first run; stderr %q", where, got.code, ref.code, got.stderr)
				}
				if got.stdout != ref.stdout {
					t.Fatalf("%s: stdout differs from the first run\n got: %q\nwant: %q", where, got.stdout, ref.stdout)
				}
			}
		}
	})
}
