package interact

import (
	"fmt"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// ciValue is a CI setting for the combination tests; set false means CI is unset.
type ciValue struct {
	set   bool
	value string
}

func (c ciValue) String() string {
	if !c.set {
		return "unset"
	}
	return fmt.Sprintf("%q", c.value)
}

var ciValues = []ciValue{
	{false, ""},
	{true, ""},
	{true, "true"},
	{true, "1"},
	{true, "false"},
	{true, "0"},
	{true, "TRUE"},
	{true, "yes"},
}

// ciNonInteractive reports whether a CI setting makes the run non-interactive.
func ciNonInteractive(c ciValue) bool {
	return c.set && (c.value == "true" || c.value == "1")
}

func newRC(stdinTerminal, noInput bool, ci ciValue) *runctx.Context {
	env := map[string]string{}
	if ci.set {
		env["CI"] = ci.value
	}
	rc, _, _ := runctx.NewTest("", env)
	rc.StdinIsTerminal = stdinTerminal
	rc.Options.NoInput = noInput
	return rc
}

func TestInteractiveEveryCombination(t *testing.T) {
	for _, stdinTerminal := range []bool{false, true} {
		for _, noInput := range []bool{false, true} {
			for _, ci := range ciValues {
				want := stdinTerminal && !noInput && !ciNonInteractive(ci)
				for _, stdoutTerminal := range []bool{false, true} {
					for _, stderrTerminal := range []bool{false, true} {
						rc := newRC(stdinTerminal, noInput, ci)
						rc.StdoutIsTerminal = stdoutTerminal
						rc.StderrIsTerminal = stderrTerminal
						if got := Interactive(rc); got != want {
							t.Errorf("Interactive(stdin terminal=%v, NoInput=%v, CI=%s, stdout terminal=%v, stderr terminal=%v) = %v, want %v",
								stdinTerminal, noInput, ci, stdoutTerminal, stderrTerminal, got, want)
						}
					}
				}
			}
		}
	}
}

func TestInteractiveOnlyWhenNothingTurnsItOff(t *testing.T) {
	if !Interactive(newRC(true, false, ciValue{})) {
		t.Error("terminal stdin, no --no-input, CI unset: want interactive")
	}
	for _, ci := range []string{"true", "1"} {
		if Interactive(newRC(true, false, ciValue{true, ci})) {
			t.Errorf("CI=%q: want non-interactive", ci)
		}
	}
	for _, ci := range []string{"", "false", "0", "TRUE", "yes"} {
		if !Interactive(newRC(true, false, ciValue{true, ci})) {
			t.Errorf("CI=%q: want interactive", ci)
		}
	}
}

func TestInteractiveNilContext(t *testing.T) {
	if Interactive(nil) {
		t.Error("Interactive(nil) = true, want false")
	}
}

func TestInteractiveZeroContext(t *testing.T) {
	if Interactive(&runctx.Context{}) {
		t.Error("Interactive(zero Context) = true, want false: stdin is not a terminal")
	}
	rc := &runctx.Context{StdinIsTerminal: true}
	if !Interactive(rc) {
		t.Error("Interactive(terminal stdin, nil LookupEnv) = false, want true")
	}
}
