package style

import "strings"

// Facts are what Detect decides a stream's profile from. The caller gathers them; Detect reads
// nothing from the process itself.
type Facts struct {
	// Terminal reports whether the stream is a terminal.
	Terminal bool
	// Getenv reads an environment variable ("" when unset); nil is an empty environment.
	Getenv func(string) string
	// GOOS is the platform, as runtime.GOOS names it.
	GOOS string
	// EnableVT turns on escape-sequence processing for the stream on a Windows console and
	// reports whether it is on; nil cannot. It is called only on Windows, for a terminal in
	// Windows Terminal.
	EnableVT func() bool
}

// Detect returns the profile of one stream. The stream is styled only when all of these hold:
// it is a terminal; NO_COLOR is empty (https://no-color.org); TERM is not "dumb"; CI is
// neither "true" nor "1"; and on Windows, WT_SESSION is set (Windows Terminal) and escape
// sequences could be turned on for the stream. The mode is then 24-bit colour when COLORTERM
// is "truecolor" or "24bit", else the 256-colour palette.
//
// Unicode is decided apart from colour: a terminal draws Unicode when its locale's character
// set is UTF-8 (the first of LC_ALL, LC_CTYPE and LANG that is set), or on Windows when it is
// Windows Terminal (with escape sequences on, when the stream is styled). Off a terminal, or
// on any other Windows console, the profile is Plain. The checks that need no system call
// come first: EnableVT is called only for a Windows Terminal stream that would be styled, so
// a run that styles nothing never changes the console's mode.
func Detect(f Facts) Profile {
	if !f.Terminal {
		return Plain
	}
	getenv := f.Getenv
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	windows := f.GOOS == "windows"
	if windows && getenv("WT_SESSION") == "" {
		return Plain // only Windows Terminal is trusted with Unicode and colour
	}
	var p Profile
	if windows {
		p.Unicode = true
	} else {
		p.Unicode = utf8Locale(getenv)
	}
	if !colourAllowed(getenv) {
		return p
	}
	if windows && (f.EnableVT == nil || !f.EnableVT()) {
		return Plain // escape sequences could not be turned on
	}
	switch strings.ToLower(getenv("COLORTERM")) {
	case "truecolor", "24bit":
		p.Mode = TrueColor
	default:
		p.Mode = Color256
	}
	return p
}

// colourAllowed reports whether the environment allows colour: NO_COLOR is empty, TERM is
// not "dumb", and CI is neither "true" nor "1" (as interact.Interactive reads it).
func colourAllowed(getenv func(string) string) bool {
	if getenv("NO_COLOR") != "" || getenv("TERM") == "dumb" {
		return false
	}
	switch getenv("CI") {
	case "true", "1":
		return false
	}
	return true
}

// utf8Locale reports whether the locale's character set is UTF-8: the first of LC_ALL,
// LC_CTYPE and LANG that is set names UTF-8 (or utf8), in any case.
func utf8Locale(getenv func(string) string) bool {
	for _, name := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		if v := getenv(name); v != "" {
			v = strings.ToLower(v)
			return strings.Contains(v, "utf-8") || strings.Contains(v, "utf8")
		}
	}
	return false
}
