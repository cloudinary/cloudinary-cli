package assets

import (
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/pflag"
)

// The old bulk commands (upload_dir, sync) take -o KEY VALUE and -O KEY VALUE: options with two
// values. pflag has no such flag, so the command-line pre-pass joins the two values into one
// token, KEY + OldPairSep + VALUE, and passes it as the flag's value (for example
// --optional_parameter "tags\x1fa,b"). OldPairs collects those tokens; compat.OldOptions turns
// them into upload parameters with the old typing rules. (The merge lives in package compat,
// which imports this package, so it cannot be here.)

// OldPairSep separates the key from the value in a joined -o or -O token: the ASCII unit
// separator, which cannot appear in a parameter name and is not typed on a command line.
const OldPairSep = "\x1f"

// JoinOldPair joins key and value into one token for an OldPairs flag.
func JoinOldPair(key, value string) string { return key + OldPairSep + value }

// SplitOldPair splits a joined -o or -O token at its first OldPairSep. ok is false when there
// is none or the key is empty. The value may contain anything, OldPairSep included.
func SplitOldPair(token string) (key, value string, ok bool) {
	key, value, ok = strings.Cut(token, OldPairSep)
	if !ok || key == "" {
		return "", "", false
	}
	return key, value, true
}

// OldPairs is a repeatable pflag value of KEY VALUE pairs, each given as one joined token (see
// OldPairSep), kept in order. Bind it with fs.VarP(&pairs, "optional_parameter", "o", help) and
// pass [][2]string(pairs) to compat.OldOptions.
type OldPairs [][2]string

var _ pflag.Value = (*OldPairs)(nil)

// Set adds one joined token. A token with no separator is the pre-pass's or the user's mistake:
// it names the shape wanted.
func (p *OldPairs) Set(token string) error {
	k, v, ok := SplitOldPair(token)
	if !ok {
		return fmt.Errorf("%q is not KEY VALUE: give the option a key and a value, for example -o tags a,b", token)
	}
	*p = append(*p, [2]string{k, v})
	return nil
}

// String shows the pairs as KEY=VALUE, comma separated (help shows no default for none).
func (p *OldPairs) String() string {
	if p == nil || len(*p) == 0 {
		return ""
	}
	parts := make([]string, len(*p))
	for i, kv := range *p {
		parts[i] = kv[0] + "=" + kv[1]
	}
	return strings.Join(parts, ",")
}

// Type is the value's type name in help.
func (p *OldPairs) Type() string { return "KEY VALUE" }

// pairSafetyFlags are the CLI's own safety and mode flags. The old -o KEY VALUE and -O KEY VALUE
// take their two values as they come, so `-o tags --dry-run` would swallow --dry-run and the run
// would go ahead for real; such a KEY or VALUE is refused instead (CheckOldPair).
var pairSafetyFlags = map[string]bool{
	"--dry-run": true, "--yes": true, "--no-input": true, "--non-interactive": true, "--force": true,
	"-F": true, "--keep-unique": true, "-K": true, "--push": true, "--pull": true, "--json": true,
	"--quiet": true, "--help": true,
}

// CheckOldPair returns USAGE when the KEY or VALUE given to the two-value flag (-o, -O or -n,
// as spelt) is one of the CLI's own safety or mode flags, or one of extra (the command's own
// flags), alone or followed by "=" and a value (--dry-run=true), which the user surely meant
// as a flag: "-o takes a KEY and a VALUE, and --dry-run is a flag of cld."
func CheckOldPair(flag, key, value string, extra ...string) error {
	for _, v := range []string{key, value} {
		if IsPairSafetyFlag(v, extra...) {
			return UsageError(fmt.Sprintf("%s takes a KEY and a VALUE, and %s is a flag of cld.", flag, v),
				fmt.Sprintf("Put %s before %s, or give %s both its values: %s KEY VALUE.", v, flag, flag, flag))
		}
	}
	return nil
}

// IsPairSafetyFlag reports whether v is one of the CLI's own safety or mode flags or one of
// extra, alone or followed by "=" and a value: what CheckOldPair refuses as a KEY or VALUE.
func IsPairSafetyFlag(v string, extra ...string) bool {
	name, _, _ := strings.Cut(v, "=")
	return pairSafetyFlags[name] || slices.Contains(extra, name)
}

// CheckOldPairs is CheckOldPair for every pair of -o (raw) and -O (parsed).
func CheckOldPairs(raw, parsed OldPairs) error {
	for _, kv := range raw {
		if err := CheckOldPair("-o", kv[0], kv[1]); err != nil {
			return err
		}
	}
	for _, kv := range parsed {
		if err := CheckOldPair("-O", kv[0], kv[1]); err != nil {
			return err
		}
	}
	return nil
}

// PublicIDOption returns "-o" or "-O" when that flag sets public_id, which names one asset, so a
// bulk command uploading more than one file refuses it; "" when neither does.
func PublicIDOption(raw, parsed OldPairs) string {
	for _, kv := range raw {
		if kv[0] == "public_id" {
			return "-o"
		}
	}
	for _, kv := range parsed {
		if kv[0] == "public_id" {
			return "-O"
		}
	}
	return ""
}

// OptionFlag returns "-o" or "-O" when that flag sets key ("-o" first), "" when neither does.
func OptionFlag(raw, parsed OldPairs, key string) string {
	for _, kv := range raw {
		if kv[0] == key {
			return "-o"
		}
	}
	for _, kv := range parsed {
		if kv[0] == key {
			return "-O"
		}
	}
	return ""
}
