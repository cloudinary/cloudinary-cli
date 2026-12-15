package main

import (
	"os/exec"
	"runtime"
)

// openURL starts the platform's opener for url and does not wait for it. It is the only place
// cld starts a browser; commands reach it through the run context (runctx.Context.OpenURL),
// which tests leave nil. The addresses it is given (the sign-in address, a documentation page,
// a delivery URL) are shown anyway, so passing them as a process argument reveals nothing.
func openURL(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
