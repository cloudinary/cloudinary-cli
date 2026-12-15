package wait

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
)

// Limits of each read of a wait.
const (
	readMessages = 10
	// readVisibility is how long a message read stays hidden when the caller acknowledges as
	// soon as the wait ends (Options.AckBy zero).
	readVisibility = 60
)

// The acknowledgement after the result is written happens inside the time limit: the
// waits give up AckReserve before it (ReadDeadline), and the acknowledgement is bounded by the
// limit itself (AckContext). One that does not finish in time becomes a warning.
const (
	// maxAckReserve is the most of the limit kept for writing the result and acknowledging.
	maxAckReserve = 2 * time.Second
	// ackReserveShare is the share of a short limit kept for it: a tenth.
	ackReserveShare = 10
)

// AckReserve is the part of the time limit kept for acknowledging after the result is written:
// a tenth of the limit, at most 2 seconds.
func AckReserve(limit time.Duration) time.Duration {
	return min(maxAckReserve, limit/ackReserveShare)
}

// ReadDeadline is when the waits of a command whose time limit is limit and ends at deadline stop
// reading: AckReserve before the deadline.
func ReadDeadline(deadline time.Time, limit time.Duration) time.Time {
	return deadline.Add(-AckReserve(limit))
}

// AckMargin is how long after the deadline the handles of a caller that acknowledges only once
// every wait of the run is over must stay current (Options.AckBy). The acknowledgement itself
// ends by the deadline (AckContext); the margin covers its way to the service and the service's
// own clock, no more.
const AckMargin = 5 * time.Second

// MaxCurrentLimit is the longest time limit under which every handle a run with several files
// reads is still current when it acknowledges: the service hides a message for at most 600
// seconds, and a handle must last until the deadline plus AckMargin. Above it a file that
// finished early can have handles that lapsed: its acknowledgement answers expired, which is a
// warning (ExpiredWarning), and its messages stay under its batch ID until they lapse.
const MaxCurrentLimit = time.Duration(notifications.MaxVisibility)*time.Second - AckMargin

// DefaultLimit is the time limit of --wait when --timeout is not given.
const DefaultLimit = 120 * time.Second

// Options bound and drive one wait.
type Options struct {
	// Deadline is when the wait gives up (--timeout, counted from the first response).
	Deadline time.Time
	// Now is the clock; nil uses time.Now.
	Now func() time.Time
	// Sleep pauses before a read is sent again; nil uses a timer.
	Sleep func(ctx context.Context, d time.Duration) error
	// Progress, when set, receives an event before each read, with key and value pairs.
	Progress func(event string, kv ...any)
	// ReadWait, when above 0, is the most seconds one read waits (at most 60): a caller that
	// shares its reads among several waits (Turn) keeps each turn short.
	ReadWait int
	// Turn, when set, is called before each read and returns the function that ends the turn
	// once the read is answered: a caller with more waits than it reads at once shares the reads
	// among them, in turn. Pauses between reads are not turns.
	Turn func(ctx context.Context) (release func(), err error)
	// AckBy, when set, is the latest time the caller acknowledges what the wait used. Each read
	// then hides its messages until then (at least 60 seconds, at most the service's 600), so
	// their handles are still current when a caller that acknowledges after other waits does;
	// zero hides them 60 seconds, for a caller that acknowledges as soon as the wait ends.
	AckBy time.Time
}

// visibility is the visibility time of a read made at now: 60 seconds, or the time to AckBy
// rounded up, within 60 and the service's 600.
func (o Options) visibility(now time.Time) int {
	if o.AckBy.IsZero() {
		return readVisibility
	}
	secs := int(math.Ceil(o.AckBy.Sub(now).Seconds()))
	return min(notifications.MaxVisibility, max(readVisibility, secs))
}

// readWait is the most seconds one read waits.
func (o Options) readWait() int {
	if o.ReadWait > 0 {
		return min(o.ReadWait, notifications.MaxWaitSeconds)
	}
	return notifications.MaxWaitSeconds
}

func (o Options) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

func (o Options) sleep(ctx context.Context, d time.Duration) error {
	if o.Sleep != nil {
		return o.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Outcome is what a wait found.
type Outcome struct {
	// BatchID is the batch ID waited on; Rule the rule.
	BatchID string
	Rule    Rule
	// State is Complete, Failed, or Pending when the wait stopped before the work finished
	// (time ran out, a rate limit, a refusal, a cancellation).
	State State
	// Status is the rule's verdict on the messages used: the roles, Used, Unrecognised and the
	// failure.
	Status Status
	// Rejected are the messages that failed their signature check: never used or acknowledged.
	Rejected []notifications.Message
	// Warnings are the summary warnings of the wait: verification, unrecognised messages, an
	// upload notification left behind.
	Warnings []string
	// Hidden is the longest visibility time, in seconds, of the reads made: how long, at most,
	// a message read and not acknowledged stays hidden from the resume command.
	Hidden int

	// handles holds every handle read for each message, by de-duplication key, latest last.
	handles map[string][]string
	// written holds the de-duplication keys of the messages the caller wrote into its result
	// (MarkWritten): the only ones acknowledged.
	written map[string]bool
}

// MarkWritten records that the content of msgs (messages the wait used) is in the caller's
// result, so Acknowledge acknowledges them once the result is written. A message never marked
// is never acknowledged: it stays for the resume command.
func (o *Outcome) MarkWritten(msgs ...notifications.Message) {
	if o.written == nil {
		o.written = map[string]bool{}
	}
	for _, m := range msgs {
		o.written[m.Key()] = true
	}
}

// LeftHidden is how many messages the wait read that are not acknowledged: those not written
// into the result (unrecognised ones included) and those that failed their check. They stay
// hidden up to Hidden seconds, then the resume command returns them.
func (o *Outcome) LeftHidden() int {
	n := len(o.Rejected)
	for k := range o.handles {
		if !o.written[k] {
			n++
		}
	}
	return n
}

// Remaining is how many distinct messages the resume command will return after a wait that did
// not finish: those the rule still expects and that are not in the caller's result (MarkWritten),
// whether read or not, plus those read that the rule did not recognise, which reappear too.
// Messages that failed their check are not counted, as receive --count does not count them. It
// is 0 when the rule cannot say how many it expects: an asynchronous upload whose upload
// notification has not arrived may or may not be followed by an eager one. Once the service
// reported a failure nothing more is expected: it is then the messages read and not in the
// caller's result, unrecognised ones included.
func (o *Outcome) Remaining() int {
	if o.Status.State == Failed {
		n := len(o.Status.Unrecognised)
		for _, m := range o.Status.Used {
			if !o.written[m.Key()] {
				n++
			}
		}
		return n
	}
	expected := o.Rule.expected(&o.Status)
	if expected == 0 {
		return 0
	}
	n := expected + len(o.Status.Unrecognised)
	for _, m := range o.Status.Used {
		if o.written[m.Key()] {
			n--
		}
	}
	return max(n, 0)
}

// Reappear is the sentence that says, after a wait that did not finish, that what it read and
// did not acknowledge can be read again, and when; "" when there is no such message.
func (o *Outcome) Reappear() string {
	n := o.LeftHidden()
	switch {
	case n == 0:
		return ""
	case len(o.written) == 0:
		return ReappearSentence(o.Hidden)
	}
	return fmt.Sprintf("%d notification(s) read and not acknowledged (not recognised, or failed their check) can be read again within %d seconds.", n, o.Hidden)
}

// ReappearSentence says that nothing was acknowledged and that what was read can be read again
// within seconds (its visibility time).
func ReappearSentence(seconds int) string {
	return fmt.Sprintf("Nothing was acknowledged; the notifications already read can be read again within %d seconds.", seconds)
}

// Wait is the outcome's wait field: complete, not needed, failed or incomplete.
func (o *Outcome) Wait() string {
	switch {
	case o.State == Complete && o.Rule.Kind == KindNone:
		return "not needed"
	case o.State == Complete:
		return "complete"
	case o.State == Failed:
		return "failed"
	}
	return "incomplete"
}

// Handles returns every handle read for the messages used whose content the caller wrote into
// its result (MarkWritten), each message's latest first: what Acknowledge sends. A message not
// written is left for the resume command.
func (o *Outcome) Handles() []string {
	var out []string
	for _, m := range o.writtenMsgs() {
		hs := o.handles[m.Key()]
		for i := len(hs) - 1; i >= 0; i-- {
			out = append(out, hs[i])
		}
	}
	return out
}

// written_ is the messages used that were written, in the order used.
func (o *Outcome) writtenMsgs() []notifications.Message {
	var out []notifications.Message
	for _, m := range o.Status.Used {
		if o.written[m.Key()] {
			out = append(out, m)
		}
	}
	return out
}

// Outstanding names, for a message, the work of the outcome that was not reported: for an
// asynchronous upload whose upload notification arrived, the eager transformations it still
// waits for; for an upload's eager work whose eager notification arrived, the upload; else
// the rule's kind of work. It returns the noun and the verb that agrees with it.
func (o *Outcome) Outstanding() (noun, verb string) {
	kind := o.Rule.Kind
	switch {
	case kind == KindUploadAsync && o.Status.Upload != nil:
		kind = KindEager
	case kind == KindEager && o.Rule.NeedUpload && o.Rule.finished(&Status{Upload: &notifications.Message{}, Eager: o.Status.Eager}):
		kind = KindUploadAsync
	}
	return kind.Noun(), kind.Verb()
}

// failedFix is the fix of a failure the service reported.
const failedFix = "The service reported that the background work failed; correct what its message names, then run the same command again."

// Error is the item error of a failed wait: a message that failed its signature check is
// API (notifications.SignatureError); an error notification has the code of its status (404 is
// NOT_FOUND) and the service's message; a failed eager transformation is API with its reason.
// It is nil unless State is Failed.
func (o *Outcome) Error() *clierr.Error {
	if o.State != Failed {
		return nil
	}
	if len(o.Rejected) > 0 {
		return notifications.SignatureError()
	}
	var e *clierr.Error
	if o.Status.FailStatus >= 400 && o.Status.FailStatus <= 599 {
		e = clierr.FromHTTP(o.Status.FailStatus, o.Status.Failure, nil)
	} else {
		e = clierr.New(clierr.API, "")
		e.APIMessage = o.Status.Failure
	}
	e.Message = clierr.Sentence(o.Status.Failure)
	e.Fix = failedFix
	return e
}

// Wait reads the notifications filed under batchID until rule is met, the service reports a
// failure, or opts.Deadline passes. It never acknowledges anything: Acknowledge does, once the
// caller has written its result.
//
// Each read waits min(60 or opts.ReadWait, the time left rounded up less a second) seconds for
// up to 10 messages, hiding them for opts.visibility; with less than a second left one read
// that does not wait is made, and then the wait times out. Messages are de-duplicated by their
// signed bytes. A message that fails its signature check stops the wait as Failed, is never
// used, and its handle is never added to an accepted copy's. A 5xx or a dropped
// connection is read again after a pause, shortened to leave one last read before the limit; a
// rate limit is waited out when its stated wait fits in the time left.
//
// The error is nil when State is Complete or Failed. Otherwise it says why the wait stopped:
// TIMEOUT (the fix is the resume command), RATE_LIMITED, a refusal, or the context's error.
// The outcome then holds what arrived.
func Wait(ctx context.Context, c *notifications.Client, batchID string, rule Rule, opts Options) (Outcome, error) {
	out := Outcome{BatchID: batchID, Rule: rule, State: Pending, handles: map[string][]string{}}
	if rule.Kind == KindNone {
		out.State = Complete
		out.Status = rule.Evaluate(batchID, nil)
		if rule.Operation == "upload" || rule.Operation == "uploadNoResourceType" {
			out.Warnings = append(out.Warnings, notifications.NotNeededWarning(batchID))
		}
		return out, nil
	}
	var accepted []notifications.Message
	warned := map[string]bool{}
	retries := 0
	for {
		if err := ctx.Err(); err != nil {
			return out.finish(), fmt.Errorf("wait stopped: %w", err)
		}
		release := func() {}
		if opts.Turn != nil {
			r, err := opts.Turn(ctx)
			if err != nil {
				return out.finish(), fmt.Errorf("wait stopped: %w", err)
			}
			release = r
		}
		now := opts.now()
		left := opts.Deadline.Sub(now)
		if left <= 0 {
			release()
			return out.finish(), timeoutError(&out)
		}
		// The whole seconds below the time left (left rounded up, less a second): a read never
		// outlasts the limit, and a fraction of a second left over does not end the wait early.
		ws := min(opts.readWait(), int((left-time.Nanosecond)/time.Second))
		ws = max(ws, 0)
		vt := opts.visibility(now)
		out.Hidden = max(out.Hidden, vt)
		if opts.Progress != nil {
			opts.Progress("notifications_read", "batch_id", batchID, "wait_seconds", ws)
		}
		msgs, err := c.Receive(ctx, notifications.Address{BatchID: batchID}, notifications.ReceiveOptions{
			WaitSeconds: ws, MaxMessages: readMessages, Visibility: vt,
			Timeout: min(time.Duration(ws)*time.Second+15*time.Second, left), Once: true,
		})
		release()
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return out.finish(), fmt.Errorf("wait stopped: %w", cerr)
			}
			pause, again := notifications.ReadRetry(err, retries)
			if !again {
				return out.finish(), withResume(err, batchID)
			}
			if left := opts.Deadline.Sub(opts.now()); pause >= left {
				switch {
				case notifications.IsRateLimit(err):
					return out.finish(), withResume(err, batchID)
				case left <= time.Second || ws == 0:
					return out.finish(), timeoutError(&out)
				}
				// Read once more, without waiting, in the last second of the limit.
				pause = left - time.Second
			}
			if !notifications.IsRateLimit(err) {
				retries++
			}
			if err := opts.sleep(ctx, pause); err != nil {
				return out.finish(), fmt.Errorf("wait stopped: %w", err)
			}
			continue
		}
		retries = 0
		for _, m := range msgs {
			if !m.Verification.Usable() {
				// Never used, and its handle is never sent with an accepted copy's.
				out.Rejected = append(out.Rejected, m)
				continue
			}
			k := m.Key()
			if hs, seen := out.handles[k]; seen {
				out.handles[k] = append(hs, m.Handle)
				continue
			}
			out.handles[k] = []string{m.Handle}
			out.warnVerification(m, warned)
			accepted = append(accepted, m)
		}
		out.Status = rule.Evaluate(batchID, accepted)
		switch {
		case len(out.Rejected) > 0:
			out.State = Failed
			return out.finish(), nil
		case out.Status.State != Pending:
			out.State = out.Status.State
			return out.finish(), nil
		case ws == 0:
			// Less than a second was left: that was the last read.
			return out.finish(), timeoutError(&out)
		}
	}
}

// finish adds the warning about unrecognised messages and returns o.
func (o *Outcome) finish() Outcome {
	if n := len(o.Status.Unrecognised); n > 0 && o.Rule.Kind != KindNone {
		o.Warnings = append(o.Warnings, notifications.UnrecognisedWarning(n, o.BatchID))
	}
	return *o
}

// warnVerification adds, once each, the warning for a message used unverified because another
// key signed it or no secret is held.
func (o *Outcome) warnVerification(m notifications.Message, warned map[string]bool) {
	if w := notifications.VerificationWarning(m); w != "" && !warned[w] {
		warned[w] = true
		o.Warnings = append(o.Warnings, w)
	}
}

// withResume returns err with the resume command as its fix when it is RATE_LIMITED, and when
// to run it in its message.
func withResume(err error, batchID string) error {
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.RateLimited {
		return err
	}
	c := *e
	// The fix is the command alone; when to run it is in the message.
	if c.RetryAfter != nil {
		c.Message = strings.TrimSpace(clierr.Sentence(c.Message) + fmt.Sprintf(" Wait %d seconds, then run the command in the fix.", *c.RetryAfter))
	} else {
		c.Message = strings.TrimSpace(clierr.Sentence(c.Message) + " Wait a moment, then run the command in the fix.")
	}
	c.Fix = notifications.ResumeCommand(batchID)
	return &c
}

// timeoutError is TIMEOUT for a wait that ran out, naming the work not reported; the fix is the
// resume command.
func timeoutError(o *Outcome) *clierr.Error {
	noun, verb := o.Outstanding()
	e := clierr.New(clierr.Timeout, clierr.Sentence(fmt.Sprintf("%s under batch %s %s not reported in time",
		capitalize(noun), o.BatchID, verb)))
	e.Fix = notifications.ResumeCommand(o.BatchID)
	return e
}

// Acknowledge acknowledges every handle read for the messages the caller wrote into its result
// (MarkWritten), each message's latest first; nothing else, so the resume command
// returns the rest (Handles). Call it only after the result is written. See AcknowledgeAll.
func Acknowledge(ctx context.Context, c *notifications.Client, o *Outcome) []string {
	return AcknowledgeAll(ctx, c, []*Outcome{o})
}

// AcknowledgeAll acknowledges the handles of every outcome (Handles) in one acknowledgement,
// sent in the service's groups, rather than one after another. Messages that failed their
// check or were not recognised are never sent. A message counts as acknowledged when any of
// its handles answers acked or would acknowledge (a dry run): an older handle of the same
// message answering expired is normal. Messages none of whose handles were, become one warning
// per batch ID and status; when the acknowledgement fails outright, every message not answered
// does, with the error's code. Bound ctx with AckContext.
func AcknowledgeAll(ctx context.Context, c *notifications.Client, outcomes []*Outcome) []string {
	var handles []string
	for _, o := range outcomes {
		handles = append(handles, o.Handles()...)
	}
	if len(handles) == 0 {
		return nil
	}
	results, err := c.Ack(ctx, handles)
	status := map[string]notifications.AckStatus{}
	for _, r := range results {
		status[r.Handle] = r.Status
	}
	var failedCode string
	if err != nil {
		failedCode = "error"
		var e *clierr.Error
		switch {
		case errors.As(err, &e):
			failedCode = string(e.Code)
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			// The acknowledgement ran out of its time (AckContext).
			failedCode = string(clierr.Timeout)
		}
	}
	var warnings []string
	for _, o := range outcomes {
		if len(o.Handles()) == 0 {
			continue
		}
		counts := map[notifications.AckStatus]int{}
		var order []notifications.AckStatus
		for _, m := range o.writtenMsgs() {
			hs := o.handles[m.Key()]
			done := false
			for _, h := range hs {
				if s := status[h]; s == notifications.Acked || s == notifications.WouldAck {
					done = true
				}
			}
			if done {
				continue
			}
			latest := status[hs[len(hs)-1]]
			if latest == "" {
				latest = notifications.AckStatus(failedCode)
			}
			if latest == "" {
				latest = notifications.Unavailable
			}
			if counts[latest] == 0 {
				order = append(order, latest)
			}
			counts[latest]++
		}
		for _, s := range order {
			if s == notifications.Expired {
				warnings = append(warnings, notifications.ExpiredWarning(counts[s], o.BatchID))
				continue
			}
			warnings = append(warnings, notifications.UnackedWarning(counts[s], s, o.BatchID))
		}
	}
	return warnings
}

// AckContext bounds the acknowledgement made after the result is written by the time limit
// (deadline, on the clock now), which bounds the whole command: when it has passed,
// nothing is sent and the messages not acknowledged become a warning. The waits stop
// AckReserve early to leave it time (ReadDeadline).
func AckContext(ctx context.Context, deadline time.Time, now func() time.Time) (context.Context, context.CancelFunc) {
	if now == nil {
		now = time.Now
	}
	return context.WithTimeout(ctx, deadline.Sub(now()))
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
