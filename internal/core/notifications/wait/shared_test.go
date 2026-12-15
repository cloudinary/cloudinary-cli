package wait

import (
	"regexp"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
)

// The time limit is one rule for every command that offers --wait: --timeout when given, else
// 120 seconds.
func TestLimit(t *testing.T) {
	if got := Limit(0, false); got != DefaultLimit {
		t.Errorf("no --timeout: %v", got)
	}
	if got := Limit(5*time.Second, true); got != 5*time.Second {
		t.Errorf("--timeout 5: %v", got)
	}
}

// With --timeout the deadline counts from the start of the command; without it, from
// the first response; from the start when there was no response.
func TestDeadline(t *testing.T) {
	start := time.Unix(1000, 0)
	first := start.Add(30 * time.Second)
	if got := Deadline(start, first, 5*time.Second, true); !got.Equal(start.Add(5 * time.Second)) {
		t.Errorf("--timeout 5: %v", got.Sub(start))
	}
	if got := Deadline(start, first, 0, false); !got.Equal(first.Add(DefaultLimit)) {
		t.Errorf("default: %v", got.Sub(start))
	}
	if got := Deadline(start, time.Time{}, 0, false); !got.Equal(start.Add(DefaultLimit)) {
		t.Errorf("no response: %v", got.Sub(start))
	}
}

// The notice has the contract's words, the time left rounded up, and the fields for --json.
func TestNotice(t *testing.T) {
	text, fields := Notice(KindEager.Noun(), "shoe.jpg", "cld-x", KindEager, 119200*time.Millisecond,
		output.Field{Name: "file", Value: "shoe.jpg"})
	want := "Waiting for the eager transformations of shoe.jpg (batch cld-x, up to 120 s). To read it yourself: cld notifications receive --batch-id cld-x"
	if text != want {
		t.Errorf("text %q\nwant %q", text, want)
	}
	rec := output.NewRecord("", fields...)
	for name, v := range map[string]any{"file": "shoe.jpg", "kind": "eager", "batch_id": "cld-x", "timeout_seconds": 120,
		"command": "cld notifications receive --batch-id cld-x"} {
		if got, ok := rec.Get(name); !ok || got != v {
			t.Errorf("%s = %v, want %v", name, got, v)
		}
	}
	if _, fields := Notice("x", "y", "b", KindArchive, -time.Second); fields[len(fields)-2].Value != 0 {
		t.Errorf("time left below 0: %v", fields)
	}
}

// The resume action is the resume command, to run.
func TestResumeAction(t *testing.T) {
	a := ResumeAction("my-batch.1", "d")
	if a.Command != "cld notifications receive --batch-id my-batch.1 --ack" || a.Kind != output.ActionRun || a.Description != "d" {
		t.Errorf("%+v", a)
	}
}

// Every kind has a noun, and its verb agrees with it.
func TestKindNoun(t *testing.T) {
	plural := regexp.MustCompile(`s$`)
	for _, k := range []Kind{KindEager, KindUploadAsync, KindArchive, KindExplode, KindNone} {
		n, v := k.Noun(), k.Verb()
		if n == "" || (plural.MatchString(n) != (v == "were")) {
			t.Errorf("%s: %q %q", k, n, v)
		}
	}
}
