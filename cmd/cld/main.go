// Command cld is the Cloudinary command-line interface.
//
// main is the only place that reads the process: it builds the run context from the real
// streams, terminal state and environment, and hands it to the runner.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/term"

	"github.com/cloudinary/cloudinary-cli/v2/internal/cli"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// cancelSignals cancel the run: Ctrl-C (os.Interrupt), and SIGTERM, which agent harnesses
// and process managers send on a timeout. Either ends the run as CANCELLED, exit 130, with
// the summary line under --json. On Windows, SIGTERM is never delivered; listing it is
// harmless.
var cancelSignals = []os.Signal{os.Interrupt, syscall.SIGTERM}

func main() {
	// Without this Go kills the process on a write to a closed stdout; ignored, the write
	// returns EPIPE and the runner ends quietly with exit 0.
	signal.Ignore(syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), cancelSignals...)
	// After the first Ctrl-C (or SIGTERM) cancels the run, restore default handling so a
	// second one kills the process even if the command is slow to notice the cancellation.
	go func() { <-ctx.Done(); stop() }()
	rc := &runctx.Context{
		Stdin:            os.Stdin,
		Stdout:           os.Stdout,
		Stderr:           os.Stderr,
		StdinIsTerminal:  term.IsTerminal(int(os.Stdin.Fd())),
		StdoutIsTerminal: term.IsTerminal(int(os.Stdout.Fd())),
		StderrIsTerminal: term.IsTerminal(int(os.Stderr.Fd())),
		LookupEnv:        os.LookupEnv,
		// Called only by a prompt for a secret, in a run that may prompt (stdin a terminal).
		ReadHidden: readHidden,
		// Called only by an interactive picker, in a run that may prompt.
		RawInput: rawInput,
		// Called only in an interactive run: by cld login (without --no-browser), by cld search
		// -d and cld search_folders -d, and by cld url --open. The only browser opener in cld.
		OpenURL:    openURL,
		StderrSize: stderrSize,
		// TerminalWidth is called only when stdout is a terminal (the welcome screen, a table
		// fitted to it), StderrWidth only when a live progress line is drawn on stderr; the
		// virtual-terminal probes only on Windows, for a stream that is a terminal in Windows
		// Terminal (package style).
		TerminalWidth:               stdoutWidth,
		StderrWidth:                 stderrWidth,
		EnableVirtualTerminal:       func() bool { return enableVirtualTerminal(os.Stdout) },
		EnableStderrVirtualTerminal: func() bool { return enableVirtualTerminal(os.Stderr) },
		// Neither does any work until a command resolves or changes a configuration saved in
		// the keychain: System only builds a value, and nothing calls SystemAvailable at start.
		Keychain:          keychain.System(),
		KeychainAvailable: keychain.SystemAvailable,
	}
	code := cli.Execute(ctx, rc, os.Args[1:])
	stop()
	os.Exit(code)
}

// rawInput puts stdin's terminal in raw mode and returns the function that restores it.
func rawInput() (func(), error) {
	fd := int(os.Stdin.Fd())
	old, err := term.MakeRaw(fd)
	if err != nil {
		return nil, err
	}
	return func() { _ = term.Restore(fd, old) }, nil
}

// stderrSize returns the width and height of the terminal stderr is.
func stderrSize() (int, int, bool) {
	w, h, err := term.GetSize(int(os.Stderr.Fd()))
	if err != nil || w <= 0 || h <= 0 {
		return 0, 0, false
	}
	return w, h, true
}

// readHidden reads one line from the terminal stdin is with echo off (term.ReadPassword), so a
// pasted secret is not shown. It is called only when stdin is a terminal.
func readHidden() (string, error) {
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	return string(b), err
}
