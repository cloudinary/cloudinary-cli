package notifications

import "fmt"

// The summary warnings and the resume command of the contract (Summary line; Errors).

// NoSecretWarning: messages were used unverified because no API secret is held.
func NoSecretWarning() string {
	return "Notifications were not verified: this configuration has no API secret."
}

// OtherKeyWarning: messages were signed with key, which is not the key held. Only the key's
// last four characters are shown.
func OtherKeyWarning(key string) string {
	if len(key) > 4 {
		key = key[len(key)-4:]
	}
	return fmt.Sprintf("Notifications were signed with another API key (ending %s), so they were not verified.", key)
}

// VerificationWarning is the warning for a message used unverified: signed with another key,
// or no secret held; "" for any other state. Callers show each warning once per run.
func VerificationWarning(m Message) string {
	switch m.Verification {
	case OtherKey:
		return OtherKeyWarning(m.SigningKey)
	case NoSecret:
		return NoSecretWarning()
	}
	return ""
}

// UnackedWarning: n messages could not be acknowledged.
func UnackedWarning(n int, status AckStatus, batchID string) string {
	return fmt.Sprintf("%d notification(s) could not be acknowledged (%s); they stay readable for up to 24 hours under batch %s.", n, status, batchID)
}

// ExpiredWarning: n messages could not be acknowledged because their handles had lapsed (the
// service keeps a handle current for at most 600 seconds, so a wait that outlasts that can
// find the handles of a file that finished early lapsed). The run is not failed for it.
func ExpiredWarning(n int, batchID string) string {
	return fmt.Sprintf("%d notification(s) could not be acknowledged (expired: their handles lapsed during the wait); "+
		"what they held is in the result. They stay under batch %s, which nothing else reads, and lapse after 24 hours.", n, batchID)
}

// NotNeededWarning: nothing ran in the background, and the upload notification was left.
func NotNeededWarning(batchID string) string {
	return fmt.Sprintf("Nothing ran in the background, so nothing was read; one upload notification stays under batch %s until it expires.", batchID)
}

// UnrecognisedWarning: n messages under the batch were not expected and were left.
func UnrecognisedWarning(n int, batchID string) string {
	return fmt.Sprintf("%d notification(s) under batch %s were not recognised and were left unacknowledged.", n, batchID)
}

// ResumeCommand is the command that reads and acknowledges what is left under batchID.
func ResumeCommand(batchID string) string {
	return "cld notifications receive --batch-id " + batchID + " --ack"
}

// FollowMargin is how many seconds the follow form of the resume command reads beyond the time
// the messages already read stay hidden.
const FollowMargin = 10

// ResumeFollowCommand is the resume command for messages already read and not acknowledged,
// which stay hidden up to hidden seconds: it reads, with --follow, until they have reappeared,
// plus FollowMargin, so run at once it still returns them. When count is above 0 (how many
// distinct messages are still to be read is known) it carries --count count, so it stops once
// they have all arrived; 0 leaves --count out.
func ResumeFollowCommand(batchID string, hidden, count int) string {
	c := ""
	if count > 0 {
		c = fmt.Sprintf(" --count %d", count)
	}
	return fmt.Sprintf("%s --follow%s --timeout %d", ResumeCommand(batchID), c, hidden+FollowMargin)
}
