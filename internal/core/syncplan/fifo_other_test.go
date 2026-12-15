//go:build !unix

package syncplan

import "errors"

func mkfifo(string) error { return errors.New("no FIFOs on this system") }
