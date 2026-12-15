package upload

// --wait on cld upload: each file's request carries a batch ID and the anonymous polling target;
// once every file is sent, the notifications of each batch ID are read until its completion rule is
// met, the time limit passes, or the run is interrupted. The result is the usual list of asset
// records with wait, batch_id, eager and unrecognised added, or the batch shape when a wait did
// not finish or failed. A message whose content is in a file's item is acknowledged only after
// the result is on stdout (Result.AfterData), whether or not that file's wait finished; any
// other message read is left for the resume command.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/wait"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	engine "github.com/cloudinary/cloudinary-cli/v2/internal/core/upload"
)

// The fields --wait adds to the asset record (contract, --wait on cld upload). They are
// declared, so --fields works; a run without --wait has none of them.
const (
	// FieldWait is complete, not needed, failed, incomplete or would wait (a dry run).
	FieldWait = "wait"
	// FieldBatchID is the batch ID sent.
	FieldBatchID = "batch_id"
	// FieldEager is the eager results as the service reported them.
	FieldEager = "eager"
	// FieldUnrecognised are the messages under the batch ID the rule did not expect.
	FieldUnrecognised = "unrecognised"
)

// The dry run's extra fields: the notification targets that would be sent.
const (
	fieldNotificationURL      = "notification_url"
	fieldEagerNotificationURL = "eager_notification_url"
)

// WaitFields are the declared fields --wait adds, in order.
func WaitFields() []string {
	return []string{FieldWait, FieldBatchID, FieldEager, FieldUnrecognised}
}

// EventWaiting is the notice, shown before the first read of a file's batch ID and also with
// --quiet, naming the batch ID and the command that reads it. Before each read the waiter
// reports its own progress event (notifications_read), with the file added.
const EventWaiting = "upload.waiting"

// maxWaits is the most batch IDs read at once. With more files than that, the reads are
// shared in turn (turns), each waiting at most sharedReadWait seconds, so every file's batch ID
// is read throughout the limit rather than only once the first eight are done.
const maxWaits = 8

// sharedReadWait is the most seconds one read waits when files take turns.
const sharedReadWait = 10

// The parameters --wait adds to each request, and which of them a user may give.
const (
	paramBatchID              = "batch_id"
	paramNotificationURL      = "notification_url"
	paramEagerNotificationURL = "eager_notification_url"
)

// checkWait validates the flags and --param values that concern --wait, before anything is
// read or sent: --no-verify needs --wait; under --wait, a notification address must be the
// anonymous polling target, and a batch ID must be one the service accepts.
func (o *Options) checkWait(params []param) error {
	if o.NoVerify && !o.Wait {
		return assets.UsageError("--no-verify needs --wait.",
			"Add --wait, or read the notifications with: cld notifications receive --batch-id <id> --no-verify")
	}
	if !o.Wait {
		return nil
	}
	for _, p := range params {
		switch p.key {
		case paramNotificationURL, paramEagerNotificationURL:
			if p.value != notifications.PollTarget {
				return assets.UsageError(
					fmt.Sprintf("--param %s=%s cannot be used with --wait: --wait reads the anonymous polling target %s only.", p.key, p.value, notifications.PollTarget),
					fmt.Sprintf("Drop --param %s (--wait sends %s itself), or drop --wait and read the notifications yourself.", p.key, notifications.PollTarget))
			}
		case paramBatchID:
			if err := notifications.CheckBatchID("--param batch_id", p.value); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkWaitFields refuses, before anything is read or sent, --fields naming a field only --wait
// adds when --wait is not given: as any field the command does not declare is refused.
func (o *Options) checkWaitFields(rc *runctx.Context) error {
	if o.Wait || !rc.Options.FieldsSet {
		return nil
	}
	for _, f := range rc.Options.Fields {
		if f = strings.TrimSpace(f); slices.Contains(WaitFields(), f) {
			return assets.UsageError(fmt.Sprintf("--fields %s needs --wait: only --wait adds the field %s.", f, f),
				fmt.Sprintf("Add --wait, or drop %s from --fields. Nothing was sent.", f))
		}
	}
	return nil
}

// notSent is the outcome of a file --wait did not send because the time limit of --timeout,
// which bounds the whole command, had passed: TIMEOUT, not attempted.
func notSent(rec output.Record, it item, limit time.Duration) outcome {
	e := clierr.New(clierr.Timeout, fmt.Sprintf("Not attempted: the time limit of %s (--timeout) passed before it was sent.", seconds(limit)))
	return outcome{item: it, record: rec, err: e, notAttempted: true}
}

// unanswered rewrites the TIMEOUT of a file whose upload request ran out of the time limit of
// --timeout under --wait: the service may have accepted it, under its batch ID, which the
// record shows.
func unanswered(oc *outcome, limit time.Duration) {
	id := oc.item.batchID
	e := clierr.New(clierr.Timeout, fmt.Sprintf("The upload of %s was not answered within the time limit of %s (--timeout); it may have been accepted under batch %s. "+
		"If it was, the command in the fix reads its notifications; if not, run the same command again with a longer --timeout.",
		oc.item.source, seconds(limit), id))
	e.Fix = notifications.ResumeCommand(id)
	oc.err, oc.unanswered = e, true
	oc.record.Fields = append(oc.record.Fields,
		output.Field{Name: FieldWait, Value: "incomplete"},
		output.Field{Name: FieldBatchID, Value: id})
}

// sendStop is the TIMEOUT a run ends with when the time limit of --timeout passed before
// every file was sent and answered: unsent files were not sent, unanswered ones were sent and
// not answered. A TIMEOUT of the waits (prev) keeps its fix, the resume command, and is named
// in the message; otherwise, when a file was sent and not answered (firstUnanswered is its batch
// ID, firstFile its name), the fix is its resume command. A fix that is a resume command is the
// command alone; what to do next is in the message.
func sendStop(prev *clierr.Error, unsent, unanswered, total int, limit time.Duration, firstUnanswered, firstFile string) *clierr.Error {
	var parts []string
	if unsent > 0 {
		parts = append(parts, fmt.Sprintf("%d of %s not sent", unsent, files(total)))
	}
	if unanswered > 0 {
		parts = append(parts, fmt.Sprintf("%s sent and not answered", files(unanswered)))
	}
	msg := fmt.Sprintf("The time limit of %s (--timeout) passed with %s.", seconds(limit), strings.Join(parts, " and "))
	e := clierr.New(clierr.Timeout, msg)
	e.Fix = "Run the same command again with a longer --timeout: files already uploaded are reported as unchanged."
	switch {
	case prev != nil && prev.Code == clierr.Timeout:
		e.Message = msg + " " + prev.Message
		e.Fix = prev.Fix
		if unsent > 0 {
			e.Message += " After the command in the fix, run the same command again with a longer --timeout for the files not sent."
		}
	case firstUnanswered != "":
		// Running the same command again would upload again what may have been accepted: the
		// resume command is the fix.
		e.Message = msg + fmt.Sprintf(" Run the command in the fix first: it reads the notifications of %s if its upload was accepted (next_actions has one such command per file sent and not answered).", firstFile)
		e.Fix = notifications.ResumeCommand(firstUnanswered)
		if unsent > 0 {
			e.Message += " Then run the same command again with a longer --timeout for the files not sent."
		}
	}
	return e
}

// countUnanswered is how many files were sent and not answered within the time limit.
func countUnanswered(outcomes []outcome) int {
	n := 0
	for _, oc := range outcomes {
		if oc.unanswered {
			n++
		}
	}
	return n
}

// seconds is d as "1 second" or "<n> seconds".
func seconds(d time.Duration) string {
	if n := int(d / time.Second); n != 1 {
		return fmt.Sprintf("%d seconds", n)
	}
	return "1 second"
}

// userBatchID is the batch ID --param gave, "" for none.
func userBatchID(params []param) string {
	for _, p := range params {
		if p.key == paramBatchID {
			return p.value
		}
	}
	return ""
}

// assignBatchIDs gives each item its batch ID: the user's for one file, else one made by cld,
// with "<id>.<n>" per file when there are several (a failure notification names no file). A
// user's batch ID with several files is USAGE.
func (o *Options) assignBatchIDs(items []item, params []param) error {
	if user := userBatchID(params); user != "" {
		if len(items) > 1 {
			return assets.UsageError(
				fmt.Sprintf("--param batch_id names one batch, but there are %d files to upload with --wait.", len(items)),
				"Drop --param batch_id so each file gets its own batch ID, or upload one file at a time.")
		}
		items[0].batchID = user
		return nil
	}
	id, err := notifications.NewBatchID(o.batchRand)
	if err != nil {
		return err
	}
	if len(items) == 1 {
		items[0].batchID = id
		return nil
	}
	for i := range items {
		items[i].batchID = notifications.FileBatchID(id, i+1)
	}
	return nil
}

// withWait returns p with the batch ID and the polling target set, and the eager target when p
// has eager transformations.
func withWait(p engine.Params, batchID string) engine.Params {
	set := func(key string, value any) {
		for i := range p {
			if p[i].Key == key {
				p[i].Value = value
				return
			}
		}
		p = append(p, engine.Params{{Key: key, Value: value}}...)
	}
	set(paramBatchID, batchID)
	set(paramNotificationURL, notifications.PollTarget)
	if hasEager(p) {
		set(paramEagerNotificationURL, notifications.PollTarget)
	}
	return p
}

// hasEager reports whether p asks for eager transformations.
func hasEager(p engine.Params) bool {
	v, ok := paramValue(p, "eager").(string)
	return ok && strings.TrimSpace(v) != ""
}

// dryRunWait adds the fields of a dry run under --wait to oc's planned record.
func dryRunWait(oc *outcome, p engine.Params) {
	oc.record.Fields = append(oc.record.Fields,
		output.Field{Name: FieldWait, Value: "would wait"},
		output.Field{Name: FieldBatchID, Value: oc.item.batchID},
		output.Field{Name: fieldNotificationURL, Value: notifications.PollTarget})
	if hasEager(p) {
		oc.record.Fields = append(oc.record.Fields, output.Field{Name: fieldEagerNotificationURL, Value: notifications.PollTarget})
	}
}

// waiting is one file's wait.
type waiting struct {
	oc   *outcome
	rule wait.Rule
	out  wait.Outcome
	err  error
	read bool // the wait read the service (its outcome may hold messages to acknowledge)
}

// waitRun holds what the wait of a run found, for building the result.
type waitRun struct {
	files    []*waiting
	limit    time.Duration
	client   *notifications.Client
	deadline time.Time
	now      func() time.Time
	// whole is set when stdout carries every field of every item (runctx.OutputWhole): only
	// then is what a wait that did not finish or failed used acknowledged.
	whole bool
}

// turns shares reads among more waits than are read at once: a wait takes a turn before each
// read and gives it back once the read is answered, and turns go in the order they were asked
// for, so every batch ID is read in turn. Each file's first turn is reserved in file order
// before any wait starts (reserve), so the order does not depend on which goroutine runs first.
type turns struct {
	mu    sync.Mutex
	free  int
	queue []chan struct{}
}

// reserve asks for a turn: the returned channel is closed when it is this ticket's turn.
func (t *turns) reserve() chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	ch := make(chan struct{})
	if t.free > 0 && len(t.queue) == 0 {
		t.free--
		close(ch)
		return ch
	}
	t.queue = append(t.queue, ch)
	return ch
}

// wait waits for ticket's turn and returns the function that gives it back.
func (t *turns) wait(ctx context.Context, ticket chan struct{}) (func(), error) {
	select {
	case <-ticket:
		return t.give, nil
	case <-ctx.Done():
		t.drop(ticket)
		return nil, ctx.Err()
	}
}

// take waits for a turn, after those already asked for.
func (t *turns) take(ctx context.Context) (func(), error) {
	return t.wait(ctx, t.reserve())
}

// drop gives up ticket: out of the queue, or, when its turn has come, the turn passes on.
func (t *turns) drop(ticket chan struct{}) {
	t.mu.Lock()
	for i, c := range t.queue {
		if c == ticket {
			t.queue = append(t.queue[:i], t.queue[i+1:]...)
			t.mu.Unlock()
			return
		}
	}
	t.mu.Unlock()
	t.give()
}

// give hands the turn to the wait that asked first, or frees it.
func (t *turns) give() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.queue) > 0 {
		ch := t.queue[0]
		t.queue = t.queue[1:]
		close(ch)
		return
	}
	t.free++
}

// turnFor is a wait's Turn: its reserved first turn, then a new one for each read. done gives
// up the first turn if the wait never took it.
func (t *turns) turnFor() (turn func(context.Context) (func(), error), done func()) {
	first := t.reserve()
	turn = func(ctx context.Context) (func(), error) {
		if first != nil {
			tk := first
			first = nil
			return t.wait(ctx, tk)
		}
		return t.take(ctx)
	}
	done = func() {
		if first != nil {
			t.drop(first)
		}
	}
	return turn, done
}

// clock returns the run's clock and pause, the tests' when set.
func clock(rc *runctx.Context) (func() time.Time, func(ctx context.Context, d time.Duration) error) {
	now := rc.Now
	if now == nil {
		now = time.Now
	}
	return now, rc.Sleep
}

// waitLimit is the time limit of the wait: --timeout, else wait.DefaultLimit.
func waitLimit(rc *runctx.Context) time.Duration {
	return wait.Limit(rc.Options.Timeout, rc.Options.TimeoutSet)
}

// waitAll waits on every file that was sent and accepted, at most maxWaits at once, under one
// deadline. It returns a CANCELLED error when the run was interrupted while waiting: nothing is
// then printed or acknowledged.
func (o *Options) waitAll(rc *runctx.Context, nc *notifications.Client, outcomes []outcome, deadline time.Time) (*waitRun, error) {
	ctx := rc.Context()
	now, sleep := clock(rc)
	run := &waitRun{limit: waitLimit(rc), client: nc, deadline: deadline, now: now, whole: rc.OutputWhole}
	for i := range outcomes {
		oc := &outcomes[i]
		if oc.err != nil || oc.dryRun || oc.item.batchID == "" {
			continue
		}
		w := &waiting{oc: oc}
		run.files = append(run.files, w)
		if oc.body == nil {
			// Not sent: the stored asset already held the file. Nothing was filed.
			w.out = wait.Outcome{BatchID: oc.item.batchID, State: wait.Complete}
			continue
		}
		rule, err := wait.RuleFor("upload", oc.body)
		if err != nil {
			w.err = err
			continue
		}
		w.rule = rule
	}
	// Every batch ID is on stderr before the first read. When the time limit has
	// already passed there is no read, and the batch IDs are in the result.
	reading := 0
	for _, w := range run.files {
		if w.err != nil || w.oc.body == nil || w.rule.Kind == wait.KindNone {
			continue
		}
		reading++
		if !deadline.After(now()) {
			continue
		}
		text, fields := wait.Notice(w.rule.Kind.Noun(), w.oc.item.source, w.oc.item.batchID, w.rule.Kind, deadline.Sub(now()),
			output.Field{Name: "file", Value: w.oc.item.source})
		rc.Notice(EventWaiting, []string{text}, fields...)
	}
	var progressMu sync.Mutex
	progress := assets.Progress(rc)
	// The waits stop a little before the deadline, so the acknowledgement after the result fits
	// in the limit (wait.ReadDeadline).
	base := wait.Options{Deadline: wait.ReadDeadline(deadline, run.limit), Now: now, Sleep: sleep}
	if reading > 1 {
		// What a file's wait used is acknowledged once every wait is over: its reads hide it
		// until then, so its handles are still current (wait.Options.AckBy).
		base.AckBy = deadline.Add(wait.AckMargin)
	}
	var shared *turns
	if reading > maxWaits {
		shared = &turns{free: maxWaits}
		base.ReadWait = sharedReadWait
	}
	// Every file's first turn is reserved, in file order, before any wait starts: a wait that
	// started early could otherwise finish a read and queue its next turn ahead of a later
	// file's first, and that file could then go unread until the limit.
	type start struct {
		w    *waiting
		opts wait.Options
		done func()
	}
	var starts []start
	started := 0 // waits started so far, for the tests' check of the order (firstTurn)
	for i, w := range run.files {
		if w.err != nil || w.oc.body == nil {
			continue
		}
		s := start{w: w, opts: base, done: func() {}}
		if shared != nil && w.rule.Kind != wait.KindNone {
			if o.firstTurn != nil {
				o.firstTurn(i, started)
			}
			s.opts.Turn, s.done = shared.turnFor()
		}
		starts = append(starts, s)
	}
	var wg sync.WaitGroup
	for _, s := range starts {
		started++
		wg.Add(1)
		go func(w *waiting, opts wait.Options, done func()) {
			defer wg.Done()
			defer done()
			w.read = w.rule.Kind != wait.KindNone
			opts.Progress = func(event string, kv ...any) {
				// Concurrent waits report one event at a time.
				progressMu.Lock()
				defer progressMu.Unlock()
				progress(event, append([]any{"file", w.oc.item.source}, kv...)...)
			}
			w.out, w.err = wait.Wait(ctx, nc, w.oc.item.batchID, w.rule, opts)
		}(s.w, s.opts, s.done)
	}
	wg.Wait()
	if ctx.Err() != nil {
		// Nothing is printed or acknowledged; the fix is the resume command of the first file
		// whose wait read the service, and each such file's is a next action. What a
		// wait read stays hidden for a while, so a file that read messages gets the follow form,
		// which returns them when run at once.
		hidden := 60
		for _, w := range run.files {
			hidden = max(hidden, w.out.Hidden)
		}
		e := clierr.New(clierr.Cancelled, fmt.Sprintf("Interrupted while waiting for notifications; the uploads are done and nothing was acknowledged. Messages already read reappear within %d seconds.", hidden))
		for _, w := range run.files {
			if !w.read {
				continue
			}
			id, what := w.oc.item.batchID, "Read and acknowledge the notifications of "+w.oc.item.source+"."
			action, fix := wait.ResumeAction(id, what), notifications.ResumeCommand(id)
			if w.out.LeftHidden() > 0 {
				// Nothing was acknowledged: the follow form stops once everything outstanding
				// is read, when the rule says how much that is (wait.Outcome.Remaining).
				n := w.out.Remaining()
				action, fix = wait.ResumeFollowAction(id, w.out.Hidden, n, what), notifications.ResumeFollowCommand(id, w.out.Hidden, n)
			}
			if rc.FailActions() == nil {
				e.Fix = fix
			}
			rc.FailAction(action)
		}
		return nil, e
	}
	for _, w := range run.files {
		w.apply(run.limit, run.whole)
	}
	return run, nil
}

// apply sets the file's record and error from its wait, and marks the messages whose content
// the item carries (wait.Outcome.MarkWritten): those are acknowledged once the result is
// written. When the wait did not finish or failed, they are marked only when whole
// (stdout carries every field of the item, runctx.OutputWhole): any other output can leave
// some of that content off stdout, so nothing is acknowledged and the item's fix is the resume
// command that returns it all when run at once (resume).
func (w *waiting) apply(limit time.Duration, whole bool) {
	oc := w.oc
	st := &w.out.Status
	var written []notifications.Message
	if up := st.Upload; up != nil {
		switch w.rule.Kind {
		case wait.KindUploadAsync:
			// An upload sent with async=true is described by its upload notification, also
			// when the wait did not finish: what arrived is in the item.
			if m, err := assets.Decode(up.Notification); err == nil {
				if _, ok := m[FieldExisting]; !ok {
					if prev, ok := oc.record.Get(FieldExisting); ok {
						m[FieldExisting] = prev
					}
				}
				oc.record = (&Options{}).record(m, oc.item)
				written = append(written, *up)
			}
		case wait.KindEager:
			// The upload notification of an upload whose eager work ran in the background
			// reports the asset the first response already described, which is the item.
			written = append(written, *up)
		}
	}
	eager, from := w.eager()
	if from != nil {
		written = append(written, *from)
	}
	if w.out.State == wait.Failed && w.err == nil && st.Result != nil && len(w.out.Rejected) == 0 {
		// The error notification: its message and status are the item's error. With a message
		// that failed its check, the item's error is the check's, and the notification is not.
		written = append(written, *st.Result)
	}
	if (w.err == nil && w.out.State == wait.Complete) || whole {
		w.out.MarkWritten(written...)
	}
	state := w.out.Wait()
	if w.oc.body == nil {
		state = "not needed"
	}
	switch {
	case w.err != nil && isCode(w.err, clierr.Timeout):
		noun, verb := w.out.Outstanding()
		e := clierr.New(clierr.Timeout, clierr.Sentence(fmt.Sprintf("%s of %s %s not reported within %d seconds",
			capitalize(noun), oc.item.source, verb, int(limit/time.Second))))
		if r := w.out.Reappear(); r != "" {
			e.Message += " " + r
		}
		e.Fix = w.resume()
		oc.err, oc.waitFailed = e, true
		state = "incomplete"
	case w.err != nil && isCode(w.err, clierr.RateLimited):
		// The fix is the resume command (wait.Wait); in its follow form when what was read is
		// left hidden.
		var orig *clierr.Error
		errors.As(w.err, &orig)
		e := *orig
		if r := w.out.Reappear(); r != "" {
			e.Message = clierr.Sentence(e.Message) + " " + r
		}
		e.Fix = w.resume()
		oc.err, oc.waitFailed = &e, true
		state = "incomplete"
	case w.err != nil:
		oc.err, oc.waitFailed = w.err, true
		state = "incomplete"
	case w.out.State == wait.Failed:
		oc.err, oc.waitFailed = w.out.Error(), true
	}
	oc.record.Fields = append(oc.record.Fields,
		output.Field{Name: FieldWait, Value: state},
		output.Field{Name: FieldBatchID, Value: oc.item.batchID},
		output.Field{Name: FieldEager, Value: eager},
		output.Field{Name: FieldUnrecognised, Value: unrecognised(w.out.Status.Unrecognised)})
}

// resume is the command that reads what the file's wait left, run at once: the resume command,
// or its follow form when messages it read are left unacknowledged and hidden for a while
// (wait.Outcome.LeftHidden), which stops once everything outstanding is read when the rule
// says how much that is (wait.Outcome.Remaining).
func (w *waiting) resume() string {
	id := w.oc.item.batchID
	if w.out.LeftHidden() > 0 {
		return notifications.ResumeFollowCommand(id, w.out.Hidden, w.out.Remaining())
	}
	return notifications.ResumeCommand(id)
}

// resumeAction is resume as a next action.
func (w *waiting) resumeAction(what string) output.NextAction {
	return output.NextAction{Command: w.resume(), Kind: output.ActionRun, Description: what}
}

// eager is the file's eager results: the eager notification's entries when it arrived, else the
// upload notification's, else the first response's; [] when none has any. from is the message
// the entries came from, nil for the first response or none.
func (w *waiting) eager() (entries any, from *notifications.Message) {
	type source struct {
		msg  *notifications.Message
		body []byte
	}
	var sources []source
	if m := w.out.Status.Eager; m != nil {
		sources = append(sources, source{m, m.Notification})
	}
	if m := w.out.Status.Upload; m != nil {
		sources = append(sources, source{m, m.Notification})
	}
	sources = append(sources, source{nil, w.oc.body})
	for _, s := range sources {
		src := s.body
		if len(src) == 0 {
			continue
		}
		var doc struct {
			Eager json.RawMessage `json:"eager"`
		}
		if json.Unmarshal(src, &doc) != nil || len(doc.Eager) == 0 || string(doc.Eager) == "null" {
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(doc.Eager))
		dec.UseNumber()
		var v []any
		if dec.Decode(&v) == nil {
			return v, s.msg
		}
	}
	return []any{}, nil
}

// unrecognised lists the messages the rule did not expect: handle, type and notification.
func unrecognised(msgs []notifications.Message) []output.Record {
	out := make([]output.Record, 0, len(msgs))
	for _, m := range msgs {
		dec := json.NewDecoder(bytes.NewReader(m.Notification))
		dec.UseNumber()
		var n any
		if dec.Decode(&n) != nil {
			n = string(m.Notification)
		}
		out = append(out, output.NewRecord("handle",
			output.Field{Name: "handle", Value: m.Handle},
			output.Field{Name: "type", Value: m.Type()},
			output.Field{Name: "notification", Value: n}))
	}
	return out
}

// finish adds what the wait found to res: the waiter's warnings, the TIMEOUT stop with one
// resume command per incomplete file, and AfterData, which acknowledges what was used once the
// result is written.
func (run *waitRun) finish(rc *runctx.Context, res *output.Result) {
	var incomplete []*waiting
	for _, w := range run.files {
		for _, warn := range w.out.Warnings {
			if !contains(res.Warnings, warn) {
				res.Warnings = append(res.Warnings, warn)
			}
		}
		if w.oc.waitFailed && isCode(w.oc.err, clierr.Timeout) {
			incomplete = append(incomplete, w)
		}
	}
	if len(incomplete) > 0 {
		msg := fmt.Sprintf("The wait ran out after %d seconds with %s not finished. What arrived is in the result",
			int(run.limit/time.Second), files(len(incomplete)))
		if run.whole {
			msg += " and is acknowledged once written."
		} else {
			// The table, -q, -0, --fields and --jq can leave some of it off stdout
			// (runctx.OutputWhole).
			msg += "; this output may not show all of it, so nothing is acknowledged (--json or --ndjson would show it all and acknowledge it)."
		}
		hidden, left := 0, 0
		for _, w := range incomplete {
			if n := w.out.LeftHidden(); n > 0 {
				hidden, left = max(hidden, w.out.Hidden), left+n
			}
		}
		if left > 0 {
			if run.whole {
				msg += fmt.Sprintf(" %d other notification(s) read (not recognised, or failed their check) are not acknowledged and can be read again within %d seconds.", left, hidden)
			} else {
				msg += fmt.Sprintf(" The %d notification(s) already read can be read again within %d seconds; the command in the fix reads until then.", left, hidden)
			}
		}
		e := clierr.New(clierr.Timeout, msg)
		e.Fix = incomplete[0].resume()
		if res.Stop == nil || res.Stop.Code != clierr.Timeout {
			res.Stop = e
		}
		res.NextActions = nil
		for _, w := range incomplete {
			res.NextActions = append(res.NextActions,
				w.resumeAction("Read and acknowledge the notifications of "+w.oc.item.source+" that arrive late."))
		}
	} else if res.Stop == nil {
		for _, w := range run.files {
			if w.oc.waitFailed {
				if e, ok := assets.Stop(w.oc.err); ok {
					// The wait's own fix (the resume command): running the same command again
					// would upload again.
					var orig *clierr.Error
					if errors.As(w.oc.err, &orig) {
						e.Fix = orig.Fix
					}
					res.Stop = e
					break
				}
			}
		}
		if res.Stop != nil && res.Stop.Code == clierr.RateLimited {
			// The fix is the first rate-limited file's resume command; next_actions holds it,
			// and one for each other such file (contract, Errors).
			for _, w := range run.files {
				if w.oc.waitFailed && isCode(w.oc.err, clierr.RateLimited) {
					res.NextActions = append(res.NextActions,
						w.resumeAction("Read and acknowledge the notifications of "+w.oc.item.source+" once the rate limit has passed."))
				}
			}
		}
	}
	if !run.whole {
		// A failed wait whose output may not show what it used acknowledged nothing: the next
		// action reads it all.
		for _, w := range run.files {
			if w.oc.waitFailed && !isCode(w.oc.err, clierr.Timeout) && !isCode(w.oc.err, clierr.RateLimited) && w.out.LeftHidden() > 0 {
				res.NextActions = append(res.NextActions,
					w.resumeAction("Read and acknowledge the notifications of "+w.oc.item.source+", which were not acknowledged."))
			}
		}
	}
	ctx := rc.Context()
	res.AfterData = func() []string {
		// What each item carries, whether or not its wait finished (apply); anything else read
		// is left for the resume command (wait.Outcome.Handles). One acknowledgement for every
		// file, bounded by the time limit (wait.AckContext).
		var outs []*wait.Outcome
		for _, w := range run.files {
			if w.read {
				outs = append(outs, &w.out)
			}
		}
		actx, cancel := wait.AckContext(ctx, run.deadline, run.now)
		defer cancel()
		return wait.AcknowledgeAll(actx, run.client, outs)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func isCode(err error, code clierr.Code) bool {
	var e *clierr.Error
	return errors.As(err, &e) && e.Code == code
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// stoppedWait marks the files a stopped run had sent under --wait: their batch IDs are reported
// (incomplete), and nothing is read.
func stoppedWait(outcomes []outcome) {
	for i := range outcomes {
		oc := &outcomes[i]
		if oc.err != nil || oc.dryRun || oc.item.batchID == "" {
			continue
		}
		oc.record.Fields = append(oc.record.Fields,
			output.Field{Name: FieldWait, Value: "incomplete"},
			output.Field{Name: FieldBatchID, Value: oc.item.batchID})
	}
}
