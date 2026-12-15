package transport

import (
	"fmt"
	"runtime"
	"strings"
)

// ReferralHeader carries agent attribution.
const ReferralHeader = "X-Cld-Agent-Referral"

// maxReferral is the longest X-Cld-Agent-Referral value sent.
const maxReferral = 128

// UserAgent returns "CloudinaryCLI/<version> (Go; <os>/<arch>)"; an empty version is "dev".
func UserAgent(version string) string {
	if version == "" {
		version = "dev"
	}
	return fmt.Sprintf("CloudinaryCLI/%s (Go; %s/%s)", version, runtime.GOOS, runtime.GOARCH)
}

// surfaces detects the agent tool running cld from variables it sets, first match wins. A
// variable is matched when it is non-empty, or equal to want when want is set.
var surfaces = []struct {
	env, want, surface string
}{
	{"CLAUDECODE", "1", "claude-code"},
	{"CLAUDE_CODE_ENTRYPOINT", "", "claude-code"},
	{"CURSOR_TRACE_ID", "", "cursor"},
	{"CURSOR_AGENT", "", "cursor"},
	{"GEMINI_CLI", "", "gemini-cli"},
	{"CODEX_SANDBOX", "", "codex"},
}

// referralMembers are the members sent, in order.
var referralMembers = []string{"surface", "model", "source"}

// Referral returns the X-Cld-Agent-Referral value: an RFC 8941 dictionary of string members
// surface, model and source, such as surface="claude-code", model="opus", source="docs".
//
// surface is detected from the environment (see surfaces). model and source, and a surface that
// overrides the detected one, are read from flag (--referral) when it is non-empty, else from
// CLD_AGENT_REFERRAL; both take the same dictionary syntax, with string or bare token values.
// Unknown members, and values that are not printable ASCII or contain '"' or '\', are left out.
// Over 128 characters, source and then model are dropped. The result is "" when DO_NOT_TRACK is
// non-empty or nothing is known.
func Referral(getenv func(string) string, flag string) string {
	vals := ReferralValues(getenv, flag)
	if len(vals) == 0 {
		return ""
	}
	members := referralMembers
	for {
		out := formatReferral(vals, members)
		if len(out) <= maxReferral {
			return out
		}
		members = members[:len(members)-1]
	}
}

// ReferralValues returns the attribution members Referral sends, by name (surface, model,
// source), before any is dropped for length: the detected surface, then the members of flag
// (else CLD_AGENT_REFERRAL). It is nil when DO_NOT_TRACK is non-empty or nothing is known.
func ReferralValues(getenv func(string) string, flag string) map[string]string {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	if getenv("DO_NOT_TRACK") != "" {
		return nil
	}
	vals := map[string]string{}
	for _, s := range surfaces {
		v := getenv(s.env)
		if v != "" && (s.want == "" || v == s.want) {
			vals["surface"] = s.surface
			break
		}
	}
	given := flag
	if given == "" {
		given = getenv("CLD_AGENT_REFERRAL")
	}
	for k, v := range parseDictionary(given) {
		vals[k] = v
	}
	if len(vals) == 0 {
		return nil
	}
	return vals
}

// ReferralIgnored returns a warning when the attribution given (flag, else
// CLD_AGENT_REFERRAL) is not empty but yields no member Referral can send (a bare value, or
// only unknown members), naming where it came from; otherwise "".
func ReferralIgnored(getenv func(string) string, flag string) string {
	given, from := flag, "--referral"
	if given == "" && getenv != nil {
		given, from = getenv("CLD_AGENT_REFERRAL"), "CLD_AGENT_REFERRAL"
	}
	if strings.TrimSpace(given) == "" || len(parseDictionary(given)) > 0 {
		return ""
	}
	return "The " + from + " value was ignored: use model=<name>, source=<name>."
}

func formatReferral(vals map[string]string, members []string) string {
	var parts []string
	for _, m := range members {
		if v := vals[m]; v != "" {
			parts = append(parts, m+`="`+v+`"`)
		}
	}
	return strings.Join(parts, ", ")
}

// parseDictionary reads the known members of an RFC 8941 dictionary leniently: members are
// separated by commas, a value is a quoted string (with \" and \\ escapes) or a bare token, and
// parameters after ";" are ignored. A member whose value cannot be sent is left out.
func parseDictionary(s string) map[string]string {
	out := map[string]string{}
	for _, member := range splitMembers(s) {
		key, value, ok := strings.Cut(member, "=")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		if !known(key) {
			continue
		}
		value = strings.TrimSpace(value)
		if strings.HasPrefix(value, `"`) {
			v, ok := unquote(value)
			if !ok {
				continue
			}
			value = v
		} else if i := strings.IndexByte(value, ';'); i >= 0 {
			value = strings.TrimSpace(value[:i])
		}
		if value != "" && safe(value) {
			out[key] = value
		}
	}
	return out
}

// splitMembers splits s on commas outside quoted strings.
func splitMembers(s string) []string {
	var out []string
	var b strings.Builder
	inQuote, escaped := false, false
	for _, r := range s {
		switch {
		case escaped:
			escaped = false
		case inQuote && r == '\\':
			escaped = true
		case r == '"':
			inQuote = !inQuote
		case r == ',' && !inQuote:
			out = append(out, b.String())
			b.Reset()
			continue
		}
		b.WriteRune(r)
	}
	return append(out, b.String())
}

// unquote reads a quoted string at the start of s; anything after it must be parameters.
func unquote(s string) (string, bool) {
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		switch c := s[i]; c {
		case '\\':
			if i+1 >= len(s) || (s[i+1] != '"' && s[i+1] != '\\') {
				return "", false
			}
			i++
			b.WriteByte(s[i])
		case '"':
			rest := strings.TrimSpace(s[i+1:])
			if rest != "" && !strings.HasPrefix(rest, ";") {
				return "", false
			}
			return b.String(), true
		default:
			b.WriteByte(c)
		}
	}
	return "", false
}

func known(key string) bool {
	for _, m := range referralMembers {
		if key == m {
			return true
		}
	}
	return false
}

// safe reports whether v can be sent as an RFC 8941 string without escapes: printable ASCII
// with no '"' or '\'.
func safe(v string) bool {
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c < 0x20 || c > 0x7e || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}
