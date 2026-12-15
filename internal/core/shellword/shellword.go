// Package shellword writes the values cld puts into the commands it prints (in tips, fixes,
// next actions and the API echo) so that a person or an agent can paste the command into a
// shell and the value reaches cld as one argument, and nothing in it runs.
//
// On Linux and macOS (every system but Windows) the shell is POSIX: a value made only of
// letters, digits and -_./:,=+@% is written as it is; any other value in single quotes, with
// each single quote in it closed, escaped and reopened. That is always possible, and is what
// cld wrote before this package.
//
// On Windows no one quoting is right in every shell a command may be pasted into: Git Bash
// (POSIX), PowerShell and cmd. So:
//
//   - A value made only of ASCII letters, digits and -_./: is written as it is: no shell gives
//     any of those a meaning. (,=+@% are not among them: PowerShell reads a bare , as an array
//     and a leading @ as splatting, and cmd expands %.) The exception is a value that starts
//     with - and has a . or :, which goes in quotes: PowerShell splits a bare -a.b into -a and
//     .b when it calls a program. cld's own flags have neither, and stay bare.
//   - Otherwise it is written in single quotes when it has none of the characters below. In
//     Git Bash and PowerShell everything inside single quotes is literal but the quote itself;
//     PowerShell also ends a single-quoted string at its curly single quotes, which are
//     refused. cmd has no single quotes: it passes them on as part of the one argument, so cld
//     gets the value with a quote at each end (it names something that is not there, or is
//     refused, and nothing in it runs). That holds only because cmd then has nothing to act on:
//     & | < > ^ run or redirect, % and ! (delayed expansion) expand, " starts its own quoting,
//     and whitespace splits the argument. Each is refused. Whitespace is refused outright rather
//     than only before a word that starts with - or /: split in cmd, a value's middle words
//     reach cld clean, as arguments of their own, and a command that takes several (file
//     names, public IDs) would act on them. $ is allowed: literal inside single quotes in Git
//     Bash and PowerShell, and nothing to cmd. The backtick is refused although single quotes
//     make it literal in both shells that read them, so a value is never one dropped quote away
//     from running in Git Bash or PowerShell. A control or format character (Cc, Cf, such as
//     U+202E) or a line break would end, split or hide part of the command. A final \ would, in
//     Windows PowerShell 5.1, escape the double quote it adds around an argument. The empty
//     value is refused: Windows PowerShell 5.1 drops an empty argument.
//   - Otherwise the value cannot be written safely: Quote reports false and the caller prints no
//     command with that value (it describes the step in prose instead, and leaves out a next
//     action that would carry it).
//
// A value that starts with - is still read by cld as a flag, in any shell and quoted or not.
// The callers that put a positional value that may start with - into a command put -- before
// it (assets.ElsewhereError); the others take values that are flag values (--public-id x reads
// -x as the value) or IDs the service never starts with -.
package shellword

import (
	"strings"
	"unicode"
)

// Quote returns s written as one word of a command cld prints on goos (as runtime.GOOS names
// it), and true; or "" and false when, on Windows, s cannot be written so that every shell there
// reads it as exactly s and runs nothing (see the package comment).
func Quote(goos, s string) (string, bool) {
	if goos != "windows" {
		return posix(s), true
	}
	return windows(s, false)
}

// QuoteAlways is Quote, but a value that Quote writes as it is goes in single quotes all the
// same (on Windows, one that only quotes can show as one value of a list, say).
func QuoteAlways(goos, s string) (string, bool) {
	if goos != "windows" {
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'", true
	}
	return windows(s, true)
}

// Line joins words into one command line, each written by Quote, and true; or "" and false when
// any word cannot be written on goos.
func Line(goos string, words ...string) (string, bool) {
	q := make([]string, len(words))
	for i, w := range words {
		var ok bool
		if q[i], ok = Quote(goos, w); !ok {
			return "", false
		}
	}
	return strings.Join(q, " "), true
}

// NotShown is the note a caller adds, in its own words' place, where a command was not printed
// because a value in it cannot be written safely.
const NotShown = "no command is shown because the value has characters a shell on Windows could run"

// posix is s as one POSIX shell word.
func posix(s string) string {
	if s == "" {
		return "''"
	}
	for _, r := range s {
		if !posixPlain(r) {
			return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
		}
	}
	return s
}

func posixPlain(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:,=+@%", r)
}

// windowsPlain reports whether r needs no quoting in Git Bash, PowerShell or cmd.
func windowsPlain(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:", r)
}

// windowsRefused reports whether r cannot be in a value written for Windows at all.
func windowsRefused(r rune) bool {
	switch {
	case strings.ContainsRune("'\"`&|<>^%!", r), strings.ContainsRune("\u2018\u2019\u201a\u201b", r):
		return true
	case unicode.IsControl(r), unicode.IsSpace(r), unicode.In(r, unicode.Cf, unicode.Zs, unicode.Zl, unicode.Zp),
		r == unicode.ReplacementChar:
		return true
	}
	return false
}

func windows(s string, always bool) (string, bool) {
	if s == "" || strings.HasSuffix(s, `\`) {
		return "", false
	}
	// PowerShell splits a bare word that starts with - at a . (and may at a :) when it calls a
	// program: such a value goes in quotes. cld's own flags (--type) have neither, and stay bare.
	plain := !always && (!strings.HasPrefix(s, "-") || !strings.ContainsAny(s, ".:"))
	for _, r := range s {
		if windowsRefused(r) {
			return "", false
		}
		plain = plain && windowsPlain(r)
	}
	if plain {
		return s, true
	}
	return "'" + s + "'", true
}
