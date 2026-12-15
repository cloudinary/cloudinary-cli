package apicmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/api/ops"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/wait"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// `cld api <operation> --wait`. It is
// offered on exactly the operations of the shared rules table (wait.Operations). The request
// carries a batch ID and the polling target as its notification address; the notifications
// filed under the batch ID are read until the operation's rule says the work is finished, and
// stdout is one object {response, notifications, wait} holding the service's response bytes
// unchanged. A wait that runs out or fails prints nothing on stdout, as every failure of a
// command whose result is one document, and acknowledges
// nothing; its fix is the resume command, in its follow form when messages already read stay
// hidden for a while. Messages are acknowledged only once the result is written
// (output.Result.AfterData), within the time limit.

// Names of the flags --wait adds to an operation it is offered on.
const (
	flagWait     = "wait"
	flagNoVerify = "no-verify"
)

// EventWaiting is the notice, shown before the first read and also with --quiet, naming the
// batch ID and the command that reads it.
const EventWaiting = "api.waiting"

// Fields of the --wait result.
var waitFields = []string{"response", "notifications", "wait"}

// waitOffered reports whether --wait is offered on op.
func waitOffered(op *ops.Operation) bool {
	_, ok := wait.Supported(op.ID)
	return ok
}

// waitUsage is the description of --wait for op: what finishes the wait, then how to resume.
func waitUsage(op *ops.Operation) string {
	w, _ := wait.Supported(op.ID)
	return "Wait until the background work is finished: " + strings.TrimPrefix(w.Help, "--wait: ") +
		"; then print {response, notifications, wait}. On TIMEOUT the fix is the command that reads the rest; " +
		"notifications are kept 24 hours. Reads the batch ID only, never a named channel"
}

// noVerifyUsage is the description of --no-verify.
const noVerifyUsage = "With --wait, do not check the notifications' signatures"

// paramFlagOf returns the flag of op's parameter called name, and whether op has it.
func (o *opCmd) paramFlagOf(name string) (string, bool) {
	for _, p := range o.params {
		if p.Name == name {
			return p.flag, true
		}
	}
	return "", false
}

// checkWaitFlags refuses, before anything is sent, --wait or --no-verify on an operation --wait
// is not offered on (they reach the run as unknown parameters there), --no-verify without
// --wait, and --wait with --body, which would carry the notification address unchecked.
func (o *opCmd) checkWaitFlags(unknown []Unknown) error {
	for _, u := range unknown {
		switch NormalizeFlag(u.Name) {
		case flagWait:
			return wait.NotOffered(o.op.ID)
		case flagNoVerify:
			e := wait.NotOffered(o.op.ID)
			e.Message = "--no-verify only applies with --wait, and --wait is not offered for " + o.op.ID + "."
			return e
		}
	}
	if !waitOffered(o.op) {
		return nil
	}
	if o.noVerify && !o.wait {
		return usage("--no-verify only applies with --wait.", "Add --wait to wait for the notifications, or drop --no-verify.")
	}
	if o.wait && o.cmd.Flags().Changed(flagBody) {
		return usage(fmt.Sprintf("--%s cannot be used with --%s.", flagWait, flagBody),
			fmt.Sprintf("Pass the parameters as flags with --%s: it sets the batch ID and the notification address itself.", flagWait))
	}
	return nil
}

// prepareWait gives the request its batch ID and polling target, before the flags are parsed:
// the user's --batch-id, checked against the service's rule and used as given, else one made
// by cld; notification_url always, and eager_notification_url when eager work is asked for. A
// notification address that is not the polling target is USAGE, also when sent as an
// unknown parameter. It returns the batch ID.
func (o *opCmd) prepareWait(send []Unknown) (string, error) {
	f := o.cmd.Flags()
	for _, u := range send {
		if n := u.wireName(); (n == "notification_url" || n == "eager_notification_url") && u.Value != notifications.PollTarget {
			return "", notPollTarget("--" + u.Name)
		}
	}
	batchFlag, _ := o.paramFlagOf("batch_id")
	id := ""
	if pv := o.paramValue(batchFlag); pv != nil && len(pv.raw) > 0 {
		id = pv.raw[len(pv.raw)-1]
		if err := notifications.CheckBatchID("--"+batchFlag, id); err != nil {
			return "", err
		}
	} else {
		var err error
		if id, err = notifications.NewBatchID(nil); err != nil {
			return "", err
		}
		if err := f.Set(batchFlag, id); err != nil {
			return "", err
		}
	}
	eagerFlag, hasEager := o.paramFlagOf("eager")
	eagerAsked := hasEager && f.Changed(eagerFlag)
	for _, name := range []string{"notification_url", "eager_notification_url"} {
		flag, ok := o.paramFlagOf(name)
		if !ok {
			continue
		}
		pv := o.paramValue(flag)
		if pv != nil && len(pv.raw) > 0 {
			for _, v := range pv.raw {
				if v != notifications.PollTarget {
					return "", notPollTarget("--" + flag)
				}
			}
			continue
		}
		if name == "notification_url" || eagerAsked {
			if err := f.Set(flag, notifications.PollTarget); err != nil {
				return "", err
			}
		}
	}
	return id, nil
}

// paramValue returns the value of the parameter flag called flag, or nil.
func (o *opCmd) paramValue(flag string) *paramValue {
	for i, p := range o.params {
		if p.flag == flag {
			return o.values[i]
		}
	}
	return nil
}

// notPollTarget is USAGE for a notification address other than the polling target under --wait.
func notPollTarget(flag string) *clierr.Error {
	return usage(fmt.Sprintf("%s must be %s with --%s: --%s reads the anonymous polling target only.", flag, notifications.PollTarget, flagWait, flagWait),
		fmt.Sprintf("Drop %s (--%s sets it), or drop --%s and read the notifications with cld notifications receive.", flag, flagWait, flagWait))
}

// now is the run's clock.
func now(rc *runctx.Context) time.Time {
	if rc.Now != nil {
		return rc.Now()
	}
	return time.Now()
}

// boundRequest limits req so the first request ends by deadline.
func boundRequest(rc *runctx.Context, cl *transport.Client, req *transport.Request, deadline time.Time) {
	left := deadline.Sub(now(rc))
	if left <= 0 {
		left = time.Millisecond
	}
	limit := req.Timeout
	if limit == 0 {
		limit = cl.DefaultTimeout
	}
	if limit == 0 || left < limit {
		req.Timeout = left
	}
}

// waitFor waits on the notifications of the operation's response and returns the envelope, or,
// when the wait does not finish, a result with no data that stops the run with the reason.
func (o *opCmd) waitFor(rc *runctx.Context, cl *transport.Client, batchID string, deadline time.Time, resp transport.Response, warnings []string) (output.Result, error) {
	if err := transport.CheckJSON(resp.Status, resp.Body); err != nil {
		return output.Result{}, err
	}
	rule, err := wait.RuleFor(o.op.ID, resp.Body)
	if err != nil {
		return output.Result{}, err
	}
	creds, err := rc.Credentials()
	if err != nil {
		return output.Result{}, err
	}
	nc := &notifications.Client{
		Transport: cl, Cloud: creds.CloudName, APIKey: creds.APIKey, Secret: creds.APISecret,
		NoVerify: o.noVerify, Sleep: rc.Sleep,
	}
	if rule.Kind != wait.KindNone {
		// The batch ID is on stderr before the first read, also with --quiet.
		text, fields := wait.Notice(rule.Kind.Noun(), o.op.ID, batchID, rule.Kind, deadline.Sub(now(rc)),
			output.Field{Name: "operation", Value: o.op.ID})
		rc.Notice(EventWaiting, []string{text}, fields...)
	}
	limit := wait.Limit(rc.Options.Timeout, rc.Options.TimeoutSet)
	out, werr := wait.Wait(rc.Context(), nc, batchID, rule, wait.Options{
		// The wait stops a little before the deadline, so the acknowledgement fits in the limit.
		Deadline: wait.ReadDeadline(deadline, limit), Now: rc.Now, Sleep: rc.Sleep,
		Progress: func(event string, kv ...any) { rc.Progress(event, kvFields(kv)...) },
	})
	warnings = append(warnings, out.Warnings...)
	if werr != nil || out.State == wait.Failed {
		// No result reaches the runner: the warnings of the wait go with the error.
		for _, w := range out.Warnings {
			rc.Warn(w)
		}
	}
	switch {
	case werr != nil:
		return output.Result{}, o.stopWait(rc, &out, werr)
	case out.State == wait.Failed:
		// The fix of the failure as it stands: the service's failure is corrected and the
		// command run again (it sends the request again), and a message that failed its check
		// is inspected with --no-verify. The resume command, which would read and acknowledge
		// the failure, is not the next step.
		e := out.Error()
		if len(out.Rejected) > 0 {
			e.Fix = clierr.Sentence(e.Fix) + " Read it with: cld notifications receive --batch-id " + batchID + " --no-verify"
		}
		return output.Result{}, e
	}
	// Every message used is in the envelope's notifications.
	out.MarkWritten(out.Status.Used...)
	res := output.RawJSON(envelope(resp.Body, &out), "", "")
	res.Warnings = warnings
	res.Outcome = fmt.Sprintf("%s %s: HTTP %d; wait %s (%s, batch %s).", o.op.Method, o.op.Path, resp.Status, out.Wait(), rule.Kind, batchID)
	res.AfterData = func() []string {
		// Bounded by the time limit (wait.AckContext); one that does not finish is a warning.
		ctx, cancel := wait.AckContext(rc.Context(), deadline, rc.Now)
		defer cancel()
		return wait.Acknowledge(ctx, nc, &out)
	}
	return res, nil
}

// unanswered is the error of the first request of --wait that ran out of the time limit of
// --timeout: it was sent under batchID and may have been accepted, so the message names the
// batch and the limit, and the fix says what to do either way.
func unanswered(rc *runctx.Context, batchID string, err error) error {
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Timeout || rc.Context().Err() != nil {
		return err
	}
	secs := int(rc.Options.Timeout / time.Second)
	unit := "seconds"
	if secs == 1 {
		unit = "second"
	}
	c := clierr.New(clierr.Timeout, fmt.Sprintf("The request was not answered within the time limit of %d %s (--timeout); it may have been accepted under batch %s. "+
		"If it was, the command in the fix reads its notifications; if not, run the same command again with a longer --timeout.", secs, unit, batchID))
	c.Fix = notifications.ResumeCommand(batchID)
	// The same command is the summary's next action (contract, Errors).
	rc.FailAction(wait.ResumeAction(batchID, "Read and acknowledge the notifications of batch "+batchID+", if its request was accepted."))
	return c
}

// stopWait is the error of a wait that did not finish: err, with the resume command, alone, as
// the fix of TIMEOUT, CANCELLED and RATE_LIMITED, and named in the fix of any other. Nothing has
// been acknowledged, and stdout stays empty. After TIMEOUT, CANCELLED and RATE_LIMITED the resume
// command is also the summary's next action (runctx.FailAction). When the wait read messages, they
// stay hidden up to their visibility time, so the plain resume command run at once would return
// nothing: the fix and the next action are then its follow form, which reads until they reappear.
func (o *opCmd) stopWait(rc *runctx.Context, out *wait.Outcome, err error) *clierr.Error {
	batchID := out.BatchID
	resume := notifications.ResumeCommand(batchID)
	var e *clierr.Error
	if !errors.As(err, &e) {
		if rc.Context().Err() != nil {
			e = clierr.New(clierr.Cancelled, "Interrupted while waiting for batch "+batchID+".")
			if out.Reappear() == "" {
				e.Message = "Interrupted while waiting for batch " + batchID + "; nothing was acknowledged."
			}
		} else {
			e = clierr.New(clierr.Internal, err.Error())
		}
	}
	c := *e
	switch {
	case c.Code == clierr.Timeout || c.Code == clierr.Cancelled || c.Code == clierr.RateLimited:
		// The fix is the resume command alone (a RATE_LIMITED message says when to run it).
		what := "Read and acknowledge the notifications of batch " + batchID + "."
		c.Fix = resume
		action := wait.ResumeAction(batchID, what)
		if r := out.Reappear(); r != "" {
			c.Message = clierr.Sentence(c.Message) + " " + r
			// Nothing was acknowledged: the follow form stops once everything outstanding is
			// read, when the rule says how much that is (out.Remaining).
			c.Fix = notifications.ResumeFollowCommand(batchID, out.Hidden, out.Remaining())
			action = wait.ResumeFollowAction(batchID, out.Hidden, out.Remaining(), what)
		}
		rc.FailAction(action)
	case !strings.Contains(c.Fix, resume):
		c.Fix = clierr.Sentence(c.Fix) + " The request was sent; to read what is filed under batch " + batchID + ", run " + resume
	}
	return &c
}

// kvFields turns key and value pairs into progress fields.
func kvFields(kv []any) []output.Field {
	var out []output.Field
	for i := 0; i+1 < len(kv); i += 2 {
		out = append(out, output.Field{Name: fmt.Sprint(kv[i]), Value: kv[i+1]})
	}
	return out
}

// envelope is the --wait result: {"response": the response's bytes unchanged (outer white
// space trimmed), "notifications": the messages the rule used, "wait": how it went}. Each
// notification is the signed bytes as received.
func envelope(response []byte, out *wait.Outcome) []byte {
	var b bytes.Buffer
	b.WriteString(`{"response":`)
	b.Write(bytes.TrimSpace(response))
	b.WriteString(`,"notifications":[`)
	for i, m := range out.Status.Used {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"handle":%s,"batch_id":%s,"type":%s,"verified":%t,"verification":%s,"notification":`,
			jsonString(m.Handle), jsonString(m.BatchID), jsonString(m.Type()), m.Verified(), jsonString(string(m.Verification)))
		b.Write(m.Notification)
		b.WriteByte('}')
	}
	fmt.Fprintf(&b, `],"wait":{"state":%s,"kind":%s,"batch_id":%s,"unrecognised":[`,
		jsonString(out.Wait()), jsonString(string(out.Rule.Kind)), jsonString(out.BatchID))
	for i, m := range out.Status.Unrecognised {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"handle":%s,"type":%s,"notification":`, jsonString(m.Handle), jsonString(m.Type()))
		b.Write(m.Notification)
		b.WriteByte('}')
	}
	b.WriteString("]}}")
	return b.Bytes()
}

// jsonString is s as a JSON string, with no HTML escaping.
func jsonString(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(b.String(), "\n")
}
