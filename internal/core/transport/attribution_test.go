package transport

import (
	"runtime"
	"strings"
	"testing"
)

func TestUserAgent(t *testing.T) {
	t.Parallel()
	want := "CloudinaryCLI/1.2.3 (Go; " + runtime.GOOS + "/" + runtime.GOARCH + ")"
	if got := UserAgent("1.2.3"); got != want {
		t.Errorf("UserAgent = %q, want %q", got, want)
	}
	if got := UserAgent(""); !strings.HasPrefix(got, "CloudinaryCLI/dev (Go; ") {
		t.Errorf("UserAgent(\"\") = %q", got)
	}
}

func TestReferral(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("m", 60)
	tests := []struct {
		name string
		env  map[string]string
		flag string
		want string
	}{
		{"nothing", nil, "", ""},
		{"claude code", map[string]string{"CLAUDECODE": "1"}, "", `surface="claude-code"`},
		{"claude code other value", map[string]string{"CLAUDECODE": "0"}, "", ""},
		{"claude entrypoint", map[string]string{"CLAUDE_CODE_ENTRYPOINT": "cli"}, "", `surface="claude-code"`},
		{"cursor", map[string]string{"CURSOR_TRACE_ID": "abc"}, "", `surface="cursor"`},
		{"cursor agent", map[string]string{"CURSOR_AGENT": "1"}, "", `surface="cursor"`},
		{"gemini", map[string]string{"GEMINI_CLI": "1"}, "", `surface="gemini-cli"`},
		{"codex", map[string]string{"CODEX_SANDBOX": "seatbelt"}, "", `surface="codex"`},
		{"first match wins", map[string]string{"CLAUDECODE": "1", "CURSOR_AGENT": "1"}, "", `surface="claude-code"`},
		{"env members", map[string]string{"CLAUDECODE": "1", "CLD_AGENT_REFERRAL": `model="opus-5", source="docs"`}, "",
			`surface="claude-code", model="opus-5", source="docs"`},
		{"tokens accepted", map[string]string{"CLD_AGENT_REFERRAL": `model=opus;q=1, source=docs`}, "", `model="opus", source="docs"`},
		{"flag beats env", map[string]string{"CLD_AGENT_REFERRAL": `model="env"`}, `source="flag"`, `source="flag"`},
		{"surface override", map[string]string{"CLAUDECODE": "1"}, `surface="my-tool", model="m"`, `surface="my-tool", model="m"`},
		{"unknown members dropped", nil, `model="m", user="alice", secret="x"`, `model="m"`},
		{"quote in value dropped", nil, `model="a\"b", source="ok"`, `source="ok"`},
		{"backslash in value dropped", nil, `model="a\\b", source="ok"`, `source="ok"`},
		{"non-ascii dropped", nil, `model="café", source="ok"`, `source="ok"`},
		{"comma inside quotes", nil, `model="a,b", source="ok"`, `model="a,b", source="ok"`},
		{"unterminated dropped", nil, `source="ok", model="abc`, `source="ok"`},
		{"junk after string dropped", nil, `model="a"x, source="ok"`, `source="ok"`},
		{"empty value dropped", nil, `model="", source=`, ""},
		{"case-insensitive keys", nil, `MODEL="m"`, `model="m"`},
		{"do not track", map[string]string{"DO_NOT_TRACK": "1", "CLAUDECODE": "1"}, `model="m"`, ""},
		{"cap drops source", map[string]string{"CLAUDECODE": "1"}, `model="` + long + `", source="` + long + `"`,
			`surface="claude-code", model="` + long + `"`},
		{"cap drops model", map[string]string{"CLAUDECODE": "1"}, `model="` + long + long + `", source="s"`,
			`surface="claude-code"`},
		{"cap drops everything", nil, `surface="` + strings.Repeat("s", 130) + `"`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := Referral(func(k string) string { return tt.env[k] }, tt.flag)
			if got != tt.want {
				t.Errorf("Referral = %q, want %q", got, tt.want)
			}
			if len(got) > 128 {
				t.Errorf("length %d", len(got))
			}
		})
	}
	if got := Referral(nil, `model="m"`); got != `model="m"` {
		t.Errorf("nil getenv: %q", got)
	}
}

func TestReferralIgnored(t *testing.T) {
	t.Parallel()
	env := func(v string) func(string) string {
		return func(k string) string {
			if k == "CLD_AGENT_REFERRAL" {
				return v
			}
			return ""
		}
	}
	for _, c := range []struct {
		env, flag, want string
	}{
		{"", "", ""},
		{"", "model=opus", ""},
		{"", `model="opus", source=docs`, ""},
		{"", "claude", "The --referral value was ignored: use model=<name>, source=<name>."},
		{"", "colour=blue", "The --referral value was ignored: use model=<name>, source=<name>."},
		{"opus", "", "The CLD_AGENT_REFERRAL value was ignored: use model=<name>, source=<name>."},
		{"opus", "model=x", ""},
		{"source=docs", "", ""},
	} {
		if got := ReferralIgnored(env(c.env), c.flag); got != c.want {
			t.Errorf("env %q flag %q: %q, want %q", c.env, c.flag, got, c.want)
		}
	}
}

// ReferralValues are the members Referral sends, by name; none with DO_NOT_TRACK.
func TestReferralValues(t *testing.T) {
	t.Parallel()
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	got := ReferralValues(env(map[string]string{"CLAUDECODE": "1", "CLD_AGENT_REFERRAL": `model="opus", source=docs, x=y`}), "")
	if len(got) != 3 || got["surface"] != "claude-code" || got["model"] != "opus" || got["source"] != "docs" {
		t.Errorf("values %v", got)
	}
	if got := ReferralValues(env(map[string]string{"CLAUDECODE": "1", "DO_NOT_TRACK": "1"}), "model=x"); got != nil {
		t.Errorf("DO_NOT_TRACK: %v", got)
	}
	if got := ReferralValues(nil, ""); got != nil {
		t.Errorf("nothing known: %v", got)
	}
	if got := ReferralValues(nil, "model=flag"); got["model"] != "flag" {
		t.Errorf("flag: %v", got)
	}
}
