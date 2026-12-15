package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// afterProbe records what the streams held when Result.AfterData ran.
type afterProbe struct {
	calls          int
	stdout, stderr string
	out, errOut    *bytes.Buffer
}

func (p *afterProbe) hook(warnings ...string) func() []string {
	return func() []string {
		p.calls++
		p.stdout, p.stderr = p.out.String(), p.errOut.String()
		return warnings
	}
}

// afterCmd is a test command returning res with AfterData set by set (which may use the run's
// context), and err.
func afterCmd(res output.Result, err error, set func(rc *runctx.Context, res *output.Result)) *cobra.Command {
	return command("after", "Test command after.", func(rc *runctx.Context, _ []string) (output.Result, error) {
		r := res
		set(rc, &r)
		return r, err
	})
}

func afterRun(t *testing.T, ctx context.Context, args []string, cmd *cobra.Command, p *afterProbe) result {
	t.Helper()
	rc, out, errOut := runctx.NewTest("", nil)
	p.out, p.errOut = out, errOut
	return runWith(ctx, rc, args, cmd)
}

// TestAfterDataRunsBetweenStdoutAndSummary: the hook runs once, after stdout holds the whole
// result and before anything is on stderr; its warnings reach the summary.
func TestAfterDataRunsBetweenStdoutAndSummary(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"after", "--json"}, {"after"}, {"after", "--ndjson"}} {
		p := &afterProbe{}
		cmd := afterCmd(sampleObject(), nil, func(_ *runctx.Context, r *output.Result) {
			r.AfterData = p.hook("2 notification(s) could not be acknowledged.")
		})
		got := afterRun(t, context.Background(), args, cmd, p)
		if got.code != 0 || p.calls != 1 {
			t.Fatalf("%v: exit %d, hook calls %d, stderr %q", args, got.code, p.calls, got.stderr)
		}
		if p.stdout != got.stdout || got.stdout == "" {
			t.Errorf("%v: stdout when the hook ran %q, at the end %q", args, p.stdout, got.stdout)
		}
		if p.stderr != "" {
			t.Errorf("%v: stderr already held %q when the hook ran", args, p.stderr)
		}
		if !strings.Contains(got.stderr, "2 notification(s) could not be acknowledged.") {
			t.Errorf("%v: warning missing from stderr %q", args, got.stderr)
		}
	}
	p := &afterProbe{}
	cmd := afterCmd(sampleObject(), nil, func(_ *runctx.Context, r *output.Result) { r.AfterData = p.hook("acked late") })
	got := afterRun(t, context.Background(), []string{"after", "--json"}, cmd, p)
	var sum struct {
		OK       bool     `json:"ok"`
		Warnings []string `json:"warnings"`
	}
	line := strings.TrimSuffix(lastLine(got.stderr), "\n")
	if err := json.Unmarshal([]byte(line), &sum); err != nil || !sum.OK || len(sum.Warnings) != 1 || sum.Warnings[0] != "acked late" {
		t.Errorf("summary %q: %+v %v", line, sum, err)
	}
	if err := checkSummaryLine(line); err != nil {
		t.Errorf("summary line: %v", err)
	}
}

// TestAfterDataStoppedBatch: a batch whose items are on stdout though the run fails (Stop, or
// PARTIAL) runs the hook after them, and its warnings join the failure's summary.
func TestAfterDataStoppedBatch(t *testing.T) {
	t.Parallel()
	res := output.Batch(output.ItemOutcome{ID: "shoe.jpg", Error: &output.ItemError{Code: "TIMEOUT", Message: "Not reported in time."}})
	res.Stop = clierr.New(clierr.Timeout, "The wait ran out.")
	p := &afterProbe{}
	cmd := withFields(afterCmd(res, nil, func(_ *runctx.Context, r *output.Result) { r.AfterData = p.hook("late warning") }),
		output.BatchFields()...)
	got := afterRun(t, context.Background(), []string{"after", "--json"}, cmd, p)
	if got.code != 9 || p.calls != 1 || p.stdout != got.stdout || got.stdout == "" || p.stderr != "" {
		t.Fatalf("exit %d, calls %d, stdout then %q now %q, stderr then %q", got.code, p.calls, p.stdout, got.stdout, p.stderr)
	}
	if !strings.Contains(lastLine(got.stderr), `"late warning"`) || !strings.Contains(lastLine(got.stderr), `"TIMEOUT"`) {
		t.Errorf("summary %q", lastLine(got.stderr))
	}
}

// TestAfterDataNotRun: no hook when nothing reached stdout (a failure), when writing stdout
// failed, or when the run was cancelled.
func TestAfterDataNotRun(t *testing.T) {
	t.Parallel()
	// The command failed: nothing is on stdout.
	p := &afterProbe{}
	cmd := afterCmd(sampleObject(), clierr.New(clierr.Timeout, "ran out"), func(_ *runctx.Context, r *output.Result) {
		r.AfterData = p.hook()
	})
	if got := afterRun(t, context.Background(), []string{"after", "--json"}, cmd, p); got.code != 9 || p.calls != 0 {
		t.Errorf("failed command: exit %d, hook calls %d", got.code, p.calls)
	}

	// Writing stdout failed.
	for _, w := range []error{errors.New("disk full"), io.ErrClosedPipe} {
		p = &afterProbe{}
		cmd = afterCmd(sampleObject(), nil, func(_ *runctx.Context, r *output.Result) { r.AfterData = p.hook() })
		rc, _, errOut := runctx.NewTest("", nil)
		rc.Stdout = failingWriter{err: w}
		code := execute(context.Background(), rc, []string{"after", "--json"}, cmd)
		if p.calls != 0 {
			t.Errorf("stdout error %v: exit %d, hook ran; stderr %q", w, code, errOut.String())
		}
	}

	// Cancelled while the command ran: the result is written, the hook is not run.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p = &afterProbe{}
	cmd = afterCmd(sampleObject(), nil, func(_ *runctx.Context, r *output.Result) {
		cancel()
		r.AfterData = p.hook()
	})
	if got := afterRun(t, ctx, []string{"after", "--json"}, cmd, p); p.calls != 0 || got.stdout == "" {
		t.Errorf("cancelled: exit %d, hook calls %d, stdout %q", got.code, p.calls, got.stdout)
	}
}

// failingWriter fails every write with err.
type failingWriter struct{ err error }

func (f failingWriter) Write([]byte) (int, error) { return 0, f.err }
