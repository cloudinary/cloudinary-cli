package notifications

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
)

// ReceiveUse is the usage line of `cld notifications receive`.
const ReceiveUse = "receive (--batch-id <id> | --channel <name>)"

// ReceiveShort is its one-line summary.
const ReceiveShort = "Read the notifications of a batch ID or a channel; --ack acknowledges them."

// ReceiveLong is its help text.
const ReceiveLong = "Reads once, waiting up to --wait-seconds when there is nothing; no messages is a success\n" +
	"with an empty list. Each message has the handle that acknowledges it and the notification\n" +
	"exactly as the service sent it. A message read and not acknowledged is read again after\n" +
	"--visibility seconds, with a new handle; messages are kept for 24 hours.\n" +
	"--ack acknowledges each message that passed its signature check before printing, so the\n" +
	"result says how each acknowledgement went: an interrupted run can lose what it had\n" +
	"acknowledged and not yet printed. A message that fails its check is never acknowledged.\n" +
	"--follow keeps reading, one JSON object per line as each message arrives, until --timeout\n" +
	"(default 120 seconds) or an interrupt. With --count <n> it stops, with success, once n\n" +
	"distinct messages that passed their check are written; a warning says when --timeout came first.\n" +
	"Readers of one channel compete: each message goes to one of them."

// ReceiveExamples returns example command lines for help, as a new slice.
func ReceiveExamples() []string {
	return []string{
		"cld notifications receive --batch-id cld-Zk3v0pQ7mX1cR8tYb2NwEA --ack",
		"cld notifications receive --channel orders --max 50 --json",
		"cld notifications receive --channel orders --follow --ack --timeout 1",
	}
}

// ReceiveFields returns the declared fields of a message record, in order.
func ReceiveFields() []string {
	return []string{FieldHandle, FieldBatchID, FieldChannel, FieldType, FieldTimestamp, FieldVerified,
		FieldVerification, FieldAck, FieldNotification, FieldSignedPayload}
}

// ReceiveDefaultFields returns the columns of the default table: the contract's type,
// verification, ack and handle, in declared order (the ID first, as every table has it).
func ReceiveDefaultFields() []string {
	return []string{FieldHandle, FieldType, FieldVerification, FieldAck}
}

// Defaults of the flags.
const (
	DefaultWaitSeconds       = 20
	DefaultFollowWaitSeconds = 60
	DefaultMax               = 10
	DefaultVisibility        = 30
	// DefaultFollowLimit is how long --follow reads when --timeout is not given: the time limit
	// of --wait.
	DefaultFollowLimit = 120 * time.Second
)

// ReceiveOptions are the flags of `cld notifications receive`.
type ReceiveOptions struct {
	BatchID, Channel        string
	BatchIDSet, ChannelSet  bool
	WaitSeconds             int
	WaitSecondsSet          bool
	Max, Visibility         int
	Ack, Follow             bool
	Count                   int
	CountSet                bool
	NoVerify, SignedPayload bool
}

// BindReceiveFlags adds the command's flags to fs, bound to o.
func BindReceiveFlags(fs *pflag.FlagSet, o *ReceiveOptions) {
	fs.StringVar(&o.BatchID, "batch-id", "", "Read the messages filed under this batch `id`")
	assets.NoteGiven(fs, "batch-id", &o.BatchIDSet)
	fs.StringVar(&o.Channel, "channel", "", "Read the channel with this `name`; readers of one channel compete")
	assets.NoteGiven(fs, "channel", &o.ChannelSet)
	fs.IntVar(&o.WaitSeconds, "wait-seconds", DefaultWaitSeconds, "How long one read waits when there is nothing, 0 to 60 (60 with --follow)")
	assets.NoteGiven(fs, "wait-seconds", &o.WaitSecondsSet)
	fs.IntVar(&o.Max, "max", DefaultMax, "Most messages in one read, 1 to 100")
	fs.IntVar(&o.Visibility, "visibility", DefaultVisibility, "How long, in `seconds`, a message read here stays hidden from other reads, 1 to 600")
	fs.BoolVar(&o.Ack, "ack", false, "Acknowledge each message that passed its check, then print")
	fs.BoolVar(&o.Follow, "follow", false, "Keep reading until --timeout or an interrupt; one JSON object per line")
	fs.IntVar(&o.Count, "count", 0, "With --follow, stop once `n` distinct messages that passed their check are written")
	assets.NoteGiven(fs, "count", &o.CountSet)
	fs.BoolVar(&o.NoVerify, "no-verify", false, "Do not check signatures")
	fs.BoolVar(&o.SignedPayload, "signed-payload", false, "Add the exact signed bytes (base64url) to each message")
}

// address returns the address and limits of a read, or USAGE naming the flag: exactly one of
// --batch-id and --channel, neither given empty, and every limit in range. Nothing is sent and
// no credential is read before this passes.
func (o *ReceiveOptions) address(rc *runctx.Context) (notifications.Address, notifications.ReceiveOptions, error) {
	addr := notifications.Address{BatchID: o.BatchID, Channel: o.Channel}
	ws := o.WaitSeconds
	if o.Follow && !o.WaitSecondsSet {
		ws = DefaultFollowWaitSeconds
	}
	opts := notifications.ReceiveOptions{WaitSeconds: ws, MaxMessages: o.Max, Visibility: o.Visibility}
	usage := func(msg, fix string) error {
		return assets.UsageError(msg, fix+" Nothing was sent.")
	}
	switch {
	case !o.BatchIDSet && !o.ChannelSet:
		return addr, opts, usage("Give --batch-id or --channel.",
			"Read one batch with --batch-id <id>, or one channel with --channel <name>. "+OldChannelRoute(rc.GOOSName(), "receive"))
	case o.BatchIDSet && o.ChannelSet:
		return addr, opts, usage("Give --batch-id or --channel, not both.",
			"Read one batch with --batch-id <id>, or one channel with --channel <name>.")
	case o.ChannelSet && strings.TrimSpace(o.Channel) == "":
		return addr, opts, usage("--channel is empty.", "Name the channel to read with --channel <name>.")
	case o.BatchIDSet && o.BatchID == "":
		return addr, opts, usage("--batch-id is empty.", "Give the batch ID to read with --batch-id <id>.")
	case o.Follow && rc.Options.JQSet:
		return addr, opts, usage("--jq does not apply to --follow, which prints one JSON object per line as each message arrives.",
			"Drop --jq, and pipe the lines to jq instead.")
	case o.CountSet && !o.Follow:
		return addr, opts, usage("--count only applies with --follow.",
			"Add --follow to read until n messages have arrived, or drop --count and use --max for the most messages in one read.")
	case o.CountSet && o.Count < 1:
		return addr, opts, usage(fmt.Sprintf("--count must be at least 1, not %d.", o.Count),
			"Give the number of messages to wait for with --count <n>, 1 or more.")
	}
	return addr, opts, notifications.Check(addr, opts)
}

// Run reads once (or, with --follow, until the time limit) and returns the messages. With --ack
// it acknowledges, before returning, each message that passed its signature check. A message
// that failed it, or an acknowledgement that did not succeed, makes the result the batch shape
// (each item's id is the handle) and the run PARTIAL.
func (o *ReceiveOptions) Run(rc *runctx.Context, args []string) (output.Result, error) {
	addr, opts, err := o.address(rc)
	if err != nil {
		return output.Result{}, err
	}
	if !o.Ack {
		// Without --ack it only reads: a dry run has nothing to preview.
		if res, ok := rc.ReadOnlyDryRun(); ok {
			return res, nil
		}
	}
	c, err := client(rc, o.NoVerify)
	if err != nil {
		return output.Result{}, err
	}
	if o.Ack && rc.Options.DryRun {
		return o.plan(rc, c, addr, opts)
	}
	if o.Follow {
		return o.follow(rc, c, addr, opts)
	}
	ctx := rc.Context()
	var deadline time.Time // the time limit of --timeout, which also bounds the acknowledgement
	if rc.Options.TimeoutSet {
		deadline = now(rc).Add(rc.Options.Timeout)
		// --timeout limits the request: the read's own wait is shortened to fit in it.
		opts.WaitSeconds = min(opts.WaitSeconds, max(0, int((rc.Options.Timeout-time.Second)/time.Second)))
		opts.Timeout = rc.Options.Timeout
	}
	msgs, err := c.Receive(ctx, addr, opts)
	if err != nil {
		if interrupted(ctx, err) {
			return output.Result{}, cancelled(rc.GOOSName(), addr)
		}
		return output.Result{}, err
	}
	states, ackErr := o.acknowledge(rc, c, msgs, deadline)
	if ackErr != nil && interrupted(ctx, ackErr) {
		return output.Result{}, cancelled(rc.GOOSName(), addr)
	}
	res := o.result(msgs, states, ackErr)
	res.Outcome = outcome(addr, msgs, states)
	res.OutcomeSaysEmpty = len(msgs) == 0
	res.Warnings = verificationWarnings(msgs, map[string]bool{})
	if addr.Channel != "" {
		res.Tips = []string{ChannelTip}
	}
	res.DryRun = rc.Options.DryRun
	return res, nil
}

// AckDryRunWarning is the warning of --ack --dry-run, so the plan's second step reaches the
// summary line too.
const AckDryRunWarning = "--dry-run: nothing was read or acknowledged; without --dry-run each message read that passes its check is acknowledged."

// plan is --ack --dry-run: nothing is sent, not even the read, since a read hides what it
// returns for the visibility time. The result is the read it would send, described as a dry
// run of cld api describes a request, and the outcome says that each message read that passes
// its check would be acknowledged. With --follow the plan is its first read.
func (o *ReceiveOptions) plan(rc *runctx.Context, c *notifications.Client, addr notifications.Address, opts notifications.ReceiveOptions) (output.Result, error) {
	desc, err := c.PlanReceive(rc.Context(), addr, opts)
	if err != nil {
		return output.Result{}, err
	}
	res := output.RawJSON(desc, "", "")
	res.DryRun = true
	res.Outcome = fmt.Sprintf("Nothing sent; would read the notifications %s and acknowledge each one that passes its check.", where(addr))
	res.Warnings = []string{AckDryRunWarning}
	if addr.Channel != "" {
		res.Tips = []string{ChannelTip}
	}
	return res, nil
}

// acknowledge acknowledges, with --ack, the messages that passed their check, and returns each
// handle's state. A request that failed is returned with the states answered before it. A
// deadline that is set (the time limit of --timeout) bounds it: no resend is made whose pause
// does not end before it, on the run's clock, and the request ends by it; the error is then
// TIMEOUT, and each handle not acknowledged keeps its failure state.
func (o *ReceiveOptions) acknowledge(rc *runctx.Context, c *notifications.Client, msgs []notifications.Message, deadline time.Time) (map[string]notifications.AckStatus, error) {
	if !o.Ack {
		return nil, nil
	}
	var handles []string
	for _, m := range msgs {
		if m.Verification.Usable() {
			handles = append(handles, m.Handle)
		}
	}
	states := map[string]notifications.AckStatus{}
	if len(handles) == 0 {
		return states, nil
	}
	ctx := rc.Context()
	if !deadline.IsZero() {
		bounded, sleep := *c, c.Sleep
		bounded.Sleep = func(ctx context.Context, d time.Duration) error {
			if now(rc).Add(d).After(deadline) {
				return errAckLimit
			}
			return pause(ctx, sleep, d)
		}
		c = &bounded
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, deadline.Sub(now(rc)))
		defer cancel()
	}
	results, err := c.Ack(ctx, handles)
	for _, r := range results {
		states[r.Handle] = r.Status
	}
	if err != nil && rc.Context().Err() == nil && (errors.Is(err, errAckLimit) || errors.Is(err, context.DeadlineExceeded)) {
		e := clierr.New(clierr.Timeout, fmt.Sprintf("The acknowledgement did not finish within the time limit of %s (--timeout).", rc.Options.Timeout))
		e.Fix = "Run the same command again with a longer --timeout: messages not acknowledged are read again after their visibility time."
		err = e
	}
	return states, err
}

// errAckLimit is the pause before a resend of an acknowledgement refused because it would end
// after the time limit.
var errAckLimit = errors.New("the time limit would pass before the acknowledgement is sent again")

// pause waits d with sleep, or a timer when sleep is nil, or until ctx is done.
func pause(ctx context.Context, sleep func(context.Context, time.Duration) error, d time.Duration) error {
	if sleep != nil {
		return sleep(ctx, d)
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

// result builds the records of msgs: a list when every message passed its check and every
// acknowledgement succeeded, else the batch shape.
func (o *ReceiveOptions) result(msgs []notifications.Message, states map[string]notifications.AckStatus, ackErr error) output.Result {
	items := make([]output.ItemOutcome, len(msgs))
	failed := false
	for i, m := range msgs {
		it := o.item(m, states, ackErr)
		failed = failed || !it.OK
		items[i] = it
	}
	if failed {
		return output.Batch(items...)
	}
	records := make([]output.Record, len(items))
	for i, it := range items {
		records[i] = output.NewRecord(FieldHandle, it.Fields...)
	}
	res := output.List(records...)
	if res.Records == nil {
		res.Records = []output.Record{}
	}
	return res
}

// item is one message's outcome: its fields, and an error when it failed its check or its
// acknowledgement did not succeed.
func (o *ReceiveOptions) item(m notifications.Message, states map[string]notifications.AckStatus, ackErr error) output.ItemOutcome {
	it := output.ItemOutcome{ID: m.Handle, OK: true}
	ack := ""
	switch {
	case !m.Verification.Usable():
		it.OK, it.Error = false, signatureItemError()
		if o.Ack {
			ack = NotSent
		}
	case o.Ack:
		st, answered := states[m.Handle]
		switch {
		case !answered && ackErr != nil:
			ack = string(notifications.Unavailable)
			it.OK, it.Error = false, errorItem(ackErr)
		case !answered:
			ack = string(notifications.Unavailable)
			it.OK, it.Error = false, ackItemError(notifications.Unavailable)
		default:
			ack = string(st)
			if e := ackItemError(st); e != nil {
				it.OK, it.Error = false, e
			}
		}
	}
	it.Fields = messageFields(m, ack, o.SignedPayload)
	return it
}

// verificationWarnings returns, once each (warned records those given), the warnings for
// messages used unverified: signed with another key, or no secret held.
func verificationWarnings(msgs []notifications.Message, warned map[string]bool) []string {
	var out []string
	for _, m := range msgs {
		if w := notifications.VerificationWarning(m); w != "" && !warned[w] {
			warned[w] = true
			out = append(out, w)
		}
	}
	return out
}

// where names an address for people: "under batch <id>" or "in channel <name>".
func where(addr notifications.Address) string {
	if addr.Channel != "" {
		return "in channel " + addr.Channel
	}
	return "under batch " + addr.BatchID
}

// outcome is the run's outcome sentence.
func outcome(addr notifications.Address, msgs []notifications.Message, states map[string]notifications.AckStatus) string {
	if len(msgs) == 0 {
		return fmt.Sprintf("No notifications %s.", where(addr))
	}
	s := fmt.Sprintf("Read %s %s", plural(len(msgs)), where(addr))
	if states != nil {
		n := 0
		for _, st := range states {
			if ackOK(st) {
				n++
			}
		}
		s += fmt.Sprintf("; acknowledged %d", n)
	}
	return s + "."
}

// safeWord is text a shell takes as one word as it is.
var safeWord = regexp.MustCompile(`^[A-Za-z0-9_\-./:]+$`)

// resumeCommand is the command that reads and acknowledges what is left at addr, written for
// goos (shellword: a channel name that is not a safe word goes in quotes); when the channel's
// name cannot be written safely there, the command is described in prose instead.
func resumeCommand(goos string, addr notifications.Address) string {
	if addr.BatchID != "" {
		return notifications.ResumeCommand(addr.BatchID) // a batch ID is only ever a safe word
	}
	name, ok := addr.Channel, true
	if !safeWord.MatchString(name) {
		name, ok = shellword.QuoteAlways(goos, name)
	}
	if !ok {
		return "cld notifications receive with --ack and --channel set to the channel's name (" + shellword.NotShown + ")"
	}
	return "cld notifications receive --channel " + name + " --ack"
}

// cancelled is CANCELLED for a read of addr that was interrupted; the fix is the resume command.
func cancelled(goos string, addr notifications.Address) error {
	e := clierr.New(clierr.Cancelled, "Interrupted: messages read and not acknowledged are read again after their visibility time.")
	e.Fix = "Run " + resumeCommand(goos, addr) + " to read them; they are kept for 24 hours."
	return e
}
