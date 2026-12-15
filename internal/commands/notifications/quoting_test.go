package notifications

import (
	"testing"

	core "github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
)

// The commands that name a channel are written for the platform's shells (shellword): on
// Linux as before (a name that is not a plain word in single quotes); on Windows quoted when
// every shell there can take it, and otherwise described in words with no name in a command.
func TestChannelCommandsQuoting(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ goos, name, resume string }{
		{"linux", "orders", "cld notifications receive --channel orders --ack"},
		{"linux", "my channel", "cld notifications receive --channel 'my channel' --ack"},
		{"linux", "a,b", "cld notifications receive --channel 'a,b' --ack"},
		{"windows", "orders", "cld notifications receive --channel orders --ack"},
		{"windows", "a,b", "cld notifications receive --channel 'a,b' --ack"},
		{"windows", "my channel", "cld notifications receive with --ack and --channel set to the channel's name (" + shellword.NotShown + ")"},
		{"windows", "a&calc", "cld notifications receive with --ack and --channel set to the channel's name (" + shellword.NotShown + ")"},
	} {
		if got := resumeCommand(c.goos, core.Address{Channel: c.name}); got != c.resume {
			t.Errorf("%s %q: resume %q, want %q", c.goos, c.name, got, c.resume)
		}
	}
	for _, c := range []struct{ goos, name, want string }{
		{"linux", "my channel", "If 'my channel' is a channel, read it with cld notifications receive --channel 'my channel', or the old way with cld admin notifications 'my channel'."},
		{"windows", "ack", "If ack is a channel, read it with cld notifications receive --channel ack, or the old way with cld admin notifications ack."},
		{"windows", "my channel", "If my channel is a channel, read it with cld notifications receive and --channel, or the old way with cld admin notifications, " +
			"each with that name (" + shellword.NotShown + ")."},
	} {
		if got := OldChannelRoute(c.goos, c.name); got != c.want {
			t.Errorf("%s %q: route %q, want %q", c.goos, c.name, got, c.want)
		}
	}
}
