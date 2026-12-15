package notifications

import (
	"fmt"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// minRead is the shortest time between two reads of --follow: a read that comes back sooner
// with nothing (--wait-seconds 0, or a service that does not hold the read) is followed by a
// pause, so the service is not asked again at once.
const minRead = time.Second

// follower reads for --follow until its deadline, one page of records per read that brought
// something new.
type follower struct {
	o        *ReceiveOptions
	rc       *runctx.Context
	c        *notifications.Client
	addr     notifications.Address
	opts     notifications.ReceiveOptions
	limit    time.Duration
	deadline time.Time
	// seen holds the de-duplication key of every message printed.
	seen    map[string]bool
	warned  map[string]bool
	printed int
	failed  int
	// passed counts the distinct messages written that passed their check: what --count
	// counts.
	passed int
}

// counted reports whether --count was given and that many messages have been written.
func (f *follower) counted() bool {
	return f.o.CountSet && f.passed >= f.o.Count
}

// follow is --follow: it reads until --timeout (DefaultFollowLimit when not given) or an
// interrupt, or, with --count n, until n distinct messages that passed their check are written
// (the read that brings the nth is written whole). The result is the first read that brought
// something; its Next reads on, so the
// runner writes each message, one JSON object per line, as it arrives. A message delivered
// again is printed once; with --ack every delivery's handle is acknowledged. The run ends with
// success at the time limit, PARTIAL when a message failed its check or its acknowledgement,
// CANCELLED on an interrupt (the lines written stay), and with the service's error when it kept
// failing or limited the rate past the time left.
func (o *ReceiveOptions) follow(rc *runctx.Context, c *notifications.Client, addr notifications.Address, opts notifications.ReceiveOptions) (output.Result, error) {
	limit := DefaultFollowLimit
	if rc.Options.TimeoutSet {
		limit = rc.Options.Timeout
	}
	f := &follower{o: o, rc: rc, c: c, addr: addr, opts: opts, limit: limit, deadline: now(rc).Add(limit),
		seen: map[string]bool{}, warned: map[string]bool{}}
	res, err := f.page()
	if err != nil {
		return output.Result{}, err
	}
	if addr.Channel != "" {
		res.Tips = []string{ChannelTip}
	}
	res.DryRun = rc.Options.DryRun
	return res, nil
}

// page reads until a read brings a message not printed yet, and returns those messages as one
// page whose Next reads on; at the deadline it returns the last page (see end).
func (f *follower) page() (output.Result, error) {
	ctx := f.rc.Context()
	retries := 0
	for {
		if ctx.Err() != nil {
			return output.Result{}, cancelled(f.rc.GOOSName(), f.addr)
		}
		start := now(f.rc)
		left := f.deadline.Sub(start)
		if left <= 0 {
			return f.end()
		}
		opts := f.opts
		opts.WaitSeconds = max(0, min(opts.WaitSeconds, int((left-time.Second)/time.Second)))
		opts.Timeout = min(time.Duration(opts.WaitSeconds)*time.Second+15*time.Second, left)
		opts.Once = true
		msgs, err := f.c.Receive(ctx, f.addr, opts)
		if err != nil {
			if interrupted(ctx, err) {
				return output.Result{}, cancelled(f.rc.GOOSName(), f.addr)
			}
			pause, again := notifications.ReadRetry(err, retries)
			if !again || pause >= f.deadline.Sub(now(f.rc)) {
				return output.Result{}, err
			}
			if !notifications.IsRateLimit(err) {
				retries++
			}
			if err := sleep(f.rc, pause); err != nil {
				return output.Result{}, cancelled(f.rc.GOOSName(), f.addr)
			}
			continue
		}
		retries = 0
		records, err := f.records(msgs)
		if err != nil {
			return output.Result{}, err
		}
		if len(records) > 0 {
			res := output.List(records...)
			res.Next = f.page
			if f.counted() {
				// Nothing more is read: the next page is the last.
				res.Next = f.end
			}
			return res, nil
		}
		if took := now(f.rc).Sub(start); took < minRead {
			if err := sleep(f.rc, min(minRead-took, max(0, f.deadline.Sub(now(f.rc))))); err != nil {
				return output.Result{}, cancelled(f.rc.GOOSName(), f.addr)
			}
		}
	}
}

// records acknowledges, with --ack, every delivery of msgs that passed its check (a message
// delivered again included), and returns the records of the messages not printed before. A
// message that failed its check, or whose acknowledgement did not succeed, is a record in the
// batch shape (id, ok, error, then its fields).
func (f *follower) records(msgs []notifications.Message) ([]output.Record, error) {
	var fresh []notifications.Message
	for _, m := range msgs {
		if k := m.Key(); !f.seen[k] {
			f.seen[k] = true
			fresh = append(fresh, m)
		}
	}
	states, ackErr := f.o.acknowledge(f.rc, f.c, msgs, f.deadline)
	if ackErr != nil && interrupted(f.rc.Context(), ackErr) {
		return nil, cancelled(f.rc.GOOSName(), f.addr)
	}
	for _, w := range verificationWarnings(fresh, f.warned) {
		f.rc.Warn(w)
	}
	records := make([]output.Record, 0, len(fresh))
	for _, m := range fresh {
		it := f.o.item(m, states, ackErr)
		f.printed++
		if m.Verification.Usable() {
			f.passed++
		}
		if it.OK {
			records = append(records, output.NewRecord(FieldHandle, it.Fields...))
			continue
		}
		f.failed++
		records = append(records, output.BatchRecords([]output.ItemOutcome{it})...)
	}
	return records, nil
}

// end is the last page, at the deadline or once --count is met: nothing more, the outcome, or
// PARTIAL when a message failed. When the deadline came before --count was met, a warning says
// so, so an agent can tell the two apart.
func (f *follower) end() (output.Result, error) {
	if f.o.CountSet && !f.counted() {
		f.rc.Warn(fmt.Sprintf("Only %d of the %d notifications asked for with --count arrived %s before --timeout (%s).",
			f.passed, f.o.Count, where(f.addr), f.limit))
	}
	if f.failed > 0 {
		e := clierr.New(clierr.Partial, fmt.Sprintf("%d of %s failed their check or were not acknowledged.", f.failed, plural(f.printed)))
		e.Fix = "Each failed line's error says why. Messages not acknowledged can be read again with " + resumeCommand(f.rc.GOOSName(), f.addr) + "."
		return output.Result{}, e
	}
	res := output.List()
	res.Outcome = fmt.Sprintf("Read %s %s in %s.", plural(f.printed), where(f.addr), f.limit)
	if f.counted() {
		res.Outcome = fmt.Sprintf("Read %s %s; stopped at --count %d.", plural(f.printed), where(f.addr), f.o.Count)
	}
	return res, nil
}
