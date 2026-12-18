package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/apicmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/mask"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/summary"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
	buildinfo "github.com/cloudinary/cloudinary-cli/v2/internal/version"
)

// RunFunc is a command: it returns data or a typed error and never writes to a stream.
type RunFunc func(rc *runctx.Context, args []string) (output.Result, error)

// runState is the state of one run. It travels in the cobra commands' context, so nothing is
// global and runs can happen concurrently.
type runState struct {
	rc         *runctx.Context
	result     output.Result
	parsed     bool           // flags were parsed without error, so rc.Options is reliable
	flagFailed bool           // flag parsing stopped with an error
	helpFor    *cobra.Command // set when the run is a help request
	helpErr    error          // set when help was asked for an unknown command
	mode       outputMode     // the resolved output mode, set before the command runs
	query      *output.Query  // the compiled --jq expression, or nil
	secrets    *mask.Registry // the run's secrets; values are masked with it before rendering
	// next is the first result's Next, kept by run when the mode follows pages (-q, -0 and
	// --ndjson); nil otherwise.
	next func() (output.Result, error)
	// pre is what the argument pre-pass took out of the command line (-C, -c).
	pre prepassed
	// idDefault is set when the command prints its IDs by default (withIDDefault).
	idDefault bool
	// defaults are the columns of the command's default table (withDefaultFields), and
	// declared the fields --fields was checked against; render drops the declared fields that
	// are not defaults from a table when no --fields is given.
	defaults, declared []string
	// compatTips are the tips of an old form routed to `cld admin` or `cld uploader`
	// (routeCompat), added to the command's result.
	compatTips []string
	// shortened is set when a table on a terminal had a value shortened to fit, so the run
	// adds output.ShortenedTip.
	shortened bool
	// live is the run's live progress line on stderr, or nil (live.go).
	live *liveStderr
	// argv is the command line cobra parses, after the pre-passes, so an error about a stray
	// argument can see the word before it (strayBoolean).
	argv []string
}

type stateKey struct{}

// stateOf returns the run state carried by cmd's context, or an empty one outside a run.
func stateOf(cmd *cobra.Command) *runState {
	if ctx := cmd.Context(); ctx != nil {
		if st, ok := ctx.Value(stateKey{}).(*runState); ok {
			return st
		}
	}
	return &runState{rc: &runctx.Context{}}
}

// call rejects an empty --jq or --fields, and --fields all with other names; resolves the
// output mode, checks --fields against the command's declared fields and compiles --jq, then
// runs fn with the run context and keeps its result. An empty --jq or --fields, all with other
// names, a rejected flag combination, an unknown --fields name or an invalid --jq is a USAGE
// error, checked in that order, and fn never runs. --fields all alone selects nothing: every
// field the records have is kept, with no default columns. With no declared fields, --fields
// is checked against the result after fn returns (in render). With lenient, the declared
// fields are not checked before fn runs: they are only listed in help and fixes (see
// withLenientFields).
func (st *runState) call(fn RunFunc, args, declared []string, lenient bool) error {
	st.parsed = true
	if err := checkEmpty(st.rc.Options, declared); err != nil {
		return err
	}
	all, err := fieldsAll(st.rc.Options.Fields)
	if err != nil {
		return err
	}
	if all {
		// --fields all: every field the records have, as with no --fields and no default
		// columns. For a command whose fields are lenient or not declared, that is everything
		// its data has.
		st.rc.Options.Fields = nil
	}
	st.declared = declared
	if err := st.applyCredentialOptions(); err != nil {
		return err
	}
	mode, err := resolveMode(st.rc.Options)
	if err != nil {
		return err
	}
	// A command declared with withIDDefault prints its IDs, as -q does, when no machine flag and
	// no --fields is given. This is fixed per command, never by who runs it.
	if mode == modeTable && st.idDefault && !st.rc.Options.FieldsSet {
		mode = modeIDs
	}
	st.mode = mode
	if len(declared) > 0 && !lenient && st.rc.Options.FieldsSet {
		if err := output.CheckFields(st.rc.Options.Fields, declared); err != nil {
			return err
		}
	}
	if st.rc.Options.JQSet {
		q, err := output.CompileJQ(st.rc.Options.JQ)
		if err != nil {
			return err
		}
		st.query = q
	}
	st.rc.OutputWhole = st.outputWhole()
	res, err := fn(st.rc, args)
	st.result = res
	return err
}

// command builds a cobra command that runs fn through the runner. Attach the field names its
// records have with withFields, so --fields is checked before fn runs.
func command(use, short string, fn RunFunc) *cobra.Command {
	return &cobra.Command{
		Use:   use,
		Short: short,
		RunE: func(cmd *cobra.Command, args []string) error {
			st := stateOf(cmd)
			st.idDefault = idDefault(cmd)
			st.defaults = defaultFields(cmd)
			return st.call(fn, args, declaredFields(cmd), lenientFields(cmd))
		},
	}
}

// fieldsAnnotation is the cobra annotation that holds a command's declared field names,
// comma-separated.
const fieldsAnnotation = "cld:fields"

// withFields declares the field names of cmd's records, in order, and returns cmd. A name must
// be non-empty and have no comma (--fields could not name it); anything else is a programming
// error and panics.
func withFields(cmd *cobra.Command, names ...string) *cobra.Command {
	for _, n := range names {
		if n == "" || strings.Contains(n, ",") {
			panic(fmt.Sprintf("withFields(%q): field name %q is empty or has a comma", cmd.Name(), n))
		}
	}
	if cmd.Annotations == nil {
		cmd.Annotations = make(map[string]string)
	}
	cmd.Annotations[fieldsAnnotation] = strings.Join(names, ",")
	return cmd
}

// lenientAnnotation is the cobra annotation set on a command whose declared fields are not
// checked before it runs.
const lenientAnnotation = "cld:fields-lenient"

// withLenientFields declares the field names of cmd's data, as withFields does, for help and
// fixes, but --fields does not reject a name that is not among them: the command's data, such
// as a server's response, can carry optional and undeclared fields. A raw result
// then keeps the named keys each item has. It returns cmd.
func withLenientFields(cmd *cobra.Command, names ...string) *cobra.Command {
	withFields(cmd, names...)
	cmd.Annotations[lenientAnnotation] = "true"
	return cmd
}

// lenientFields reports whether cmd's declared fields were declared with withLenientFields.
func lenientFields(cmd *cobra.Command) bool {
	return cmd.Annotations[lenientAnnotation] == "true"
}

// declaredFields returns the field names declared for cmd with withFields, or nil if it
// declared none.
func declaredFields(cmd *cobra.Command) []string {
	v := cmd.Annotations[fieldsAnnotation]
	if v == "" {
		return nil
	}
	return strings.Split(v, ",")
}

// defaultFieldsAnnotation is the cobra annotation that holds the columns of a command's
// default table, comma-separated.
const defaultFieldsAnnotation = "cld:default-fields"

// withDefaultFields declares the columns of cmd's default table: in table mode with no
// --fields, its records show these of the declared fields (withFields), and no other declared
// one; --fields all shows every field. names are in declared order, so the table shows them in
// the order given. Machine modes (--json, --ndjson, -q, -0, --jq) always have every field. Help
// lists the columns and the other fields. TestDefaultFieldsDeclared checks every command's set
// is a subset of its declared fields that holds its ID; nothing is checked at run time.
// It returns cmd.
func withDefaultFields(cmd *cobra.Command, names ...string) *cobra.Command {
	if cmd.Annotations == nil {
		cmd.Annotations = make(map[string]string)
	}
	cmd.Annotations[defaultFieldsAnnotation] = strings.Join(names, ",")
	return cmd
}

// defaultFields returns the columns declared for cmd with withDefaultFields, or nil.
func defaultFields(cmd *cobra.Command) []string {
	v := cmd.Annotations[defaultFieldsAnnotation]
	if v == "" {
		return nil
	}
	return strings.Split(v, ",")
}

// fieldsAllName is the --fields value that asks for every field.
const fieldsAllName = "all"

// fieldsAll reports whether names, the --fields value, is the keyword all alone. all with any
// other name, itself included, is USAGE: a field list either names fields or asks for all.
func fieldsAll(names []string) (bool, error) {
	found := false
	for _, n := range names {
		if strings.TrimSpace(n) == fieldsAllName {
			found = true
		}
	}
	if !found || len(names) == 1 {
		return found, nil
	}
	return false, usageError("--fields all cannot be combined with other field names.",
		"Pass --fields all alone for every field, or name only the fields you want, for example --fields public_id,format.")
}

// Execute runs one command line and returns the process exit code.
func Execute(ctx context.Context, rc *runctx.Context, args []string) int {
	return execute(ctx, rc, args)
}

// execute is Execute with extra commands added to the root; tests use it to add test-only
// commands. The extra commands must be fresh for each call.
func execute(ctx context.Context, rc *runctx.Context, args []string, extra ...*cobra.Command) int {
	if ctx == nil {
		ctx = context.Background()
	}
	if rc == nil {
		rc = &runctx.Context{}
	}
	run := *rc
	run.Ctx = ctx
	run.ResetLazy() // credentials and client are resolved afresh for each run
	if run.Version == "" {
		run.Version = buildinfo.Version
	}
	reg := mask.NewRegistry()
	envWarnings := registerEnvSecrets(reg, &run)
	// A command's DeclareSecret masks the value from then on, if it is long enough.
	run.SecretSink = func(secret string) { addSecret(reg, secret) }
	run.Mask = reg.Mask
	stdout := mask.NewWriter(orDiscard(rc.Stdout), reg)
	stderr := mask.NewWriter(orDiscard(rc.Stderr), reg)
	run.Stdout, run.Stderr = stdout, stderr
	// errOut is where the runner writes to stderr. On a terminal it is the live writer, which
	// draws progress as one line redrawn in place and clears it before any other write
	// (live.go); elsewhere it is the masking writer itself, and progress is plain lines.
	var errOut io.Writer = stderr
	var lw *liveStderr
	if rc.StderrIsTerminal {
		lw = newLiveStderr(stderr, &run, reg)
		run.Stderr, run.LiveProgress, errOut = lw, lw.progress, lw
	}
	stdoutFailed := false // after a failed stdout write, nothing more is written there
	defer func() {
		lw.end() // no live line is left behind, whatever the way out
		if !stdoutFailed {
			_ = stdout.Flush()
		}
		_ = stderr.Flush()
	}()

	// A shell's completion request is answered in its own path (complete.go): candidates on
	// stdout, nothing on stderr, no summary line, exit 0, and no credentials or network.
	if isCompletionRequest(args) {
		data := complete(ctx, completionEnv{getenv: run.Getenv, homeDir: run.HomeDir,
			declare: func(s string) { declareURL(reg, s) }}, args, extra)
		if writeStdout(stdout, data) != nil {
			stdoutFailed = true
		}
		return 0
	}
	st := &runState{rc: &run, secrets: reg, live: lw}
	data, notice, sum, err := st.run(ctx, args, extra)
	lw.end() // the command is done: clear its live line before stdout or the outcome
	if w := transport.ReferralIgnored(run.Getenv, run.Options.Referral); w != "" {
		envWarnings = append(envWarnings, w)
	}
	mode := resolveStderr(st.jsonOn(args), st.quietOn(args), run.Getenv(noSummaryEnv))
	// Text on stderr is styled for a person at a terminal. A --json run never is, even when
	// CLD_NO_SUMMARY turns its summary line into text: its stderr is the same everywhere.
	errStyle := style.Plain
	if (mode == stderrText || mode == stderrErrorsOnly) && !st.jsonOn(args) {
		errStyle = stderrStyle(&run)
	}
	fail := func(e *clierr.Error, sum summary.Summary) int {
		sum.OK, sum.Error = false, maskError(e, reg.Mask)
		sum.Warnings = runWarnings(envWarnings, run.Warnings(), sum.Warnings, reg.Mask)
		if len(sum.NextActions) == 0 {
			// A run that failed with no result of its own (a wait that ran out or was
			// interrupted) can still name what to run next (runctx.FailAction).
			sum.NextActions = run.FailActions()
		}
		writeStderr(errOut, mode, "", sum, errStyle)
		return clierr.ExitCode(e.Code)
	}
	if err != nil {
		e := classify(ctx, err)
		// Stdout is empty on failure, except for a batch's item outcomes when it failed as
		// PARTIAL or was stopped early by an error (Result.Stop, which is then the run's error);
		// sum then carries the item counts and hints. (The other exception is pages written before
		// a later page failed; see follow below.)
		if len(data) > 0 {
			if werr := writeStdout(stdout, data); werr != nil {
				stdoutFailed = true
				if !isClosedPipe(werr) {
					e = stdoutError(werr)
					sum = summary.Summary{}
				}
			} else {
				sum.Warnings = append(slices.Clip(sum.Warnings), st.afterData(ctx)...)
			}
		}
		return fail(e, sum)
	}
	if err := writeStdout(stdout, data); err != nil {
		stdoutFailed = true
		// A reader that closed stdout early is not a failure: stop quietly.
		if !isClosedPipe(err) {
			e := stdoutError(err)
			writeStderr(errOut, mode, "", summary.Summary{Error: maskError(e, reg.Mask), Warnings: envWarnings}, errStyle)
			return clierr.ExitCode(e.Code)
		}
	}
	if st.next != nil && !stdoutFailed {
		broken, err := st.follow(ctx, stdout, &sum)
		stdoutFailed = broken
		if err != nil {
			// The pages already written stay on stdout: they were streamed as they arrived.
			// Besides a failed or stopped batch, this is the one failure with data on stdout.
			return fail(classify(ctx, err), summary.Summary{Warnings: sum.Warnings})
		}
	}
	if !stdoutFailed {
		sum.Warnings = append(slices.Clip(sum.Warnings), st.afterData(ctx)...)
	}
	sum.Warnings = runWarnings(envWarnings, run.Warnings(), sum.Warnings, reg.Mask)
	writeStderr(errOut, mode, notice, sum, errStyle)
	return 0
}

// afterData runs the command's Result.AfterData, once its data is on stdout and before the
// summary, and returns its warnings. Nothing runs when the run was cancelled.
func (st *runState) afterData(ctx context.Context) []string {
	if st.result.AfterData == nil || ctx.Err() != nil {
		return nil
	}
	return st.result.AfterData()
}

// runWarnings joins the run's warnings in order: those about the environment, those the API
// client raised (masked, as they never pass through rendering), then the command's.
func runWarnings(env, client, command []string, maskFn func(string) string) []string {
	out := append([]string(nil), env...)
	for _, w := range client {
		out = append(out, maskFn(w))
	}
	return append(out, command...)
}

// declareURL registers a cloudinary:// address given on the command line with reg, and its
// secret part on its own, so neither can reach a stream.
func declareURL(reg *mask.Registry, u string) {
	addSecret(reg, u)
	addSecret(reg, strings.TrimSpace(u))
	if secret, ok := mask.URLSecret(strings.TrimSpace(u)); ok {
		addSecret(reg, secret)
	}
}

// secretEnv are the variables whose values are secret in every run.
var secretEnv = []string{"CLOUDINARY_URL", "CLOUDINARY_API_SECRET", config.AccountEnv}

// minSecretLen is the shortest value, in bytes after removing surrounding spaces, that the
// runner registers as a secret. A shorter value would be masked wherever its bytes appear, so
// a stray CLOUDINARY_API_SECRET=1 would turn "exit_code":1 in the summary line into invalid
// JSON. Real Cloudinary API secrets are 27 characters.
const minSecretLen = 8

// addSecret registers secret with reg when it is at least minSecretLen bytes long after
// removing surrounding spaces, and drops it otherwise. The registry itself has no minimum
// length; the runner applies this one to every value it registers, from the environment and
// from DeclareSecret. The cloudinary:// rule in package mask still masks the credential part
// of any cloudinary://key:secret@cloud URL whatever its length.
//
// Besides the raw value it registers the forms text can quote it in, when they differ: Go
// quoting (%q, strconv.Quote; used in error messages here and in pflag's) and JSON string
// escaping with and without HTML escaping, each without the outer quotes. Text that reaches a
// stream by any route (an error message, help, a framework message) is then masked even when
// the secret holds a quote, a backslash, a control character or <, > or &.
func addSecret(reg *mask.Registry, secret string) {
	if len(strings.TrimSpace(secret)) < minSecretLen {
		return
	}
	for _, form := range quotedForms(secret) {
		reg.Add(form)
	}
}

// quotedForms returns secret and the escaped forms addSecret registers, without duplicates.
func quotedForms(secret string) []string {
	unquote := func(q string) string { return strings.TrimSuffix(strings.TrimPrefix(q, `"`), `"`) }
	forms := []string{secret, unquote(strconv.Quote(secret))}
	var plain bytes.Buffer
	enc := json.NewEncoder(&plain)
	enc.SetEscapeHTML(false)
	if enc.Encode(secret) == nil {
		forms = append(forms, unquote(strings.TrimSuffix(plain.String(), "\n")))
	}
	if html, err := json.Marshal(secret); err == nil {
		forms = append(forms, unquote(string(html)))
	}
	slices.Sort(forms)
	return slices.Compact(forms)
}

// registerEnvSecrets registers with reg, before anything is written, the value of each
// variable in secretEnv, as given and with surrounding spaces removed, and the secret part of
// any of them that is a cloudinary://key:secret@cloud URL, so that part is masked even where
// it appears on its own. A value shorter than minSecretLen bytes is not registered: it is
// not masked on its own, though a short secret inside a cloudinary:// URL is still masked
// there by the URL rule.
//
// It returns one warning for each such secret too short to mask, naming the variable and
// never the value (masking has no length exemption, so the run says so): CLOUDINARY_API_SECRET
// when its value is shorter, and CLOUDINARY_URL when the secret part of its URL is.
func registerEnvSecrets(reg *mask.Registry, rc *runctx.Context) (warnings []string) {
	for _, name := range secretEnv {
		raw := rc.Getenv(name)
		addSecret(reg, raw)
		v := strings.TrimSpace(raw)
		addSecret(reg, v)
		secret, isURL := mask.URLSecret(v)
		if isURL {
			addSecret(reg, secret)
		}
		if s, ok := config.AccountURLSecret(v); ok {
			addSecret(reg, s)
		}
		switch {
		case name == "CLOUDINARY_API_SECRET" && tooShort(v):
			warnings = append(warnings, name+" is shorter than "+strconv.Itoa(minSecretLen)+
				" characters, so it is not masked in output.")
		case name == "CLOUDINARY_URL" && isURL && tooShort(strings.TrimSpace(secret)):
			warnings = append(warnings, "The secret in "+name+" is shorter than "+strconv.Itoa(minSecretLen)+
				" characters, so it is not masked where it appears on its own.")
		}
	}
	return warnings
}

// tooShort reports whether a non-empty secret (surrounding spaces removed) is shorter than
// minSecretLen bytes, so addSecret drops it.
func tooShort(secret string) bool {
	return secret != "" && len(secret) < minSecretLen
}

// jsonOn reports whether --json (or --jq, which implies it) is on for this run. When flag
// parsing stopped early (a bad flag, or -h), only a literal --json or --jq in args counts.
func (st *runState) jsonOn(args []string) bool {
	if !st.parsed {
		// --jq implies --json, so it turns the summary line on here too.
		return boolFlagInArgs(args, "--json") || valueFlagInArgs(args, "--jq")
	}
	return st.rc.Options.JSON || st.rc.Options.JQSet
}

// quietOn reports whether --quiet is on for this run, read like jsonOn.
func (st *runState) quietOn(args []string) bool {
	if !st.parsed {
		return boolFlagInArgs(args, "--quiet")
	}
	return st.rc.Options.Quiet
}

// run parses args, runs the command and renders its result. It returns the stdout bytes, a
// notice for stderr and the success summary, or an error. A batch with a failed item is the
// one failure that returns data too: its item outcomes, a PARTIAL error (or the error in
// Result.Stop, for a batch stopped early) and a summary that carries the item counts and hints.
// When the command succeeds but rendering its result fails, the error says the command
// completed and the summary is marked Completed (completedError, completedSummary). A panic
// becomes INTERNAL.
func (st *runState) run(ctx context.Context, args []string, extra []*cobra.Command) (data []byte, notice string, sum summary.Summary, err error) {
	defer func() {
		if p := recover(); p != nil {
			data, notice, sum = nil, "", summary.Summary{}
			err = clierr.New(clierr.Internal, fmt.Sprintf("panic: %v", p))
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, "", sum, err
	}
	// Bare `cld` for a person at a terminal is the welcome screen (welcome.go); every other run
	// of it is root help.
	if len(args) == 0 {
		if text, ok := welcomeScreen(st.rc); ok {
			return []byte(text), "", summary.Summary{OK: true}, nil
		}
	}
	root := newRoot(&st.rc.Options)
	root.AddCommand(extra...)
	if args == nil {
		args = []string{} // nil would make cobra read os.Args
	}
	valueFlags := rootValueFlags(root)
	args, st.pre, err = prepass(args, valueFlags, prepassEnv{
		declare:           func(s string) { declareURL(st.secrets, s) },
		commandValueFlags: func(name string) map[string]bool { return commandValueFlags(root, name) },
	})
	if err != nil {
		return nil, "", sum, err
	}
	if st.pre.verbosity != "" {
		st.rc.Warn(VerbosityWarning)
	}
	// `cld api` is built only when asked for, and only the group named.
	if words, at := commandWords(args, valueFlags, 3); len(words) > 0 && words[0] == apicmd.Use {
		group := ""
		if len(words) > 1 {
			group = words[1]
		}
		expandAPI(root, group, false)
		if len(words) > 2 {
			args, st.pre.unknown = apiPrepass(args, at[2], words[1], words[2], rootFlagKinds(root))
		}
	} else if len(words) > 0 && (words[0] == "agent" || words[0] == "make") && !isRootCommand(root, words[0]) {
		// The old CLI's agent commands (cld init does what they did) and make: not provided.
		return nil, "", sum, oldAgent(words)
	} else if len(words) > 0 {
		// The old grammar: `cld admin`, `cld uploader` and the old forms routed to them.
		if args, st.compatTips, err = routeCompat(st.rc.GOOSName(), root, args, at[0]); err != nil {
			return nil, "", sum, err
		}
	}
	setContext(root, context.WithValue(ctx, stateKey{}, st))
	st.rc.CredentialsURL = st.pre.url
	if name, ok := completionRequest(root, args); ok {
		return nil, "", sum, unknownCommandWith(root, name, nil) // never suggest for these
	}
	root.SetArgs(args)
	st.argv = args
	if _, err := root.ExecuteC(); err != nil {
		return nil, "", sum, err
	}
	if st.helpErr != nil {
		return nil, "", sum, st.helpErr
	}
	// A command that succeeded is reported as success even if Ctrl-C came while it ran:
	// reporting CANCELLED for completed work would make the caller run it again.
	if st.helpFor != nil {
		data, err := st.help(ctx, st.helpFor, args)
		if err != nil {
			return nil, "", sum, err
		}
		return data, "", summary.Summary{OK: true}, nil
	}
	// Mask the values before rendering, so a table is aligned on the masked text and JSON is
	// built from masked strings: escaping cannot hide a secret from the mask. The
	// registry is complete here; the stream writers still mask whatever reaches them.
	res := output.MapStrings(st.result, st.secrets.Mask)
	// A result that asks for it (output.Result.IDDefault) prints its IDs, as -q does, when no
	// machine flag and no --fields is given, like a command declared with withIDDefault.
	if res.IDDefault && st.mode == modeTable && !st.rc.Options.FieldsSet {
		st.mode = modeIDs
	}
	res = st.resolveFieldTips(res)
	data, notice, err = st.render(ctx, res)
	if err != nil {
		// The command has done its work; only its output failed (--jq, --fields, -q). Stdout
		// stays empty and the run fails, but the report says the work was done, so the caller
		// does not run a write again to retry it. A batch with a failed item, or stopped early,
		// did not complete: it keeps the error it would have had, with stdout empty, and the
		// output failure becomes a warning.
		if res.Kind == output.KindBatch {
			items := countItems(res.Items)
			if res.Stop != nil || items.Failed > 0 {
				sum = summary.Summary{
					DryRun: res.DryRun, Tips: res.Tips, NextActions: res.NextActions, Outcome: res.Outcome, Items: &items,
					Warnings: append(append(append([]string(nil), res.Warnings...), failureWarnings(res.Items, overflowJQ)...),
						st.secrets.Mask("The output could not be produced: "+classify(ctx, err).Message)),
				}
				if res.Stop != nil {
					return nil, "", sum, res.Stop
				}
				return nil, "", sum, partialErrorFor(items, res.Items, res.DryRun)
			}
		}
		return nil, "", completedSummary(res), completedError(ctx, err, res.DryRun)
	}
	if res.Next != nil && st.followsPages() && (res.Kind == output.KindList || res.Kind == output.KindRaw) {
		st.next = res.Next
	}
	sum = summary.Summary{
		OK: true, DryRun: res.DryRun, Warnings: res.Warnings, Tips: res.Tips,
		NextActions: res.NextActions, Outcome: res.Outcome,
	}
	if st.shortened {
		sum.Tips = append(slices.Clip(res.Tips), output.ShortenedTip)
	}
	if res.Kind == output.KindBatch {
		items := countItems(res.Items)
		sum.Items = &items
		// Each failed item's code and message reach the summary whatever --fields kept on
		// stdout, so the reason for a failure is never hidden.
		if items.Failed > 0 {
			sum.Warnings = append(slices.Clip(sum.Warnings), failureWarnings(res.Items, st.overflowTail())...)
		}
		// A batch stopped early (a rate limit, rejected credentials) fails with the error that
		// stopped it, not PARTIAL, but like PARTIAL keeps its item outcomes on stdout.
		if res.Stop != nil {
			return data, notice, sum, res.Stop
		}
		if items.Failed > 0 {
			return data, notice, sum, partialErrorFor(items, res.Items, res.DryRun)
		}
	}
	return data, notice, sum, nil
}

// followsPages reports whether the run's mode follows Result.Next: -q, -0 and --ndjson, the
// modes whose output is one line (or NUL-terminated ID) per item, so pages can be appended.
func (st *runState) followsPages() bool {
	return st.mode == modeIDs || st.mode == modeNull || st.mode == modeNDJSON
}

// maxFollowPages is the most pages follow fetches after the first before it stops with API: a
// server that keeps answering with a Next would otherwise never end the run. Tests lower it.
var maxFollowPages = 10000

// follow calls st.next until a page has no Next, rendering and writing each page to stdout,
// flushed, as it arrives. Each page is masked and rendered like the first, --fields included.
// When it ends with every page written, the last page's outcome and next actions replace
// those in sum, so the summary does not suggest fetching a page that was already written;
// warnings and tips stay the first page's.
//
// It returns broken true when a write to stdout failed, so nothing more is written there. A
// reader that closed stdout ends the run quietly with success. It returns an error, and the run
// fails, when the run is cancelled between pages (CANCELLED), when Next or rendering a page fails,
// when more than maxFollowPages pages follow the first (API), or when writing to stdout
// fails for another reason (IO). The pages written before the error stay on stdout. A panic
// becomes INTERNAL.
func (st *runState) follow(ctx context.Context, stdout *mask.Writer, sum *summary.Summary) (broken bool, err error) {
	defer func() {
		if p := recover(); p != nil {
			broken, err = false, clierr.New(clierr.Internal, fmt.Sprintf("panic: %v", p))
		}
	}()
	next := st.next
	var last output.Result
	followed := false
	pages := 0
	for next != nil {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if pages++; pages > maxFollowPages {
			e := clierr.New(clierr.API, fmt.Sprintf("The listing still had more pages after %d; the run stopped there.", maxFollowPages))
			e.Fix = "Run the command again with --json to fetch one page. " + clierr.ReportFix
			return false, e
		}
		page, err := next()
		if err != nil {
			return false, err
		}
		page = output.MapStrings(page, st.secrets.Mask)
		data, _, err := st.render(ctx, page)
		if err != nil {
			return false, err
		}
		st.live.end() // progress between pages may have drawn a live line on the same terminal
		if werr := writeStdout(stdout, data); werr != nil {
			if isClosedPipe(werr) {
				return true, nil
			}
			return true, stdoutError(werr)
		}
		last, followed, next = page, true, page.Next
	}
	if followed {
		sum.Outcome, sum.NextActions = last.Outcome, last.NextActions
	}
	return false, nil
}

// maskError returns a copy of e with f applied to its message, fix and server message, so the
// summary is built from masked text, and without its request ID when f would change it; e
// itself is not changed. A nil e stays nil.
func maskError(e *clierr.Error, f func(string) string) *clierr.Error {
	if e == nil {
		return nil
	}
	out := *e
	out.Message, out.Fix, out.APIMessage = f(e.Message), f(e.Fix), f(e.APIMessage)
	// A request ID that masking would change holds a secret: it is dropped, never shown masked.
	if f(e.RequestID) != e.RequestID {
		out.RequestID = ""
	}
	return &out
}

// completedSummary is the summary of a run whose command succeeded with res (for a batch,
// every item, with no Stop) but whose output could not be produced: Completed, with the outcome,
// dry run, warnings and, for a batch, the item counts a success would have reported. Tips and next
// actions are left out: they follow from output the caller did not get.
func completedSummary(res output.Result) summary.Summary {
	sum := summary.Summary{Completed: true, DryRun: res.DryRun, Outcome: res.Outcome, Warnings: res.Warnings}
	if res.Kind == output.KindBatch {
		items := countItems(res.Items)
		sum.Items = &items
	}
	return sum
}

// completedError is the error for a run whose command succeeded but whose output failed with
// err (a --jq expression that failed on the data, a --fields name the data does not have, -q
// on data with no ID, cancellation while --jq ran). Its code is err's; its message says the
// command completed first, and its fix says not to run the command again to retry, with err's
// own fix in between (except for CANCELLED, whose generic fix is to run the command again).
func completedError(ctx context.Context, err error, dryRun bool) *clierr.Error {
	e := *classify(ctx, err)
	// An error built without New can lack a message or fix; take the registry's.
	n := clierr.New(e.Code, e.Message)
	e.Message = n.Message
	if e.Fix == "" {
		e.Fix = n.Fix
	}
	fix := ""
	if e.Code != clierr.Cancelled {
		fix = " " + e.Fix
	}
	if dryRun {
		e.Message = "The dry run completed, but its output failed: " + e.Message
		e.Fix = "The dry run completed and nothing was changed." + fix
		return &e
	}
	e.Message = "The command completed, but its output failed: " + e.Message
	e.Fix = "The command's action is done; do not run it again to retry." + fix +
		" To see the data, run a command that only reads it."
	return &e
}

// countItems counts a batch's items; an item that is not OK failed.
func countItems(items []output.ItemOutcome) summary.Items {
	c := summary.Items{Total: len(items)}
	for _, it := range items {
		if it.OK {
			c.Succeeded++
		} else {
			c.Failed++
		}
	}
	return c
}

// partialError is the PARTIAL error for a batch with failed items.
func partialError(c summary.Items) *clierr.Error {
	return clierr.New(clierr.Partial, fmt.Sprintf("%d of %d items failed.", c.Failed, c.Total))
}

// partialErrorFor is partialError for these items of a run (a dry run when dry). When a failed
// item may pass on a retry (output.ItemError.Retryable), a real run keeps the registry's "retry
// the failed items" and a dry run says a real run would try them. When none may, the fix says a
// run is likely to fail on them the same way (some 4xx are transient, so not "will"), then gives
// the items' own fix when they all share one, else points at the warnings.
func partialErrorFor(c summary.Items, items []output.ItemOutcome, dry bool) *clierr.Error {
	e := partialError(c)
	if output.AnyRetryable(items) {
		if dry {
			e.Fix = "A real run would try every item; the failures listed in the warnings may be temporary."
		}
		return e
	}
	fix, same := "", true
	for _, it := range items {
		if it.OK || it.Error == nil || it.Error.NotAttempted {
			continue
		}
		f := strings.TrimSpace(it.Error.Fix)
		switch {
		case f == "":
			same = false
		case fix == "":
			fix = f
		case f != fix:
			same = false
		}
	}
	again := "Running the same command again is likely to fail the same way."
	if dry {
		again = "A real run is likely to fail on these items the same way."
	}
	if same && fix != "" {
		e.Fix = again + " " + clierr.Sentence(fix)
		return e
	}
	e.Fix = again + " Fix each failed item as its error says (listed in the warnings), then run the command for those items."
	return e
}

// maxListedFailures is how many lines of failed items the summary lists; the items of the rest
// are counted in one more.
const maxListedFailures = 10

// maxGroupIDs is how many IDs a line for several failed items names.
const maxGroupIDs = 3

// The variants of the line that counts the failed items not listed, after "<n> more failed items
// are not listed here; ": where each item's reason can be read (overflowTail).
const (
	overflowShown    = "each item's error field on stdout has its reason."
	overflowJQ       = "each item's error field in the command's full output (--json) has its reason."
	overflowHidden   = "this output leaves out each item's error field: run with --json to see them all."
	overflowHiddenFF = "this output leaves out each item's error field: run with --json, or with error in --fields, to see them all."
)

// failureWarnings lists the failed items of a batch for the summary. Failures with the same code,
// message and fix share one line, in the order of their first item: one item reads
// "Failed: <id>: <CODE>: <message> Fix: <fix>", several "Failed: <n> items (<id>, <id>, <id>, ...):
// <CODE>: ...", naming the first maxGroupIDs. The fix is added when there is one the message does
// not already hold. At most maxListedFailures lines, then one counting the items of the rest,
// ending in tail (an overflow* variant). Items a stopped run never sent (NotAttempted) are not
// listed: one line counts them, so they never push a real failure out. Stdout is not changed.
func failureWarnings(items []output.ItemOutcome, tail string) []string {
	type key struct{ code, message, fix string }
	type group struct {
		key
		ids []string
		n   int
	}
	var groups []*group
	at := map[key]*group{}
	skipped := 0
	for _, it := range items {
		switch {
		case it.OK || it.Error == nil:
			continue
		case it.Error.NotAttempted:
			skipped++
			continue
		}
		k := key{it.Error.Code, strings.TrimSpace(it.Error.Message), strings.TrimSpace(it.Error.Fix)}
		g := at[k]
		if g == nil {
			g = &group{key: k}
			at[k] = g
			groups = append(groups, g)
		}
		g.n++
		if len(g.ids) < maxGroupIDs {
			g.ids = append(g.ids, it.ID)
		}
	}
	var out []string
	more := 0
	for _, g := range groups {
		if len(out) == maxListedFailures {
			more += g.n
			continue
		}
		who := g.ids[0]
		if g.n > 1 {
			who = fmt.Sprintf("%d items (%s", g.n, strings.Join(g.ids, ", "))
			if g.n > len(g.ids) {
				who += ", ..."
			}
			who += ")"
		}
		w := "Failed: " + who + ": " + g.code + ": " + g.message
		if g.fix != "" && !strings.Contains(g.message, g.fix) {
			w += " Fix: " + clierr.Sentence(g.fix)
		}
		out = append(out, w)
	}
	if more > 0 {
		what := "more failed items are"
		if more == 1 {
			what = "more failed item is"
		}
		out = append(out, fmt.Sprintf("%d %s not listed here; %s", more, what, tail))
	}
	if skipped > 0 {
		what := "items were"
		if skipped == 1 {
			what = "item was"
		}
		out = append(out, fmt.Sprintf("%d %s not attempted: the run stopped first.", skipped, what))
	}
	return out
}

// overflowTail says where the reasons of the failed items not listed can be read in this run:
//
//   - on stdout, in each item's error field, unless the output leaves it out: -q and -0 (IDs
//     only), --fields without error (or all), or the default table when the command declares
//     error and its default columns do not include it (a command that does not declare the
//     batch fields shows every one);
//   - with --jq, what the expression keeps cannot be known: the full output (--json) has them.
//
// When the output leaves it out, the advice names --fields only when error is a field --fields
// accepts for the command (it declares error, or declares no fields at all).
func (st *runState) overflowTail() string {
	shown, known := st.showsField("error")
	if !known {
		return overflowJQ
	}
	if shown {
		return overflowShown
	}
	if len(st.declared) == 0 || slices.Contains(st.declared, "error") {
		return overflowHiddenFF
	}
	return overflowHidden
}

// showsField reports whether this run's stdout shows field on each record or item: not with -q
// and -0 (IDs only), --fields without it (or all), or the default table when the command
// declares it and its default columns do not include it (a command that does not declare its
// fields shows every one). known is false with --jq: what the expression keeps cannot be known.
func (st *runState) showsField(field string) (shown, known bool) {
	if st.query != nil {
		return false, false
	}
	switch {
	case st.mode == modeIDs || st.mode == modeNull:
		return false, true
	case st.rc.Options.FieldsSet:
		return st.rc.Options.Fields == nil || slices.Contains(st.rc.Options.Fields, field), true
	case st.mode == modeTable && len(st.defaults) > 0:
		return !slices.Contains(st.declared, field) || slices.Contains(st.defaults, field), true
	}
	return true, true
}

// outputWhole reports whether this run's stdout carries every field of every record or item:
// --json or --ndjson with no --jq, and no --fields other than --fields all (runctx.OutputWhole).
func (st *runState) outputWhole() bool {
	return (st.mode == modeJSON || st.mode == modeNDJSON) && st.query == nil &&
		(!st.rc.Options.FieldsSet || st.rc.Options.Fields == nil)
}

// resolveFieldTips adds each of res.FieldTips to res.Tips, worded for what this run's stdout
// shows (output.FieldTip), and clears them.
func (st *runState) resolveFieldTips(res output.Result) output.Result {
	if len(res.FieldTips) == 0 {
		return res
	}
	tips := slices.Clone(res.Tips)
	for _, t := range res.FieldTips {
		tips = append(tips, st.fieldTip(t))
	}
	res.Tips, res.FieldTips = tips, nil
	return res
}

// fieldTip is the wording of t for this run.
func (st *runState) fieldTip(t output.FieldTip) string {
	var missing []string
	for _, f := range t.Fields {
		shown, known := st.showsField(f)
		if !known {
			return t.Lead + " the command's full output (--json) shows them." + t.Rest
		}
		if !shown {
			missing = append(missing, f)
		}
	}
	if len(missing) == 0 {
		return t.Shown
	}
	with := func(base []string) string {
		out := slices.Clone(base)
		for _, f := range append(slices.Clone(t.Keep), missing...) {
			if !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
		return strings.Join(out, ",")
	}
	var how string
	switch {
	case st.mode == modeIDs || st.mode == modeNull:
		flag := "-q"
		if st.mode == modeNull {
			flag = "-0"
		}
		how = "run with --json, or with --fields " + with(nil) + " instead of " + flag + ", to see them"
	case st.rc.Options.FieldsSet && (st.mode == modeJSON || st.mode == modeNDJSON):
		how = "add them to --fields (--fields " + with(st.rc.Options.Fields) + ") to see them"
	case st.rc.Options.FieldsSet:
		how = "use --fields " + with(st.rc.Options.Fields) + " or --json to see them"
	default:
		how = "add --fields " + with(nil) + " or use --json to see them"
	}
	leaves := "this output leaves out " + missing[0]
	if len(missing) > 1 {
		leaves = "this output leaves out " + strings.Join(missing[:len(missing)-1], ", ") + " and " + missing[len(missing)-1]
	}
	return t.Lead + " " + leaves + ": " + how + "." + t.Rest
}

// completionRequest reports whether cobra would run its hidden shell-completion command for
// args, and the name used. cobra adds that command when root.Find(args) resolves to it, that
// is, when the first argument after the root's flags is __complete or __completeNoDesc, so
// `cld --json __complete x` counts too. A request whose first argument is the name is answered
// before this (complete.go); any other position is refused as an unknown command. The same Find
// runs here against a temporary stand-in, so cobra's completion code (which reads
// BASH_COMP_DEBUG_FILE and other variables from the process environment) is never reached.
func completionRequest(root *cobra.Command, args []string) (string, bool) {
	standIn := &cobra.Command{
		Use:                cobra.ShellCompRequestCmd,
		Aliases:            []string{cobra.ShellCompNoDescRequestCmd},
		Hidden:             true,
		DisableFlagParsing: true,
		Run:                func(*cobra.Command, []string) {},
	}
	root.AddCommand(standIn)
	defer root.RemoveCommand(standIn)
	found, _, err := root.Find(args)
	if err != nil || found != standIn {
		return "", false
	}
	for _, a := range args {
		if a == cobra.ShellCompRequestCmd || a == cobra.ShellCompNoDescRequestCmd {
			return a, true
		}
	}
	return cobra.ShellCompRequestCmd, true
}

// setContext gives cmd and all its descendants ctx, replacing any context left from before.
func setContext(cmd *cobra.Command, ctx context.Context) {
	cmd.SetContext(ctx)
	for _, c := range cmd.Commands() {
		setContext(c, ctx)
	}
}

// classify turns any error into a registry error: a *clierr.Error in the chain as is, a
// cancellation as CANCELLED, anything else as INTERNAL.
func classify(ctx context.Context, err error) *clierr.Error {
	var e *clierr.Error
	if errors.As(err, &e) && e != nil {
		return e
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return clierr.New(clierr.Cancelled, "")
	}
	return clierr.New(clierr.Internal, err.Error())
}

// orDiscard returns w, or io.Discard when w is nil.
func orDiscard(w io.Writer) io.Writer {
	if w == nil {
		return io.Discard
	}
	return w
}

// render returns the stdout bytes for res in the run's output mode, and in table mode a notice
// for stderr ("No results." for an empty list). A batch renders as a list of its item outcomes
// (output.BatchRecords). A table with no --fields shows the command's default columns
// (withDefaultFields, output.DefaultColumns). --fields is applied first, then the mode's
// renderer, then --jq on the JSON document. A renderer's typed error is returned as is; a cancelled
// --jq query returns the context's error, which classify reports as CANCELLED.
//
// A raw result (output.KindRaw) has no table: with no machine flag and with --json it is the
// document unchanged; --jq runs on that document; the other modes and --fields work on its
// items. An empty raw result prints nothing in every mode.
func (st *runState) render(ctx context.Context, res output.Result) (data []byte, notice string, err error) {
	if res.IsEmptyRaw() {
		return nil, "", nil
	}
	if res.OutcomeSaysEmpty {
		defer func() {
			if notice == output.NoResults {
				notice = ""
			}
		}()
	}
	if res.Kind == output.KindBatch {
		text, only := res.Text, res.TextDefaultOnly // a batch's own default view stays with it
		res = output.List(output.BatchRecords(res.Items)...)
		res.Text, res.TextDefaultOnly = text, only
	}
	if st.mode == modeTable && !st.rc.Options.FieldsSet {
		res = output.DefaultColumns(res, st.defaults, st.declared)
	}
	if st.rc.Options.FieldsSet && res.TextDefaultOnly {
		// A text view that only stands in for the default table (cld login's sentence-only
		// view) gives way to the records for any --fields, --fields all included. A text view
		// that is the data (the guide, a completion script) stays for --fields all.
		res.Text = nil
	}
	res, err = output.SelectFields(res, st.rc.Options.Fields)
	if err != nil {
		return nil, "", err
	}
	switch st.mode {
	case modeTable:
		if !st.rc.StdoutIsTerminal {
			return output.Table(res)
		}
		// For a person at a terminal: a bold header row, and a table shortened to fit
		// (output.TableForTerminal). Off a terminal, or when styling is off, it is Table's.
		t := output.TerminalTable{Profile: stdoutStyle(st.rc)}
		if t.Profile.Enabled() && st.canShorten() && st.rc.TerminalWidth != nil {
			if w, ok := st.rc.TerminalWidth(); ok {
				t.Width = w
			}
		}
		var cut bool
		data, notice, cut, err = output.TableForTerminal(res, t)
		st.shortened = st.shortened || cut
		return data, notice, err
	case modeJSON:
		data, err = output.JSON(res)
		if err != nil || st.query == nil {
			return data, "", err
		}
		data, err = st.query.Run(ctx, data)
		return data, "", err
	case modeNDJSON:
		data, err = output.NDJSON(res)
	case modeIDs:
		data, err = output.IDs(res)
	case modeNull:
		data, err = output.IDsNull(res)
	default:
		err = fmt.Errorf("unknown output mode %d", st.mode)
	}
	return data, "", err
}

// canShorten reports whether a table may be shortened to fit the terminal: only when the
// run can say so. That needs the tip on a styled stderr terminal, so stderr must be a
// terminal with styling on and --quiet must be off; otherwise a table on a terminal keeps
// every value whole and nothing on stderr changes. (Table mode never follows pages, so a
// shortened table is always the run's one page and its tip is the run's.)
func (st *runState) canShorten() bool {
	return st.rc.StderrIsTerminal && !st.rc.Options.Quiet && stderrStyle(st.rc).Enabled()
}

// writeStdout writes data to stdout and flushes it, so output with no trailing newline (-0)
// reaches the stream too. It returns the first error.
func writeStdout(stdout *mask.Writer, data []byte) error {
	if len(data) > 0 {
		if _, err := stdout.Write(data); err != nil {
			return err
		}
	}
	return stdout.Flush()
}

// isClosedPipe reports whether err means the reader closed stdout (`cld ... | head -1`), which
// ends the run quietly rather than as a failure.
func isClosedPipe(err error) bool {
	if errors.Is(err, syscall.EPIPE) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, os.ErrClosed) {
		return true
	}
	if runtime.GOOS == "windows" {
		var errno syscall.Errno
		// ERROR_BROKEN_PIPE (109) and ERROR_NO_DATA (232).
		if errors.As(err, &errno) && (errno == 109 || errno == 232) {
			return true
		}
	}
	return false
}

// stdoutError is the IO error for a stdout write that failed for a reason other than a
// closed pipe.
func stdoutError(err error) *clierr.Error {
	e := clierr.New(clierr.IO, "Could not write to stdout: "+err.Error())
	e.Fix = "Check that the output destination is writable and has space."
	return e
}
