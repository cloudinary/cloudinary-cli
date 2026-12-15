package cli

import (
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/welcome"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
	buildinfo "github.com/cloudinary/cloudinary-cli/v2/internal/version"
)

// Bare `cld` shows the welcome screen instead of root help, by design: a narrow
// exception to stdout never depending on who runs the command. It holds only for `cld` with no
// argument at all, with stdin and stdout both terminals, CI neither "true" nor "1" and TERM not
// "dumb", on a terminal at least welcome.MinWidth columns wide. Every other run of bare `cld`
// (piped, redirected, an agent, CI, a narrow terminal) and every run with any argument or flag
// prints root help exactly as before.

// welcomeProbe is what decides whether bare `cld` shows the welcome screen, and how it is
// drawn: the run's terminal state and environment, and the platform.
type welcomeProbe struct {
	stdinTTY, stdoutTTY bool
	getenv              func(string) string
	// width returns stdout's terminal width and whether it could be read; nil cannot.
	width func() (int, bool)
	// goos is the platform, as runtime.GOOS names it.
	goos string
	// enableVT turns on escape sequences on a Windows console; nil cannot.
	enableVT func() bool
}

// probeOf is the welcome probe of the run rc.
func probeOf(rc *runctx.Context) welcomeProbe {
	return welcomeProbe{
		stdinTTY: rc.StdinIsTerminal, stdoutTTY: rc.StdoutIsTerminal, getenv: rc.Getenv,
		width: rc.TerminalWidth, goos: rc.GOOSName(), enableVT: rc.EnableVirtualTerminal,
	}
}

// defaultWidth is the width assumed when the terminal's cannot be read.
const defaultWidth = 80

// welcomeLayout reports whether bare `cld` shows the welcome screen for p, and if so the
// width, colour mode and character set to draw it with (Version and Cloud are left empty).
// The cheap checks come first, so a run off a terminal does nothing more.
func welcomeLayout(p welcomeProbe) (welcome.Input, bool) {
	if !p.stdoutTTY || !p.stdinTTY {
		return welcome.Input{}, false
	}
	switch p.getenv("CI") {
	case "true", "1": // as interact.Interactive reads it
		return welcome.Input{}, false
	}
	if p.getenv("TERM") == "dumb" {
		return welcome.Input{}, false
	}
	width := terminalWidth(p)
	if width < welcome.MinWidth {
		return welcome.Input{}, false
	}
	// Colour and character set are stdout's style profile: NO_COLOR, COLORTERM, the locale,
	// and on Windows, Windows Terminal with escape sequences on (style.Detect).
	prof := style.Detect(style.Facts{Terminal: true, Getenv: p.getenv, GOOS: p.goos, EnableVT: p.enableVT})
	return welcome.Input{Width: width, Color: prof.Mode, Unicode: prof.Unicode}, true
}

// terminalWidth is stdout's terminal width; when it cannot be read, a positive COLUMNS, else
// defaultWidth.
func terminalWidth(p welcomeProbe) int {
	if p.width != nil {
		if w, ok := p.width(); ok && w > 0 {
			return w
		}
	}
	if n, err := strconv.Atoi(strings.TrimSpace(p.getenv("COLUMNS"))); err == nil && n > 0 {
		return n
	}
	return defaultWidth
}

// welcomeScreen returns the welcome screen for the run rc, and whether bare `cld` shows it.
func welcomeScreen(rc *runctx.Context) (string, bool) {
	in, ok := welcomeLayout(probeOf(rc))
	if !ok {
		return "", false
	}
	in.Version = buildinfo.Version
	creds, ok := welcomeCreds(rc)
	if ok {
		in.Cloud = creds.CloudName
		in.Unclaimed = welcomeUnclaimed(rc, creds)
		in.Usage = welcomeUsage(rc, creds)
	}
	// Rendered once, after the lookup.
	return welcome.Render(in), true
}

// welcomeCreds are the credentials the run would use, and whether any resolve. It resolves
// them without the keychain (CredentialsWithoutSecret), so it makes no network call, reads no
// secret and takes no lock; any error, such as a broken cld-profiles.json or an old-CLI OAuth
// entry, is none.
func welcomeCreds(rc *runctx.Context) (config.Credentials, bool) {
	creds, err := rc.CredentialsWithoutSecret()
	if err != nil || creds.CloudName == "" {
		return config.Credentials{}, false
	}
	return creds, true
}

// welcomeUsage is the plan and usage of the cloud in use for the welcome screen, or nil:
// welcome.LookupUsage with the usage cache, within welcome.UsageBudget. CLD_NO_USAGE (any
// non-empty value) skips it before the cache is read. Nothing reaches a stream.
func welcomeUsage(rc *runctx.Context, creds config.Credentials) *welcome.Usage {
	if rc.Getenv("CLD_NO_USAGE") != "" {
		return nil
	}
	return welcome.LookupUsage(rc, creds, welcomeUsageCache(rc), welcome.UsageBudget)
}

// welcomeUsageCache is the usage cache: cld/welcome/usage.json under the run's user cache
// directory (runctx.Context.CacheDir, as cld upload and cld sync use); "" when there is none.
func welcomeUsageCache(rc *runctx.Context) string {
	dir := rc.CacheDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "cld", "welcome", "usage.json")
}

// welcomeUnclaimed is the header's note for a claimable cloud cld last saw unclaimed, from the
// record alone: no keychain call and no request.
func welcomeUnclaimed(rc *runctx.Context, creds config.Credentials) string {
	if !creds.Unclaimed() {
		return ""
	}
	now := time.Now()
	if rc.Now != nil {
		now = rc.Now()
	}
	t, known := creds.Expiry()
	return welcome.UnclaimedNote(assets.TimeLeft(t.Sub(now)), creds.Expired(now), known)
}
