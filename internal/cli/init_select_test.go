package cli

import (
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/initcmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/interact"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/signin/signintest"
)

// cld init's question as an arrow-key selection, through cli.Execute, on a terminal the picker
// can draw on (stdin and stderr terminals, raw mode, a size), with the keys a person presses.

// keyInput is a terminal's input: each part is what one keypress (or a typed line) delivers;
// a Read shorter than the part keeps the rest for the next. After the last part, end of input.
type keyInput struct {
	mu    sync.Mutex
	parts []string
}

func (k *keyInput) Read(b []byte) (int, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.parts) == 0 {
		return 0, io.EOF
	}
	n := copy(b, k.parts[0])
	if n < len(k.parts[0]) {
		k.parts[0] = k.parts[0][n:]
	} else {
		k.parts = k.parts[1:]
	}
	return n, nil
}

// pickerTerminal makes rc's stdin and stderr a terminal the picker draws on, with keys as input.
func pickerTerminal(rc *runctx.Context, keys []string) {
	rc.Stdin = &keyInput{parts: append([]string(nil), keys...)}
	rc.StdinIsTerminal, rc.StderrIsTerminal = true, true
	rc.RawInput = func() (func(), error) { return func() {}, nil }
	rc.StderrSize = func() (int, int, bool) { return 100, 30, true }
	rc.EnableStderrVirtualTerminal = func() bool { return true }
}

const (
	downKey  = "\x1b[B"
	doneLine = "No Cloudinary credentials are set up. How do you want to connect? "
)

// The rows, their order and the first one under the cursor; the typed question is not asked.
// One Down and Enter is a temporary cloud; End and Enter, or Esc, is nothing.
func TestInitSelect(t *testing.T) {
	t.Parallel()
	e := newInitEnv(t)
	e.keys = []string{downKey, "\r"}
	got := e.run("init", "--json")
	if got.code != 0 || e.api.creates() != 1 || !strings.Contains(got.stdout, `"action":"created"`) {
		t.Fatalf("claimable: exit %d %q %q", got.code, got.stdout, got.stderr)
	}
	frame := stripped(got.stderr)
	for _, want := range []string{"No Cloudinary credentials are set up.\r\nHow do you want to connect?\r\n" +
		"> Sign in with a browser    use a Cloudinary account you have\r\n" +
		"  Create a temporary cloud  works at once; claim it within 24 hours to keep it\r\n" +
		"  Use an API key            paste a CLOUDINARY_URL; not shown, kept in the config file\r\n" +
		"  Do nothing\r\n", doneLine + "Create a temporary cloud\r\n"} {
		if !strings.Contains(frame, want) {
			t.Errorf("stderr lacks %q:\n%q", want, frame)
		}
	}
	if strings.Contains(got.stderr, initcmd.Question) {
		t.Error("the typed question was asked too")
	}
	// The keychain is usable: the API-key row says so.
	kc := newInitEnv(t)
	kc.kcOK = true
	kc.keys = []string{"G", "\r"}
	if r := kc.run("init"); !strings.Contains(stripped(r.stderr), "kept in the keychain") {
		t.Errorf("keychain row: %q", r.stderr)
	}
	for name, keys := range map[string][]string{"End, Enter": {"G", "\r"}, "Esc": {"\x1b"}, "q": {"q"}, "d, Enter": {"d", "\r"}} {
		n := newInitEnv(t)
		n.keys = keys
		r := n.run("init", "--json")
		if r.code != 0 || !strings.Contains(r.stdout, `"action":""`) || n.api.all() != 0 || !strings.Contains(r.stderr, "cld login") {
			t.Errorf("%s: exit %d %q %q", name, r.code, r.stdout, r.stderr)
		}
		if entries, _ := os.ReadDir(n.home); len(entries) != 0 {
			t.Errorf("%s: the home has %d entries", name, len(entries))
		}
	}
	// A digit only moves: 2 then input ends is a cancel, nothing created.
	moved := newInitEnv(t)
	moved.keys = []string{"2"}
	if r := moved.run("init", "--json"); r.code != 0 || moved.api.all() != 0 {
		t.Errorf("a digit chose: %q", r.stderr)
	}
}

// The API-key row leads to the hidden prompt, which gets the whole pasted line after the pick.
func TestInitSelectPaste(t *testing.T) {
	t.Parallel()
	const pastedSecret = "pastedSECRETvalue000077"
	e := newInitEnv(t)
	e.keys = []string{"3", "\r", "cloudinary://111122223333444:" + pastedSecret + "@mine\n"}
	r := e.run("init", "--json")
	if r.code != 0 || !strings.Contains(r.stdout, `"action":"connected"`) || !strings.Contains(r.stdout, `"default":"made"`) ||
		strings.Contains(r.stdout+r.stderr, pastedSecret) {
		t.Errorf("paste: exit %d %q %q", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stderr, initcmd.PasteQuestion) {
		t.Errorf("no paste prompt: %q", r.stderr)
	}
}

// With --env-file the sign-in row is left out, with a dimmed note saying why.
func TestInitSelectEnvFile(t *testing.T) {
	t.Parallel()
	e := newInitEnv(t)
	e.keys = []string{"\x1b"}
	r := e.run("init", "--env-file", filepath.Join(e.work, ".env"), "--json")
	frame := stripped(r.stderr)
	if r.code != 0 || strings.Contains(frame, "Sign in with a browser") || !strings.Contains(frame, "How do you want to connect?\r\n"+initcmd.SelectEnvFileNote+"\r\n> Create a temporary cloud") {
		t.Errorf("env-file: %d %q", r.code, frame)
	}
}

// CLD_PLAIN_PROMPTS (and TERM=dumb) keep the typed question, word for word.
func TestInitSelectPlain(t *testing.T) {
	t.Parallel()
	for _, env := range []map[string]string{{interact.PlainPromptsEnv: "1"}, {"TERM": "dumb"}} {
		e := newInitEnv(t)
		e.env = env
		e.keys = []string{"nothing\n"}
		r := e.run("init", "--json")
		if r.code != 0 || !strings.Contains(r.stderr, initcmd.Question+" [account/paste/claimable/nothing] ") || strings.Contains(r.stderr, "How do you want") {
			t.Errorf("%v: %d %q", env, r.code, r.stderr)
		}
	}
}

// Enter at once signs in (sign-in is under the cursor at the start); login's own picker chooses
// two environments, and the default question is a selection too, first row under the cursor.
func TestInitSelectSignIn(t *testing.T) {
	t.Parallel()
	r := newSigninRig(t, false)
	threeCustomers(r)
	res := r.run(t, runOpts{open: signintest.Browser(), terminal: true, keys: []string{"\r", " ", "j", " ", "\r", "j", "\r"}}, "init", "--json")
	if res.code != 0 {
		t.Fatalf("exit %d\n%s", res.code, res.stderr)
	}
	obj := initRecordOf(t, res)
	if obj["name"] != "staging" || obj["action"] != "signed in" || obj["default"] != "made" {
		t.Errorf("record %v", obj)
	}
	frame := stripped(res.stderr)
	for _, want := range []string{doneLine + "Sign in with a browser\r\n", initcmd.DefaultQuestion + "\r\n> demo\r\n  staging\r\n",
		initcmd.DefaultQuestion + " staging\r\n"} {
		if !strings.Contains(frame, want) {
			t.Errorf("stderr lacks %q:\n%q", want, frame)
		}
	}
	if p := r.profiles(t); p.Default() != "staging" {
		t.Errorf("default %q", p.Default())
	}
	// Esc at the default question: nothing saved, the sign-in revoked, exit 0.
	esc := newSigninRig(t, false)
	threeCustomers(esc)
	res = esc.run(t, runOpts{open: signintest.Browser(), terminal: true, keys: []string{"\r", " ", "j", " ", "\r", "\x1b"}}, "init", "--json")
	if res.code != 0 || initRecordOf(t, res)["action"] != "" {
		t.Fatalf("esc: exit %d %s\n%s", res.code, res.stdout, res.stderr)
	}
	esc.nothingSaved(t)
	if len(esc.srv.Revoked()) != 1 {
		t.Errorf("revoked %d", len(esc.srv.Revoked()))
	}
}

// ansiSeq is one escape sequence: CSI (colour, cursor moves, erases, cursor shown or hidden).
var ansiSeq = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

// stripped is stderr without escape sequences (colour, cursor moves, erases).
func stripped(s string) string { return ansiSeq.ReplaceAllString(s, "") }
