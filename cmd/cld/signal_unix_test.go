//go:build unix

package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"
)

// TestSIGTERMCancels checks SIGTERM cancels the run context the way main builds it, as
// Ctrl-C does. A second, plain handler for SIGTERM keeps the test process alive whatever
// cancelSignals holds, so a missing SIGTERM fails the test instead of killing it.
func TestSIGTERMCancels(t *testing.T) {
	keepAlive := make(chan os.Signal, 1)
	signal.Notify(keepAlive, syscall.SIGTERM)
	defer signal.Stop(keepAlive)

	ctx, stop := signal.NotifyContext(context.Background(), cancelSignals...)
	defer stop()
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("SIGTERM did not cancel the run context")
	}
}
