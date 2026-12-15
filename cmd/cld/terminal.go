package main

import (
	"os"

	"golang.org/x/term"
)

// stdoutWidth returns the width in columns of the terminal stdout is, and whether it could be
// read (a terminal that reports no size, such as a fresh pseudo-terminal, reports 0 columns,
// which counts as unread).
func stdoutWidth() (int, bool) { return width(os.Stdout) }

// stderrWidth does the same for stderr.
func stderrWidth() (int, bool) { return width(os.Stderr) }

// width returns the width in columns of the terminal f is, and whether it could be read.
func width(f *os.File) (int, bool) {
	w, _, err := term.GetSize(int(f.Fd()))
	if err != nil || w <= 0 {
		return 0, false
	}
	return w, true
}
