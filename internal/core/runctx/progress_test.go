package runctx

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
)

func TestProgress(t *testing.T) {
	fields := []output.Field{
		{Name: "file", Value: "a b.jpg"},
		{Name: "part", Value: 2},
		{Name: "done", Value: false},
		{Name: "tags", Value: []string{"<x>"}},
		{Name: "note", Value: "line\nbreak"},
		{Name: "none", Value: nil},
	}
	cases := []struct {
		name string
		opts Options
		want string
	}{
		{"plain", Options{}, "upload.part: file=a b.jpg part=2 done=false tags=[\"<x>\"] note=line\\nbreak none=\n"},
		{"json", Options{JSON: true},
			`{"event":"upload.part","file":"a b.jpg","part":2,"done":false,"tags":["<x>"],"note":"line\nbreak","none":null}` + "\n"},
		{"jq", Options{JQ: ".", JQSet: true},
			`{"event":"upload.part","file":"a b.jpg","part":2,"done":false,"tags":["<x>"],"note":"line\nbreak","none":null}` + "\n"},
		{"quiet", Options{Quiet: true}, ""},
		{"quiet json", Options{Quiet: true, JSON: true}, ""},
	}
	for _, c := range cases {
		rc, stdout, stderr := NewTest("", nil)
		rc.Options = c.opts
		rc.Progress("upload.part", fields...)
		if stderr.String() != c.want || stdout.Len() != 0 {
			t.Errorf("%s: stderr %q stdout %q, want stderr %q", c.name, stderr, stdout, c.want)
		}
	}

	rc, _, stderr := NewTest("", nil)
	rc.Progress("waiting")
	if stderr.String() != "waiting\n" {
		t.Errorf("no fields: %q", stderr)
	}
	rc.Options.JSON = true
	stderr.Reset()
	rc.Progress("waiting")
	if stderr.String() != `{"event":"waiting"}`+"\n" {
		t.Errorf("no fields, json: %q", stderr)
	}
	// A value JSON cannot encode is written as text, and the event is not lost.
	stderr.Reset()
	rc.Progress("odd", output.Field{Name: "ch", Value: make(chan int)}, output.Field{Name: "n", Value: 1})
	var obj map[string]any
	if err := json.Unmarshal(stderr.Bytes(), &obj); err != nil || obj["event"] != "odd" || obj["n"] != float64(1) {
		t.Errorf("unencodable value: %q, %v", stderr, err)
	}
}

// countingWriter counts the writes it gets.
type countingWriter struct {
	bytes.Buffer
	writes int
}

func (w *countingWriter) Write(p []byte) (int, error) {
	w.writes++
	return w.Buffer.Write(p)
}

func TestProgressWritesWholeLines(t *testing.T) {
	w := &countingWriter{}
	rc := &Context{Stderr: w}
	rc.Progress("a", output.Field{Name: "k", Value: "v"})
	rc.Progress("b")
	if w.writes != 2 || strings.Count(w.String(), "\n") != 2 {
		t.Errorf("%d writes of %q, want one whole line per event", w.writes, w.String())
	}
}

func TestProgressNilSafe(t *testing.T) {
	var nilCtx *Context
	nilCtx.Progress("x")
	(&Context{}).Progress("x", output.Field{Name: "k", Value: 1})
}

// TestProgressLive: a plain event is offered to LiveProgress with its plain line; when it takes
// the event nothing else is written, when it declines the plain line is. With --json, --jq or
// --quiet it is never offered.
func TestProgressLive(t *testing.T) {
	for _, take := range []bool{true, false} {
		for _, opts := range []Options{{}, {JSON: true}, {JQ: ".", JQSet: true}, {Quiet: true}} {
			rc, _, stderr := NewTest("", nil)
			rc.Options = opts
			var offered []string
			rc.LiveProgress = func(event string, fields []output.Field, plain string) bool {
				offered = append(offered, event+"|"+plain)
				return take
			}
			rc.Progress("sync.item", output.Field{Name: "done", Value: 1}, output.Field{Name: "total", Value: 2})
			plainMode := !opts.JSON && !opts.JQSet && !opts.Quiet
			wantOffered := 0
			if plainMode {
				wantOffered = 1
				if offered[0] != "sync.item|sync.item: done=1 total=2" {
					t.Errorf("%+v: offered %q", opts, offered)
				}
			}
			if len(offered) != wantOffered {
				t.Errorf("%+v: offered %d times", opts, len(offered))
			}
			if plainMode && take && stderr.Len() != 0 {
				t.Errorf("%+v: taken, but written %q", opts, stderr)
			}
			if plainMode && !take && stderr.String() != "sync.item: done=1 total=2\n" {
				t.Errorf("%+v: declined, but written %q", opts, stderr)
			}
		}
	}
}

// TestProgressControls: control characters in a value (a file name holding an escape sequence,
// a bell, a C1 control, a newline) are written out as text on the plain line; JSON events
// carry the exact value, escaped as JSON does.
func TestProgressControls(t *testing.T) {
	rc, _, stderr := NewTest("", nil)
	rc.Progress("upload.part", output.Field{Name: "file", Value: "a\x1b[2J\x1b]0;t\x07\u009bb\nc"})
	if want := `upload.part: file=a\x1b[2J\x1b]0;t\x07\u009bb\nc` + "\n"; stderr.String() != want {
		t.Errorf("plain: %q, want %q", stderr, want)
	}
	rc.Options.JSON = true
	stderr.Reset()
	rc.Progress("upload.part", output.Field{Name: "file", Value: "a\x1bb"})
	if want := `{"event":"upload.part","file":"a\u001bb"}` + "\n"; stderr.String() != want {
		t.Errorf("json: %q, want %q", stderr, want)
	}
}
