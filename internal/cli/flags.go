package cli

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// outputMode is the resolved shape of stdout.
type outputMode int

const (
	modeTable  outputMode = iota // default: table / field: value lines
	modeJSON                     // --json, or --jq
	modeNDJSON                   // --ndjson
	modeIDs                      // -q, --ids
	modeNull                     // -0, --null (implies -q)
)

// resolveMode returns the output mode for opts, or a USAGE error for a rejected combination: more
// than one of --json, --ndjson and -q;
// --fields with -q; --jq with --ndjson or -q. -0 implies -q and --jq implies --json, so
// `-q -0` and `--json --jq x` are not conflicts.
func resolveMode(opts runctx.Options) (outputMode, error) {
	jsonOn := opts.JSON || opts.JQSet
	idsOn := opts.IDs || opts.Null

	// The flags in conflict, named as the user passed them.
	var names []string
	if jsonOn {
		names = append(names, jsonFlagName(opts))
	}
	if opts.NDJSON {
		names = append(names, "--ndjson")
	}
	if idsOn {
		names = append(names, idsFlagName(opts))
	}
	if len(names) > 1 {
		fix := "Pass only one of --json, --ndjson and -q."
		if opts.JQSet {
			fix = "Use --jq on its own; it implies --json."
		}
		return modeTable, usageError(joinFlags(names)+" cannot be used together.", fix)
	}
	if opts.FieldsSet && idsOn {
		return modeTable, usageError("--fields and "+idsFlagName(opts)+" cannot be used together.",
			"Drop --fields, or use --json with --fields.")
	}

	switch {
	case jsonOn:
		return modeJSON, nil
	case opts.NDJSON:
		return modeNDJSON, nil
	case opts.Null:
		return modeNull, nil
	case opts.IDs:
		return modeIDs, nil
	}
	return modeTable, nil
}

// jsonFlagName is the flag that turned JSON on: --jq when it was given (its fix is the more
// specific one), else --json.
func jsonFlagName(opts runctx.Options) string {
	if opts.JQSet {
		return "--jq"
	}
	return "--json"
}

// idsFlagName is the flag that turned IDs on: -0 when it was given without -q, else -q.
func idsFlagName(opts runctx.Options) string {
	if opts.Null && !opts.IDs {
		return "-0"
	}
	return "-q"
}

// joinFlags joins names as "a and b" or "a, b and c".
func joinFlags(names []string) string {
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// checkEmpty rejects with USAGE an empty --jq or --fields value (an empty argument, --jq=
// or --fields=): an empty value is never read as the flag being absent. A --jq of only
// spaces is empty too. declared are the command's field names, listed in the --fields fix
// when there are any. --fields with only commas (--fields ,) is not empty here: it names
// empty fields, which --fields checking reports as unknown.
func checkEmpty(opts runctx.Options, declared []string) error {
	if opts.JQSet && strings.TrimSpace(opts.JQ) == "" {
		return usageError("--jq needs an expression.", "Pass an expression, for example --jq '.[0]'.")
	}
	if opts.FieldsSet && len(opts.Fields) == 0 {
		fix := "Pass one or more field names, comma-separated, for example --fields id,name."
		if len(declared) > 0 {
			fix = "Pass one or more field names, comma-separated. Valid fields: " + strings.Join(declared, ", ") + "."
		}
		return usageError("--fields needs at least one field.", fix)
	}
	return nil
}

// usageError is a USAGE error with its own fix; the registry's USAGE fix is a placeholder.
func usageError(msg, fix string) *clierr.Error {
	e := clierr.New(clierr.Usage, msg)
	e.Fix = fix
	return e
}

// secondsValue is a flag value in seconds, whole or decimal (30, 2.5), stored as a duration in
// *d; *set records that the flag was given. It must be greater than 0, or 0 or more with
// zeroOK. String is "" until the flag is given, so help shows no default of its own.
type secondsValue struct {
	d      *time.Duration
	set    *bool
	zeroOK bool
}

// Errors from secondsValue.Set; pflag wraps them in an InvalidValueError and valueFix names
// what the flag takes.
var (
	errNotSeconds  = errors.New("not a number of seconds")
	errNotPositive = errors.New("must be greater than 0")
	errNegative    = errors.New("must be 0 or more")
	errTooLong     = errors.New("too long")
)

// maxSeconds is the longest duration a secondsValue takes, well inside time.Duration.
const maxSeconds = 1e9

// Set parses s as seconds.
func (v *secondsValue) Set(s string) error {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	switch {
	case err != nil || math.IsNaN(f) || math.IsInf(f, 0):
		return errNotSeconds
	case f < 0:
		if v.zeroOK {
			return errNegative
		}
		return errNotPositive
	case f > maxSeconds:
		return errTooLong
	}
	d := time.Duration(f * float64(time.Second))
	if d <= 0 && !v.zeroOK { // a value so small it rounds to no time at all
		return errNotPositive
	}
	*v.d, *v.set = d, true
	return nil
}

// String is the value in seconds, or "" when the flag was not given.
func (v *secondsValue) String() string {
	if v.set == nil || !*v.set || v.d == nil {
		return ""
	}
	return strconv.FormatFloat(v.d.Seconds(), 'f', -1, 64)
}

// Type names the value for help (its placeholder) and valueFix.
func (v *secondsValue) Type() string { return "secs" }
