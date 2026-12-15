// Package notifications is the `cld notifications` group: `receive` reads the polling notifications
// filed under a batch ID or in a named channel, and `ack` acknowledges them by handle. They are the
// resume route after a
// `--wait` that ran out, and serve work for which `--wait` is not offered.
//
// The service calls, the signature check and the refusals are internal/core/notifications'. The
// commands return data or a typed error and never write to a stream.
package notifications

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
)

// GroupUse is the group's name.
const GroupUse = "notifications"

// GroupShort is the group's one-line summary.
const GroupShort = "Read and acknowledge polling notifications: resume a --wait, or read a channel."

// GroupLong is the group's help text.
const GroupLong = "Cloudinary files the notifications of a request sent with notification_url=poll://* and a\n" +
	"batch_id under that batch ID, and those of a trigger in a named channel. They are kept for 24\n" +
	"hours, until they are acknowledged.\n" +
	"`cld upload --wait` returns the finished result itself; when its wait runs out (TIMEOUT), the\n" +
	"fix is the resume command: cld notifications receive --batch-id <id> --ack.\n" +
	"--wait never uses a named channel. Readers of one channel compete: each message goes to one\n" +
	"of them. To acknowledge what a read printed:\n" +
	"cld notifications receive --channel orders --ndjson | cld notifications ack -"

// GroupExamples returns example command lines for the group's help, as a new slice.
func GroupExamples() []string {
	return []string{
		"cld notifications receive --batch-id cld-Zk3v0pQ7mX1cR8tYb2NwEA --ack",
	}
}

// The fields of a message record (contract, cld notifications receive), in order.
const (
	FieldHandle        = "handle"
	FieldBatchID       = "batch_id"
	FieldChannel       = "channel"
	FieldType          = "type"
	FieldTimestamp     = "timestamp"
	FieldVerified      = "verified"
	FieldVerification  = "verification"
	FieldAck           = "ack"
	FieldNotification  = "notification"
	FieldSignedPayload = "signed_payload"
)

// NotSent is the ack state of a message that failed its signature check: it is never
// acknowledged.
const NotSent = "not sent"

// ChannelTip is the tip of a read from a channel.
const ChannelTip = "Readers of one channel compete: each message goes to one of them."

// client builds the notifications client of the run: the run's API client (its host, upload_prefix
// included, its proxy, --timeout and --dry-run), and the key pair held, for the signature check.
func client(rc *runctx.Context, noVerify bool) (*notifications.Client, error) {
	creds, err := rc.Credentials()
	if err != nil {
		return nil, err
	}
	cl, err := rc.Client()
	if err != nil {
		return nil, err
	}
	return &notifications.Client{
		Transport: cl, Cloud: creds.CloudName, APIKey: creds.APIKey, Secret: creds.APISecret,
		NoVerify: noVerify, Sleep: rc.Sleep,
	}, nil
}

// now is the run's clock.
func now(rc *runctx.Context) time.Time {
	if rc.Now != nil {
		return rc.Now()
	}
	return time.Now()
}

// sleep pauses d on the run's clock, or until the run is cancelled.
func sleep(rc *runctx.Context, d time.Duration) error {
	ctx := rc.Context()
	if rc.Sleep != nil {
		return rc.Sleep(ctx, d)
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

// interrupted reports whether err comes from the run being cancelled.
func interrupted(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.Canceled)
}

// messageFields are a message's record fields, in the contract's order; ack is its
// acknowledgement state ("" without --ack). signed adds signed_payload.
func messageFields(m notifications.Message, ack string, signed bool) []output.Field {
	fields := []output.Field{
		{Name: FieldHandle, Value: m.Handle},
		{Name: FieldBatchID, Value: m.BatchID},
		{Name: FieldChannel, Value: m.Channel},
		{Name: FieldType, Value: m.Type()},
		{Name: FieldTimestamp, Value: m.Timestamp},
		{Name: FieldVerified, Value: m.Verified()},
		{Name: FieldVerification, Value: string(m.Verification)},
		{Name: FieldAck, Value: ack},
		{Name: FieldNotification, Value: json.RawMessage(m.Notification)},
	}
	if signed {
		fields = append(fields, output.Field{Name: FieldSignedPayload, Value: m.SignedPayload})
	}
	return fields
}

// ackOK reports whether an acknowledgement state is a success: acked, or a dry run's.
func ackOK(s notifications.AckStatus) bool {
	return s == notifications.Acked || s == notifications.WouldAck
}

// ackItemError is the item error of a handle whose acknowledgement answered s (contract, cld
// notifications ack); nil for acked and a dry run's state.
func ackItemError(s notifications.AckStatus) *output.ItemError {
	var code clierr.Code
	var msg, fix string
	switch s {
	case notifications.Acked, notifications.WouldAck:
		return nil
	case notifications.Expired, notifications.Stale:
		code, msg = clierr.Conflict, fmt.Sprintf("The handle is %s.", s)
		fix = "The handle is no longer current (it timed out, was replaced by a later read, or the message is already acknowledged). Read again for a fresh handle."
	case notifications.Malformed:
		code, msg = clierr.Usage, "The service says this is not a handle."
		fix = "This is not a handle. Copy handle from cld notifications receive."
	case notifications.Forbidden:
		code, msg = clierr.Forbidden, "The service refused to acknowledge this message."
		fix = "These credentials may not acknowledge this message."
	case notifications.Unavailable:
		code, msg = clierr.API, "The service could not process this acknowledgement."
		fix = "The service could not process it. Run the same command again."
	default:
		code, msg = clierr.API, fmt.Sprintf("The service answered %q for this handle.", string(s))
		fix = clierr.RetryThenReport("Run the same command again")
	}
	return &output.ItemError{Code: string(code), Message: msg, Fix: fix}
}

// signatureItemError is the item error of a message that failed its signature check (API).
func signatureItemError() *output.ItemError {
	e := notifications.SignatureError()
	return &output.ItemError{Code: string(e.Code), Message: e.Message, Fix: e.Fix}
}

// errorItem is the item error of err, a failed request: its code, message and fix.
func errorItem(err error) *output.ItemError {
	var e *clierr.Error
	if errors.As(err, &e) {
		return &output.ItemError{Code: string(e.Code), Message: e.Message, Fix: e.Fix, HTTPStatus: e.HTTPStatus}
	}
	return &output.ItemError{Code: string(clierr.Internal), Message: err.Error()}
}

// plural is "1 notification" or "<n> notifications".
func plural(n int) string {
	if n == 1 {
		return "1 notification"
	}
	return fmt.Sprintf("%d notifications", n)
}

// OldChannelRoute says how to read a channel named name, which the old CLI read with `cld
// notifications <name>`: the word is now a subcommand of this group, or close to one. The
// commands are written for goos (shellword); when name cannot be written safely there, the
// routes are named without it.
func OldChannelRoute(goos, name string) string {
	q, ok := shellword.Quote(goos, name)
	if !ok {
		return fmt.Sprintf("If %s is a channel, read it with cld notifications receive and --channel, or the old way with cld admin notifications, "+
			"each with that name (%s).", name, shellword.NotShown)
	}
	return fmt.Sprintf("If %s is a channel, read it with cld notifications receive --channel %s, or the old way with cld admin notifications %s.", q, q, q)
}
