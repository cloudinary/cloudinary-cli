package cli

import (
	"strings"
	"testing"
)

// TestReferralIgnoredWarns: a --referral or CLD_AGENT_REFERRAL value that yields no member is
// not silently dropped: the run warns and names the form.
func TestReferralIgnoredWarns(t *testing.T) {
	t.Parallel()
	const flagWarning = "The --referral value was ignored: use model=<name>, source=<name>."
	const envWarning = "The CLD_AGENT_REFERRAL value was ignored: use model=<name>, source=<name>."
	for _, c := range []struct {
		env  map[string]string
		args []string
		want string
	}{
		{nil, []string{"whoami", "--referral", "claude", "--json"}, flagWarning},
		{nil, []string{"whoami", "--referral", "model=opus, source=docs", "--json"}, ""},
		{map[string]string{"CLD_AGENT_REFERRAL": "opus"}, []string{"whoami", "--json"}, envWarning},
		{map[string]string{"CLD_AGENT_REFERRAL": "model=opus"}, []string{"whoami", "--json"}, ""},
		{nil, []string{"whoami", "--referral", "claude"}, flagWarning},
	} {
		got := runOffline(c.env, c.args)
		if got.code != 0 {
			t.Errorf("%q: exit %d, stderr %q", c.args, got.code, got.stderr)
		}
		if c.want == "" && strings.Contains(got.stderr, "was ignored") || c.want != "" && !strings.Contains(got.stderr, c.want) {
			t.Errorf("%v %q: stderr %q, want warning %q", c.env, c.args, got.stderr, c.want)
		}
	}
}
