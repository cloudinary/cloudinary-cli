//go:build !windows

package config

import (
	"os"
	"time"
)

// renameBusyFor and openBusyFor are 0 off Windows: a rename replaces a file whatever has it
// open, and opening a file never collides with a rename, so no error is waited out.
func renameBusyFor(error) time.Duration { return 0 }

func openBusyFor(error) time.Duration { return 0 }

// openRead opens path for reading.
func openRead(path string) (*os.File, error) { return os.Open(path) }
