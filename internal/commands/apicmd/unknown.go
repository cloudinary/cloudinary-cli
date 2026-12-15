package apicmd

import (
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/interact"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/suggest"
)

// Unknown is a parameter given on the command line that the operation does not declare: the
// argument pre-pass takes it out before flags are parsed.
type Unknown struct {
	// Name is the flag name as typed, without the leading dashes.
	Name string
	// Value is the value given with = or as the next argument, or "true" for a bare flag.
	Value string
}

// wireName is the name an unknown parameter is sent with: the name as typed, with "-"
// between words written as "_" (the API's spelling).
func (u Unknown) wireName() string {
	return strings.ReplaceAll(u.Name, "-", "_")
}

// Choices offered on a terminal for a likely typo.
const (
	choiceFix    = "fix"
	choiceSend   = "send"
	choiceCancel = "cancel"
)

// resolveUnknown decides what happens to each unknown parameter (a first version sent mistyped
// safety flags such as --dry to the API):
//
//   - a name close to a flag of cld itself (a global flag, or --body, --allow-unknown,
//     --strict-params, --all, --to) is always USAGE, whatever --allow-unknown says: it is a
//     prefix of such a flag (--dry, --ye, --n), such a flag and a "-" start it (--dry-run-only),
//     or it is within edit distance 2 of one (1 for names of 1 to 3 runes; --josn, --quite);
//   - the signing names timestamp, signature, api_key and api_secret are always USAGE: cld signs
//     requests itself;
//   - with --strict-params, any other is USAGE;
//   - with --allow-unknown, all others are sent;
//   - a name of 1 or 2 runes is USAGE (too likely a typo);
//   - a name within edit distance 2 of a parameter of the operation (1 for names of 1 to 3
//     runes) is a likely typo: on a terminal the user chooses to fix it (use the parameter),
//     send it as is, or cancel; off a terminal it is USAGE with a did-you-mean fix;
//   - any other is sent, with a warning.
//
// It returns the parameters to send and the warnings. A fixed parameter is given to its known
// flag here.
func (o *opCmd) resolveUnknown(rc *runctx.Context, unknown []Unknown) (send []Unknown, warnings []string, err error) {
	for _, u := range unknown {
		name := NormalizeFlag(u.Name)
		if slices.Contains(cliFlags(), name) {
			return nil, nil, usage(fmt.Sprintf("--%s does not apply to %s.", u.Name, o.path()),
				fmt.Sprintf("Run `%s --help` to see its flags.", o.path()))
		}
		if flag, ok := nearCLIFlag(name); ok {
			return nil, nil, usage(fmt.Sprintf("Unknown flag --%s.", u.Name),
				fmt.Sprintf("Did you mean --%s? Flags of cld itself are never sent to the API.", flag))
		}
		if slices.Contains(signingNames, strings.ReplaceAll(name, "-", "_")) {
			return nil, nil, usage(fmt.Sprintf("--%s cannot be given: cld signs requests itself.", u.Name),
				fmt.Sprintf("Remove --%s; cld adds timestamp, signature and api_key to the requests it signs.", u.Name))
		}
		near, hasNear := nearParam(name, o.params)
		if o.strictParams {
			fix := fmt.Sprintf("Remove --%s, or drop --%s to send it.", u.Name, flagStrictParams)
			if hasNear {
				fix = "Did you mean --" + near + "? " + fix
			}
			return nil, nil, usage(fmt.Sprintf("Unknown parameter --%s.", u.Name), fix)
		}
		if o.allowUnknown {
			send = append(send, u)
			continue
		}
		if utf8.RuneCountInString(name) <= 2 {
			return nil, nil, usage(fmt.Sprintf("Unknown parameter --%s.", u.Name),
				fmt.Sprintf("A name this short is usually a typo, so cld does not send it. To send --%s to the API as is, pass --%s.", u.Name, flagAllowUnknown))
		}
		if !hasNear {
			send = append(send, u)
			sent := "it was sent as given"
			if rc.Options.DryRun && (o.op.Write || o.wait) {
				// A dry run of a write sends nothing; a read (a download) is still sent.
				sent = "it would be sent as given"
			}
			warnings = append(warnings, fmt.Sprintf(
				"Parameter %s is not in this version's API description; %s.", u.wireName(), sent))
			continue
		}
		typo := usage(fmt.Sprintf("Unknown parameter --%s.", u.Name),
			fmt.Sprintf("Did you mean --%s? To send it as is, pass --%s.", near, flagAllowUnknown))
		if !interact.Interactive(rc) {
			return nil, nil, typo
		}
		choice, err := interact.Choose(rc,
			fmt.Sprintf("Unknown parameter --%s. Use --%s instead (fix), send it as is (send), or stop (cancel)?", u.Name, near),
			[]string{choiceFix, choiceSend, choiceCancel}, "--"+flagAllowUnknown)
		if err != nil {
			return nil, nil, err
		}
		switch choice {
		case choiceFix:
			if err := o.cmd.Flags().Set(near, u.Value); err != nil {
				return nil, nil, typo
			}
		case choiceSend:
			send = append(send, u)
		default:
			e := clierr.New(clierr.Cancelled, "Stopped at the unknown parameter --"+u.Name+"; nothing was sent.")
			e.Fix = typo.Fix
			return nil, nil, e
		}
	}
	return send, warnings, nil
}

// signingNames are the parameters cld adds to a signed request itself, in the API's spelling.
var signingNames = []string{"timestamp", "signature", "api_key", "api_secret"}

// cliFlags are the flags of cld itself on an operation command: the global flags and the
// operation-level ones (--to on every operation, so a typo of it is caught everywhere).
func cliFlags() []string {
	return append(GlobalFlagNames(), flagBody, flagAllowUnknown, flagStrictParams, flagAll, flagTo)
}

// typoBound is the largest edit distance at which name counts as a typo: 2, or 1 for a name of
// 1 to 3 runes.
func typoBound(name string) int {
	if utf8.RuneCountInString(name) <= 3 {
		return 1
	}
	return 2
}

// nearCLIFlag returns the flag of cld itself that the unknown name is most likely a typo of:
// one it is a prefix of, else one that with a "-" starts it, else the closest within
// typoBound.
func nearCLIFlag(name string) (string, bool) {
	if name == "" {
		return "", false
	}
	flags := cliFlags()
	for _, f := range flags {
		if strings.HasPrefix(f, name) {
			return f, true
		}
	}
	for _, f := range flags {
		if strings.HasPrefix(name, f+"-") {
			return f, true
		}
	}
	return closest(name, flags)
}

// nearParam returns the operation's parameter flag closest to name within typoBound.
func nearParam(name string, params []paramFlag) (string, bool) {
	flags := make([]string, len(params))
	for i, p := range params {
		flags[i] = p.flag
	}
	return closest(name, flags)
}

// closest returns the candidate nearest to name within typoBound(name), the first on a tie.
func closest(name string, candidates []string) (string, bool) {
	best, bestD := "", typoBound(name)+1
	for _, c := range candidates {
		if d := suggest.Distance(name, c); d < bestD {
			best, bestD = c, d
		}
	}
	return best, best != ""
}
