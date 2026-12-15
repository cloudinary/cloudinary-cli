package wait

import (
	"fmt"
	"math"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
)

// What the commands that offer --wait (cld upload, cld api) share, so they say and do the same
// thing: the time limit, the notice before the first read, and the resume command as a next
// action.

// Limit is the time limit of --wait: --timeout when given (timeoutSet), else DefaultLimit.
func Limit(timeout time.Duration, timeoutSet bool) time.Duration {
	if timeoutSet && timeout > 0 {
		return timeout
	}
	return DefaultLimit
}

// Deadline is when a wait gives up. With --timeout it bounds the whole command, so it counts from
// start, when the command began. Without it the default limit counts from
// firstResponse, when the first response arrived (contract, --wait on cld upload); from start
// when there was no response.
func Deadline(start, firstResponse time.Time, timeout time.Duration, timeoutSet bool) time.Time {
	limit := Limit(timeout, timeoutSet)
	if timeoutSet || firstResponse.IsZero() {
		return start.Add(limit)
	}
	return firstResponse.Add(limit)
}

// Notice is the notice shown on stderr before the first read of a wait, also with --quiet
// (contract: "Waiting for <kind> of <file> (batch <id>, up to <n> s). To read it yourself: cld
// notifications receive --batch-id <id>"): its text, and its fields for --json. what names the
// work ("the eager transformations"), of what it belongs to (a file, an operation); left is the
// time left, shown in whole seconds rounded up. extra fields go first.
func Notice(what, of, batchID string, kind Kind, left time.Duration, extra ...output.Field) (string, []output.Field) {
	secs := max(0, int(math.Ceil(left.Seconds())))
	read := "cld notifications receive --batch-id " + batchID
	text := fmt.Sprintf("Waiting for %s of %s (batch %s, up to %d s). To read it yourself: %s", what, of, batchID, secs, read)
	fields := append(append([]output.Field(nil), extra...),
		output.Field{Name: "kind", Value: string(kind)},
		output.Field{Name: "batch_id", Value: batchID},
		output.Field{Name: "timeout_seconds", Value: secs},
		output.Field{Name: "command", Value: read})
	return text, fields
}

// ResumeAction is the next action after a wait on batchID ran out or was interrupted: the resume
// command, which reads and acknowledges what is left (contract, Summary line).
func ResumeAction(batchID, description string) output.NextAction {
	return output.NextAction{Command: notifications.ResumeCommand(batchID), Kind: output.ActionRun, Description: description}
}

// ResumeFollowAction is the next action after a wait on batchID stopped with messages read and
// not acknowledged, hidden up to hidden seconds: the follow form of the resume command
// (notifications.ResumeFollowCommand), which returns them when run at once, and stops once
// count messages have arrived (0: not known, read until its --timeout).
func ResumeFollowAction(batchID string, hidden, count int, description string) output.NextAction {
	return output.NextAction{Command: notifications.ResumeFollowCommand(batchID, hidden, count), Kind: output.ActionRun, Description: description}
}

// Noun names the work of a kind in a sentence: "the eager transformations", "the upload".
func (k Kind) Noun() string {
	switch k {
	case KindEager:
		return "the eager transformations"
	case KindUploadAsync:
		return "the upload"
	case KindArchive:
		return "the archive"
	case KindExplode:
		return "the derived pages"
	}
	return "the " + string(k) + " work"
}

// Verb is the verb that agrees with Noun: "were" or "was".
func (k Kind) Verb() string {
	if k == KindEager || k == KindExplode {
		return "were"
	}
	return "was"
}
