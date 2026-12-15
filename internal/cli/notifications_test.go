package cli

import (
	"strings"
	"testing"
)

// The word `notifications`. Before the group existed it ran the old
// CLI's `cld admin notifications` method as a root shortcut (routeCompat). Now the new group
// takes the word: bare, with --help, and with its subcommands. An old command line, a
// positional word that is not a subcommand (a channel name, key=value), still runs as `cld admin
// notifications`, with the tip naming the new form, so no old script loses it. A word close to a
// subcommand is a typo, not a channel: unknown command, with the suggestion, and nothing sent.
func TestNotificationsWord(t *testing.T) {
	t.Parallel()
	// Bare: the group's help, no request.
	got, api := compatRun(t, nil, noRequest(t), "notifications")
	if got.code != 0 || !strings.Contains(got.stdout, "\n  receive ") || !strings.Contains(got.stdout, "\n  ack ") || len(api.requests()) != 0 {
		t.Errorf("bare: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	got, _ = compatRun(t, nil, noRequest(t), "notifications", "--help")
	if got.code != 0 || !strings.Contains(got.stdout, "24") || !strings.Contains(got.stdout, "compete") {
		t.Errorf("--help: exit %d, stdout %q", got.code, got.stdout)
	}
	// The new command: its flags, its request.
	got, api = compatRun(t, nil, answering(200, `{}`), "notifications", "receive", "--batch-id", "b1", "--json")
	if got.code != 0 || got.stdout != "[]\n" || len(api.requests()) != 1 ||
		api.requests()[0].URL.Path != "/v2/notifications/demo/messages" || api.requests()[0].URL.Query().Get("batch_id") != "b1" {
		t.Errorf("receive: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
	if tips := tipsOf(t, got.stderr); len(tips) != 0 {
		t.Errorf("receive tips %q", tips)
	}
	// The old forms: a channel as a positional word, and key=value.
	for _, args := range [][]string{{"notifications", "c1"}, {"notifications", "channel=c1", "max_messages=5"}} {
		got, api = compatRun(t, nil, answering(200, `{}`), append(args, "--json")...)
		if got.code != 0 || got.stdout != "{}\n" || len(api.requests()) != 1 ||
			api.requests()[0].URL.Query().Get("channel") != "c1" {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, got.code, got.stdout, got.stderr)
			continue
		}
		if tips := tipsOf(t, got.stderr); len(tips) != 2 || tips[0] != "Old form: ran as cld admin notifications." ||
			!strings.HasPrefix(tips[1], "New form: cld notifications receive ") {
			t.Errorf("%q tips %q", args, tips)
		}
	}
	// A typo of a subcommand: unknown command, suggestion, nothing sent.
	got, api = compatRun(t, nil, noRequest(t), "notifications", "recieve", "--json")
	if e := wantUsage(t, "recieve", got, api); !strings.Contains(e["fix"].(string), "receive") {
		t.Errorf("recieve fix %v", e["fix"])
	}
	// The old method is still there by its full name.
	got, api = compatRun(t, nil, answering(200, `{}`), "admin", "notifications", "c1", "--json")
	if got.code != 0 || len(api.requests()) != 1 {
		t.Errorf("admin notifications: exit %d, stderr %q", got.code, got.stderr)
	}
}

// A channel the old CLI read as `cld notifications <name>` whose name is now a subcommand (ack,
// receive) or close to one (acks): the error names the routes that still read it, and nothing
// is sent.
func TestNotificationsOldChannelRoute(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		args []string
		name string
	}{
		{[]string{"notifications", "acks"}, "acks"},
		{[]string{"notifications", "ack"}, "ack"},
		{[]string{"notifications", "receive"}, "receive"},
	} {
		got, api := compatRun(t, nil, noRequest(t), append(c.args, "--json")...)
		e := wantUsage(t, c.name, got, api)
		if fix, _ := e["fix"].(string); !strings.Contains(fix, "cld admin notifications "+c.name+".") ||
			!strings.Contains(fix, "cld notifications receive --channel "+c.name) {
			t.Errorf("%s: fix %q", c.name, fix)
		}
	}
}
