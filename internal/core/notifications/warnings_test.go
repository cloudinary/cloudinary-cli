package notifications

import "testing"

// TestWarnings: the summary warnings of the contract, word for word.
func TestWarnings(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		NoSecretWarning():                     "Notifications were not verified: this configuration has no API secret.",
		OtherKeyWarning("987654321098765"):    "Notifications were signed with another API key (ending 8765), so they were not verified.",
		OtherKeyWarning("12"):                 "Notifications were signed with another API key (ending 12), so they were not verified.",
		UnackedWarning(2, Expired, "cld-x"):   "2 notification(s) could not be acknowledged (expired); they stay readable for up to 24 hours under batch cld-x.",
		NotNeededWarning("cld-x"):             "Nothing ran in the background, so nothing was read; one upload notification stays under batch cld-x until it expires.",
		UnrecognisedWarning(1, "cld-x"):       "1 notification(s) under batch cld-x were not recognised and were left unacknowledged.",
		ResumeCommand("cld-Zk3v0pQ7mX1cR8tY"): "cld notifications receive --batch-id cld-Zk3v0pQ7mX1cR8tY --ack",
	}
	for got, want := range cases {
		if got != want {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	}
}

// TestVerificationWarning: one warning for a message used unverified because another key signed
// it or no secret is held; none for the other states. The waiter and receive share it.
func TestVerificationWarning(t *testing.T) {
	t.Parallel()
	cases := map[Verification]string{
		OtherKey:   OtherKeyWarning("987654321098765"),
		NoSecret:   NoSecretWarning(),
		Verified:   "",
		Failed:     "",
		NotChecked: "",
	}
	for v, want := range cases {
		if got := VerificationWarning(Message{Verification: v, SigningKey: "987654321098765"}); got != want {
			t.Errorf("%s: %q, want %q", v, got, want)
		}
	}
}
