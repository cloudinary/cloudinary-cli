// Package runctx holds the run context: everything a command and the runner are given.
//
// Only cmd/cld/main.go reads the process (os.Stdin, os.Stdout, os.Stderr, the environment and
// terminal state); it builds a Context and passes it down. Everything else reads from the
// Context, which keeps commands testable and makes it impossible for behaviour to depend on
// process state that was not injected.
package runctx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/fsname"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Options are the parsed global options.
type Options struct {
	// JSON is --json: data as one JSON document; turns on the summary line.
	JSON bool
	// NDJSON is --ndjson: one JSON object per line.
	NDJSON bool
	// IDs is -q, --ids: IDs only.
	IDs bool
	// Null is -0, --null: NUL-separated IDs; implies IDs.
	Null bool
	// Fields is --fields: limits the fields in the output.
	Fields []string
	// FieldsSet reports whether --fields was given, even with an empty value.
	FieldsSet bool
	// JQ is --jq: a jq expression applied to the data; implies JSON.
	JQ string
	// JQSet reports whether --jq was given, even with an empty value.
	JQSet bool
	// Quiet is --quiet: no progress, no hints, no summary line.
	Quiet bool
	// NoInput is --no-input, also spelled --non-interactive: never prompt.
	NoInput bool
	// Yes is --yes: confirms destructive actions.
	Yes bool
	// DryRun is --dry-run: plan only.
	DryRun bool
	// Help is --help.
	Help bool
	// Version is --version.
	Version bool
	// Profile is --profile, or the old root-position -C/--config_saved: a saved configuration.
	Profile string
	// ProfileSet reports whether --profile was given, even with an empty value.
	ProfileSet bool
	// Timeout is --timeout: the limit for one request; used only when TimeoutSet.
	Timeout time.Duration
	// TimeoutSet reports whether --timeout was given.
	TimeoutSet bool
	// MaxWait is --max-wait: the longest rate-limit wait; used only when MaxWaitSet.
	MaxWait time.Duration
	// MaxWaitSet reports whether --max-wait was given.
	MaxWaitSet bool
	// Referral is --referral: agent attribution; overrides CLD_AGENT_REFERRAL.
	Referral string
}

// Context is what the runner and every command are given. Nothing outside cmd/cld/main.go
// reads os.Stdin/os.Stdout/os.Getenv or terminal state directly.
//
// The zero value is usable: it has no streams, an empty environment and a background context.
type Context struct {
	// Ctx is cancelled on Ctrl-C. Read it through the Context method, which tolerates nil.
	Ctx context.Context
	// Stdin is the standard input stream.
	Stdin io.Reader
	// Stdout carries only data.
	Stdout io.Writer
	// Stderr carries everything else, including the JSON summary line.
	Stderr io.Writer
	// StdinIsTerminal reports whether stdin is a terminal, as detected by main.
	StdinIsTerminal bool
	// StdoutIsTerminal reports whether stdout is a terminal, as detected by main.
	StdoutIsTerminal bool
	// StderrIsTerminal reports whether stderr is a terminal, as detected by main.
	StderrIsTerminal bool
	// TerminalWidth returns the width in columns of the terminal stdout is, and whether it could
	// be read. main sets it; nil means it cannot be read. Only a run with stdout on a terminal
	// calls it: bare `cld` to draw the welcome screen, and a table styled for that terminal to
	// fit it.
	TerminalWidth func() (int, bool)
	// StderrWidth does the same for the terminal stderr is. main sets it; nil means it cannot
	// be read. Only a run that draws a live progress line on stderr calls it.
	StderrWidth func() (int, bool)
	// LiveProgress, when set, is offered each plain progress event (not with --json, --jq or
	// --quiet) with its plain line, without the newline; when it returns true it has shown the
	// event and Progress writes nothing. The runner sets it when stderr is a terminal, to draw
	// a live line there (internal/core/progress).
	LiveProgress func(event string, fields []output.Field, plain string) bool
	// EnableVirtualTerminal turns on escape-sequence processing for stdout on a Windows console
	// and reports whether it is on. main sets it; nil means it cannot be turned on. Only a run
	// on a Windows terminal calls it, to style stdout (package style) or draw the welcome screen.
	EnableVirtualTerminal func() bool
	// EnableStderrVirtualTerminal does the same for stderr. main sets it; nil means it cannot
	// be turned on. Only a run on Windows that styles stderr (package style) calls it.
	EnableStderrVirtualTerminal func() bool
	// OpenURL opens an address in the person's browser and does not wait. main sets it to the
	// platform's opener; nil (every test) opens nothing, so no test can open a real browser.
	OpenURL func(url string) error
	// RawInput puts the terminal stdin is in raw mode (keys arrive byte by byte, unechoed) and
	// returns the function that restores it. main sets it when stdin is a terminal; nil means
	// raw mode is not available. Only an interactive picker (interact) calls it.
	RawInput func() (restore func(), err error)
	// StderrSize returns the width and height in cells of the terminal stderr is, and whether
	// they could be read. main sets it; nil cannot. Only an interactive picker calls it.
	StderrSize func() (width, height int, ok bool)
	// ReadHidden reads one line from stdin with the terminal's echo turned off, for an answer
	// that is a secret, and returns it without its line ending. main sets it when stdin is a
	// terminal; nil reads an ordinary line from Stdin (tests). Only interact.AskHidden calls it,
	// and only in a run that may prompt.
	ReadHidden func() (string, error)
	// LookupEnv looks up an environment variable; it may be nil, which means an empty environment.
	LookupEnv func(key string) (string, bool)
	// Options are the parsed global options.
	Options Options
	// OutputWhole reports that this run's stdout will carry every field of every record or item
	// of the result: --json or --ndjson, with no --jq and no --fields naming fields. The runner,
	// which alone resolves the output mode, sets it before the command runs; false in any other
	// mode (a table, -q, -0, a projection) and in a context the runner did not run. A command
	// asks it when what it does after the result is written depends on all of it being there,
	// such as acknowledging the notifications the result reports.
	OutputWhole bool
	// SecretSink receives each value declared secret with DeclareSecret. The runner sets it to
	// its masking registry, so the value is masked on both streams from then on, unless it is
	// shorter than 8 bytes after removing surrounding spaces, which the runner drops; nil
	// drops every value. Commands call DeclareSecret rather than this field.
	SecretSink func(secret string)
	// Mask, when set, returns a text with every value declared secret so far masked. The
	// runner sets it to its masking registry's; nil masks nothing. It is for text that is cut
	// short before it reaches a stream (a server's message in an error), so the cut never
	// leaves a part of a secret the masker would not recognise.
	Mask func(string) string

	// CredentialsURL is the cloudinary:// address given with the old root-position -c/--config;
	// the runner sets it and has already declared it secret.
	CredentialsURL string
	// HomeDir is the user's home directory, where the old CLI's config file is looked for when
	// CLOUDINARY_HOME is unset; "" looks it up with os.UserHomeDir. NewTest sets a directory that
	// does not exist, so tests never read the real one.
	HomeDir string
	// Names, when set, answers which names a directory's file system keeps as one file
	// (tests set fsname.Simulated or fsname.NewFS); nil reads the file system (never writing),
	// once per directory per run.
	// Read it through FileNames.
	Names *fsname.Names
	// GOOS is the platform whose per-OS rules the run follows, as runtime.GOOS names it; "" is
	// runtime.GOOS. Only tests set it, to exercise another platform's rules on this machine:
	// the cache directory (CacheDir), the file names a download or pull can write, the home
	// directory git reads on Windows (cld init), and when a terminal is styled (on Windows,
	// only Windows Terminal with escape sequences on).
	GOOS string
	// Version is the CLI version sent in User-Agent; "" is "dev".
	Version string
	// HTTP, when set, replaces the client's HTTP sender (tests).
	HTTP transport.Doer
	// Now, when set, replaces the client's clock (tests).
	Now func() time.Time
	// Sleep, when set, replaces the client's rate-limit wait (tests).
	Sleep Sleeper
	// Keychain is the keychain that holds the secrets of configurations saved there. main sets
	// keychain.System(); tests set a fake. nil is no keychain: every call fails with
	// keychain.ErrUnavailable. Read it through KeychainStore. Nothing calls it unless a command
	// resolves or changes a configuration saved in the keychain.
	Keychain keychain.Store
	// KeychainAvailable reports, without calling the keychain, whether one may be used here
	// (keychain.SystemAvailable in main). nil is false. Read it through KeychainUsable.
	KeychainAvailable func() bool

	// lazyState holds the credentials and client resolved for this run; see Credentials.
	lazyState *lazy
}

// KeychainStore returns the run's keychain: Keychain, or a store that fails every call with
// keychain.ErrUnavailable when it is nil. All keychain calls of a run share one deadline,
// keychain.Limit after the first of them, so a command
// never waits on a slow keychain longer than that in all. Once a call of the run has timed out
// (ErrTimeout, or a deadline passed), every later call of the run fails with ErrTimeout at once,
// so a command never waits on a silent keychain more than once; KeychainTimedOut
// reports it.
func (c *Context) KeychainStore() keychain.Store {
	if c == nil {
		return noKeychain{}
	}
	var inner keychain.Store = noKeychain{}
	if c.Keychain != nil {
		inner = c.Keychain
	}
	return runKeychain{inner: inner, l: c.state(), scope: c.keychainScope()}
}

// KeychainStoreBudget returns a store like KeychainStore, except that its calls share a
// deadline of their own, keychain.Limit after the first of them, instead of the run's: for
// keychain work that comes again later in a long command (a sign-in's refresh, every few
// minutes of a long upload), which the run's single deadline would refuse. After a timeout in
// the run it calls nothing, as KeychainStore.
func (c *Context) KeychainStoreBudget() keychain.Store {
	if c == nil {
		return noKeychain{}
	}
	var inner keychain.Store = noKeychain{}
	if c.Keychain != nil {
		inner = c.Keychain
	}
	return runKeychain{inner: inner, l: c.state(), scope: c.keychainScope(), budget: &kcBudget{}}
}

// kcBudget is a keychain deadline of its own (KeychainStoreBudget).
type kcBudget struct {
	once     sync.Once
	deadline time.Time
}

// keychainScope is the keychain scope of the run's config directory (config.KeychainScope),
// worked out once per run.
func (c *Context) keychainScope() string {
	l := c.state()
	l.scopeOnce.Do(func() { l.scope = config.KeychainScope(c.Getenv, c.HomeDir) })
	return l.scope
}

// KeychainAccount is the keychain account (service keychain.Service) that KeychainStore uses
// for entry, a configuration's name or config.ClaimEntry of it: entry in the default config
// directory, "<scope>/<entry>" in another (keychain.Account). Messages that name an entry for a
// person to find or delete use it.
func (c *Context) KeychainAccount(entry string) string {
	if c == nil {
		return entry
	}
	return keychain.Account(c.keychainScope(), entry)
}

// KeychainTimedOut reports whether a keychain call of this run has timed out.
func (c *Context) KeychainTimedOut() bool {
	return c != nil && c.lazyState != nil && c.lazyState.kcTimedOut.Load()
}

// runKeychain is the run's keychain: its calls share the run's keychain deadline, and it stops
// calling after a timeout. Callers name entries by configuration name (or claim entry); it
// calls inner with the account of that name in the run's config directory (KeychainAccount).
type runKeychain struct {
	inner keychain.Store
	l     *lazy
	scope string
	// budget, when set, replaces the run's shared deadline (KeychainStoreBudget).
	budget *kcBudget
}

// bound returns ctx limited by the run's keychain deadline, started by the run's first call,
// or by the store's own budget.
func (k runKeychain) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	if k.budget != nil {
		k.budget.once.Do(func() { k.budget.deadline = time.Now().Add(keychain.Limit) })
		return context.WithDeadline(ctx, k.budget.deadline)
	}
	k.l.kcStart.Do(func() { k.l.kcDeadline = time.Now().Add(keychain.Limit) })
	return context.WithDeadline(ctx, k.l.kcDeadline)
}

func (k runKeychain) note(err error) error {
	if errors.Is(err, keychain.ErrTimeout) || errors.Is(err, context.DeadlineExceeded) {
		k.l.kcTimedOut.Store(true)
	}
	return err
}

func (k runKeychain) Get(ctx context.Context, name string) (string, error) {
	if k.l.kcTimedOut.Load() {
		return "", keychain.ErrTimeout
	}
	ctx, cancel := k.bound(ctx)
	defer cancel()
	v, err := k.inner.Get(ctx, keychain.Account(k.scope, name))
	return v, k.note(err)
}

func (k runKeychain) Set(ctx context.Context, name, secret string) error {
	if k.l.kcTimedOut.Load() {
		return keychain.ErrTimeout
	}
	ctx, cancel := k.bound(ctx)
	defer cancel()
	return k.note(k.inner.Set(ctx, keychain.Account(k.scope, name), secret))
}

func (k runKeychain) Delete(ctx context.Context, name string) error {
	if k.l.kcTimedOut.Load() {
		return keychain.ErrTimeout
	}
	ctx, cancel := k.bound(ctx)
	defer cancel()
	return k.note(k.inner.Delete(ctx, keychain.Account(k.scope, name)))
}

// KeychainUsable reports whether a keychain may be used in this run, from KeychainAvailable;
// it never calls the keychain.
func (c *Context) KeychainUsable() bool {
	return c != nil && c.KeychainAvailable != nil && c.KeychainAvailable()
}

// noKeychain is the keychain of a run that has none.
type noKeychain struct{}

func (noKeychain) Get(context.Context, string) (string, error) { return "", keychain.ErrUnavailable }
func (noKeychain) Set(context.Context, string, string) error   { return keychain.ErrUnavailable }
func (noKeychain) Delete(context.Context, string) error        { return keychain.ErrUnavailable }

// DeclareSecret declares value secret for the rest of the run: the runner masks it wherever it
// would appear on stdout or stderr. A command calls it before the value can reach any
// output, such as a token it read or a flag value that is a credential. The runner masks only
// values of 8 bytes or more after removing surrounding spaces: a shorter value would be masked
// inside unrelated output, such as a number in the summary line. It is safe on a nil
// Context and with no SecretSink, where it does nothing.
func (c *Context) DeclareSecret(value string) {
	if c == nil || c.SecretSink == nil {
		return
	}
	c.SecretSink(value)
}

// Progress reports one progress event of long work on stderr:
//
//   - with --quiet, nothing;
//   - with --json (or --jq), one compact JSON object on one line: {"event":"<event>", then the
//     fields in the order given};
//   - otherwise one plain line: "<event>: name=value name=value", or "<event>" with no fields.
//     A string value is written as is, any other value as compact JSON; control characters
//     in a value (newlines and tabs included) are written out as text (style.Visible), so a
//     file name cannot drive the terminal or break the line. When LiveProgress is set and takes the event, it is
//     shown there instead (a live line on a terminal).
//
// CLD_NO_SUMMARY does not affect it: it only drops the summary line. Each event is written
// with a single Write of a whole line, so concurrent events never interleave on the runner's
// stream writer. The runner writes the summary line after the command returns, so the summary
// line stays the last line on stderr. It is safe on a nil Context and with no Stderr, where it
// does nothing; a write error is ignored, as progress is not data.
func (c *Context) Progress(event string, fields ...output.Field) {
	if c == nil || c.Options.Quiet {
		return
	}
	c.progress(event, fields)
}

// Notice reports one event for a person or a machine to act on, also with --quiet: the one
// thing a caller must see to go on, such as the sign-in address cld login waits on, which a
// quiet run would otherwise wait on without showing. With --json (or --jq) it is the event as
// Progress writes it; otherwise it is text, lines for a person, each written out as text
// (style.Visible) so a value cannot drive the terminal. It is written in one piece.
func (c *Context) Notice(event string, text []string, fields ...output.Field) {
	if c == nil || c.Stderr == nil {
		return
	}
	if c.Options.JSON || c.Options.JQSet {
		_, _ = c.Stderr.Write(append(progressJSON(event, fields), '\n'))
		return
	}
	var b strings.Builder
	for _, l := range text {
		b.WriteString(style.Visible(l))
		b.WriteByte('\n')
	}
	if c.LiveProgress != nil {
		// Not a status: the live writer clears its line and writes this as kept text.
		if c.LiveProgress(event, fields, strings.TrimSuffix(b.String(), "\n")) {
			return
		}
	}
	_, _ = c.Stderr.Write([]byte(b.String()))
}

// progress writes one event (Progress).
func (c *Context) progress(event string, fields []output.Field) {
	if c.Stderr == nil {
		return
	}
	var line []byte
	if c.Options.JSON || c.Options.JQSet {
		line = progressJSON(event, fields)
	} else {
		line = progressText(event, fields)
		if c.LiveProgress != nil && c.LiveProgress(event, fields, string(line)) {
			return
		}
	}
	_, _ = c.Stderr.Write(append(line, '\n'))
}

// progressJSON is the --json form of an event. A value that cannot be marshalled is written
// as its fmt.Sprint text, so the event is never lost.
func progressJSON(event string, fields []output.Field) []byte {
	all := append([]output.Field{{Name: "event", Value: event}}, fields...)
	if b, err := output.NewRecord("", all...).MarshalJSON(); err == nil {
		return b
	}
	for i := 1; i < len(all); i++ {
		if _, err := json.Marshal(all[i].Value); err != nil {
			all[i].Value = fmt.Sprint(all[i].Value)
		}
	}
	b, err := output.NewRecord("", all...).MarshalJSON()
	if err != nil {
		b, _ = json.Marshal(map[string]string{"event": event})
	}
	return b
}

// progressText is the plain form of an event.
func progressText(event string, fields []output.Field) []byte {
	var b strings.Builder
	b.WriteString(event)
	for i, f := range fields {
		if i == 0 {
			b.WriteString(":")
		}
		b.WriteString(" " + f.Name + "=" + style.Visible(progressValue(f.Value)))
	}
	return []byte(b.String())
}

// progressValue is a value as plain text: a string as is, nil as "", anything else as compact
// JSON, or its fmt.Sprint text when it cannot be marshalled.
func progressValue(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Sprint(v)
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// FileNames is the run's answer to which names a directory's file system keeps as one file:
// Names, else one that reads the file system (never writing), each directory once per run.
func (c *Context) FileNames() *fsname.Names {
	if c.Names != nil {
		return c.Names
	}
	l := c.state()
	l.namesOnce.Do(func() { l.names = fsname.New(c.GOOSName()) })
	return l.names
}

// Getenv returns the value of the environment variable key, or "" when it is unset or
// LookupEnv is nil.
func (c *Context) Getenv(key string) string {
	if c == nil || c.LookupEnv == nil {
		return ""
	}
	v, _ := c.LookupEnv(key)
	return v
}

// Context returns c.Ctx, or context.Background() when it is nil.
func (c *Context) Context() context.Context {
	if c == nil || c.Ctx == nil {
		return context.Background()
	}
	return c.Ctx
}

// NoColor reports whether NO_COLOR is set to a non-empty value (https://no-color.org).
// Only the welcome screen of bare `cld` on a terminal has colour; NO_COLOR turns it off.
func (c *Context) NoColor() bool {
	return c.Getenv("NO_COLOR") != ""
}

// ErrOffline is the error of the HTTP sender NewTest installs: a test that reaches the network
// without injecting its own sender fails with NETWORK instead of making a real call.
var ErrOffline = errors.New("runctx: no network in tests; set Context.HTTP to a fake sender")

// offline is the HTTP sender of a test context: it refuses every request.
type offline struct{}

// Do refuses req.
func (offline) Do(*http.Request) (*http.Response, error) { return nil, ErrOffline }

// testHomes numbers the absent home directories NewTest hands out.
var testHomes atomic.Int64

// absentHome returns a path under the temporary directory that nothing creates: a home
// directory with no config file in it, which config reads as no saved configurations.
func absentHome() string {
	n := testHomes.Add(1)
	return filepath.Join(os.TempDir(), "cld-test-home-absent-"+strconv.Itoa(os.Getpid())+"-"+strconv.FormatInt(n, 10))
}

// NewTest builds a context for tests: stdin reads the given string, stdout and stderr are the
// returned buffers, no stream is a terminal, the environment is a copy of the given map (nil
// means empty), Ctx is context.Background(), and Options is zero.
//
// Tests never touch the real home directory or the network: HomeDir is a fresh path under the
// temporary directory that does not exist (so there are no saved configurations; set HomeDir
// to a t.TempDir() to add some), and HTTP is a sender that refuses every request with
// ErrOffline (set HTTP to a fake to answer requests).
func NewTest(stdin string, env map[string]string) (rc *Context, stdout, stderr *bytes.Buffer) {
	envCopy := make(map[string]string, len(env))
	for k, v := range env {
		envCopy[k] = v
	}
	stdout = new(bytes.Buffer)
	stderr = new(bytes.Buffer)
	rc = &Context{
		Ctx:    context.Background(),
		Stdin:  strings.NewReader(stdin),
		Stdout: stdout,
		Stderr: stderr,
		LookupEnv: func(key string) (string, bool) {
			v, ok := envCopy[key]
			return v, ok
		},
		HomeDir: absentHome(),
		HTTP:    offline{},
	}
	return rc, stdout, stderr
}
