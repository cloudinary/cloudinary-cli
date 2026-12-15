//go:build !windows

package main

import "os"

// enableVirtualTerminal reports whether f takes escape sequences: on Unix terminals they need
// no switching on.
func enableVirtualTerminal(*os.File) bool { return true }
