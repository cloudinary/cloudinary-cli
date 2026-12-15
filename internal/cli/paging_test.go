package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// pager builds a three-page fake. Page k (1-based) holds the records p<k>-a and p<k>-b, or,
// with raw, a raw document whose "items" hold the same IDs. Each page but the last has Next;
// the fake records each Next call, and the hook, when set, runs inside Next before page k is
// returned, so a test can cancel the run or fail exactly there, never with a timer.
type pager struct {
	raw    bool
	pages  int
	calls  []int                // the page numbers Next was asked for
	hook   func(k int) error    // runs inside Next for page k; an error is returned from Next
	stdout func() string        // what the test's stdout held, read inside Next
	seen   map[int]string       // stdout as Next saw it before returning page k
	extra  func(*output.Result) // adjusts each page
}

func (p *pager) page(k int) output.Result {
	ids := []string{fmt.Sprintf("p%d-a", k), fmt.Sprintf("p%d-b", k)}
	var res output.Result
	if p.raw {
		res = output.RawJSON([]byte(fmt.Sprintf(`{"items":[{"id":%q, "n":%d},{"n":0,"id":%q}],"cursor":"c%d"}`, ids[0], k, ids[1], k)), "items", "id")
	} else {
		rec := func(id string) output.Record {
			return output.NewRecord("id", output.Field{Name: "id", Value: id}, output.Field{Name: "n", Value: k})
		}
		res = output.List(rec(ids[0]), rec(ids[1]))
	}
	res.Outcome = fmt.Sprintf("Page %d.", k)
	res.Warnings = []string{fmt.Sprintf("Warning from page %d.", k)}
	if k < p.pages {
		res.NextActions = []output.NextAction{{Command: fmt.Sprintf("cld x --cursor c%d", k), Kind: output.ActionRun}}
		res.Next = func() (output.Result, error) {
			p.calls = append(p.calls, k+1)
			if p.stdout != nil {
				p.seen[k+1] = p.stdout()
			}
			if p.hook != nil {
				if err := p.hook(k + 1); err != nil {
					return output.Result{}, err
				}
			}
			return p.page(k + 1), nil
		}
	}
	if p.extra != nil {
		p.extra(&res)
	}
	return res
}

// command is the test command "pages", returning page 1.
func (p *pager) command() *cobra.Command {
	return command("pages", "Returns pages.", func(*runctx.Context, []string) (output.Result, error) {
		return p.page(1), nil
	})
}

// run runs `pages args...` with p, with stdout readable from inside Next.
func (p *pager) run(ctx context.Context, args ...string) result {
	rc, stdout, _ := runctx.NewTest("", nil)
	p.seen = map[int]string{}
	p.stdout = stdout.String
	return runWith(ctx, rc, append([]string{"pages"}, args...), p.command())
}

func TestPagingFollowsEveryPage(t *testing.T) {
	t.Parallel()
	// The summary takes the last page's outcome and next actions (none, so the next page is
	// not suggested) and keeps the first page's warnings. -q, -0 and --ndjson conflict with
	// --json, so the summary is the text form.
	const lastText = "Page 3.\nWarning: Warning from page 1.\n"
	for _, raw := range []bool{false, true} {
		ndjson := `{"id":"p1-a","n":1}` + "\n" + `{"id":"p1-b","n":1}` + "\n" +
			`{"id":"p2-a","n":2}` + "\n" + `{"id":"p2-b","n":2}` + "\n" +
			`{"id":"p3-a","n":3}` + "\n" + `{"id":"p3-b","n":3}` + "\n"
		if raw {
			ndjson = `{"id":"p1-a","n":1}` + "\n" + `{"n":0,"id":"p1-b"}` + "\n" +
				`{"id":"p2-a","n":2}` + "\n" + `{"n":0,"id":"p2-b"}` + "\n" +
				`{"id":"p3-a","n":3}` + "\n" + `{"n":0,"id":"p3-b"}` + "\n"
		}
		cases := []struct {
			args []string
			want result
		}{
			{[]string{"-q"}, result{stdout: "p1-a\np1-b\np2-a\np2-b\np3-a\np3-b\n", stderr: lastText}},
			{[]string{"-0"}, result{stdout: "p1-a\x00p1-b\x00p2-a\x00p2-b\x00p3-a\x00p3-b\x00", stderr: lastText}},
			{[]string{"--ndjson"}, result{stdout: ndjson, stderr: lastText}},
			{[]string{"--ndjson", "--fields", "id"}, result{stdout: `{"id":"p1-a"}` + "\n" + `{"id":"p1-b"}` + "\n" +
				`{"id":"p2-a"}` + "\n" + `{"id":"p2-b"}` + "\n" + `{"id":"p3-a"}` + "\n" + `{"id":"p3-b"}` + "\n", stderr: lastText}},
			{[]string{"-q", "--quiet"}, result{stdout: "p1-a\np1-b\np2-a\np2-b\np3-a\np3-b\n"}},
		}
		for _, c := range cases {
			name := fmt.Sprintf("raw %v %q", raw, c.args)
			p := &pager{raw: raw, pages: 3}
			check(t, name, p.run(context.Background(), c.args...), c.want)
			if fmt.Sprint(p.calls) != "[2 3]" {
				t.Errorf("%s: Next asked for pages %v, want [2 3]", name, p.calls)
			}
			// Each page was on stdout before the next was asked for: pages stream.
			if !strings.Contains(p.seen[2], "p1-b") || strings.Contains(p.seen[2], "p2-") || !strings.Contains(p.seen[3], "p2-b") {
				t.Errorf("%s: stdout seen from Next: %v", name, p.seen)
			}
		}
	}
}

// In table, --json, --jq and --fields-without-ndjson modes only the first page is rendered
// and Next is never called; the summary keeps the first page's next action.
func TestPagingNotFollowed(t *testing.T) {
	t.Parallel()
	for _, raw := range []bool{false, true} {
		for _, args := range [][]string{nil, {"--json"}, {"--jq", "."}, {"--fields", "id"}, {"--fields", "id", "--json"}} {
			name := fmt.Sprintf("raw %v %q", raw, args)
			p := &pager{raw: raw, pages: 3}
			got := p.run(context.Background(), args...)
			if got.code != 0 || strings.Contains(got.stdout, "p2-") || !strings.Contains(got.stdout, "p1-b") {
				t.Errorf("%s: exit %d stdout %q stderr %q", name, got.code, got.stdout, got.stderr)
			}
			if len(p.calls) != 0 {
				t.Errorf("%s: Next called for pages %v", name, p.calls)
			}
			if !strings.Contains(got.stderr, "cld x --cursor c1") {
				t.Errorf("%s: the first page's next action is missing: %q", name, got.stderr)
			}
		}
	}
}

// Cancelling the run between pages stops with CANCELLED; the pages already written stay.
func TestPagingCancelledBetweenPages(t *testing.T) {
	t.Parallel()
	for _, raw := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		p := &pager{raw: raw, pages: 3}
		p.hook = func(k int) error {
			if k == 2 {
				cancel() // Ctrl-C while page 2 was being fetched; page 2 still arrives
			}
			return nil
		}
		got := p.run(ctx, "-q")
		cancel()
		if got.stdout != "p1-a\np1-b\np2-a\np2-b\n" || got.code != clierr.ExitCode(clierr.Cancelled) ||
			!strings.Contains(got.stderr, "\nCode: CANCELLED\n") {
			t.Errorf("raw %v: got %+v, want pages 1 and 2 and CANCELLED", raw, got)
		}
		if fmt.Sprint(p.calls) != "[2]" {
			t.Errorf("raw %v: Next asked for pages %v, want [2]", raw, p.calls)
		}
	}
}

// An error from Next after some pages were written fails the run with that error; the pages
// already written stay on stdout.
func TestPagingErrorOnPageTwo(t *testing.T) {
	t.Parallel()
	for _, raw := range []bool{false, true} {
		p := &pager{raw: raw, pages: 3}
		p.hook = func(k int) error {
			if k == 2 {
				return clierr.New(clierr.RateLimited, "Too many requests.")
			}
			return nil
		}
		got := p.run(context.Background(), "--ndjson", "--fields", "id")
		if got.stdout != `{"id":"p1-a"}`+"\n"+`{"id":"p1-b"}`+"\n" || got.code != clierr.ExitCode(clierr.RateLimited) ||
			!strings.HasPrefix(got.stderr, "Too many requests.\nCode: RATE_LIMITED\n") {
			t.Errorf("raw %v: got %+v", raw, got)
		}

		// An untyped error from Next is INTERNAL.
		p = &pager{raw: raw, pages: 3, hook: func(int) error { return errors.New("boom") }}
		got = p.run(context.Background(), "-q")
		if got.stdout != "p1-a\np1-b\n" || got.code != clierr.ExitCode(clierr.Internal) {
			t.Errorf("raw %v plain error: got %+v", raw, got)
		}
	}
}

// A panic in Next becomes INTERNAL, with the first page still on stdout.
func TestPagingPanicInNext(t *testing.T) {
	t.Parallel()
	p := &pager{pages: 2, hook: func(int) error { panic("next broke") }}
	got := p.run(context.Background(), "-q")
	if got.stdout != "p1-a\np1-b\n" || got.code != clierr.ExitCode(clierr.Internal) || !strings.Contains(got.stderr, "next broke") {
		t.Errorf("got %+v", got)
	}
}

// A secret on a later page is masked: each page is mapped and the stream masks the rest.
func TestPagingMasksLaterPages(t *testing.T) {
	t.Parallel()
	const secret = "PAGEsecretNOTreal0042"
	for _, raw := range []bool{false, true} {
		p := &pager{raw: raw, pages: 2, extra: func(res *output.Result) {
			if res.Next == nil { // the last page
				if res.Kind == output.KindRaw {
					res.Raw = []byte(`{"items":[{"id":"` + secret + `"}]}`)
				} else {
					res.Records = []output.Record{output.NewRecord("id", output.Field{Name: "id", Value: secret})}
				}
				res.Outcome = "Last " + secret + "."
			}
		}}
		rc, _, _ := runctx.NewTest("", map[string]string{"CLOUDINARY_API_SECRET": secret})
		got := runWith(context.Background(), rc, []string{"pages", "--ndjson"}, p.command())
		if got.code != 0 || strings.Contains(got.stdout+got.stderr, secret) || !strings.Contains(got.stdout, "****") {
			t.Errorf("raw %v: got %+v", raw, got)
		}
	}
}

// The debug contract's --pages scenario, through the runner.
func TestDebugContractPages(t *testing.T) {
	t.Parallel()
	ids := func(n int) string {
		var b strings.Builder
		for i := 1; i <= n; i++ {
			fmt.Fprintf(&b, "rec-%d\n", i)
		}
		return b.String()
	}
	check(t, "-q", runArgs(debugArgs("--pages", "3", "-q")), result{stdout: ids(9), stderr: "Page 3 of 3: 3 records.\n"})
	check(t, "-0", runArgs(debugArgs("--pages", "2", "-0")), result{
		stdout: strings.ReplaceAll(ids(6), "\n", "\x00"), stderr: "Page 2 of 2: 3 records.\n"})
	got := runArgs(debugArgs("--pages", "3", "--ndjson"))
	lines := strings.Split(strings.TrimSuffix(got.stdout, "\n"), "\n")
	if got.code != 0 || len(lines) != 9 || !strings.HasPrefix(lines[8], `{"id":"rec-9","name":"gamma"`) {
		t.Errorf("--ndjson: %+v", got)
	}
	check(t, "table", runArgs(debugArgs("--pages", "3")), result{stdout: debugTable,
		stderr: "Page 1 of 3: 3 records.\nNext: cld debug contract --pages 3 --ndjson (Get every page; -q, -0 and --ndjson follow them.)\n"})
	check(t, "json", runArgs(debugArgs("--pages", "3", "--json")), result{stdout: debugJSON,
		stderr: `{"ok":true,"next_actions":[{"command":"cld debug contract --pages 3 --ndjson","kind":"run","description":"Get every page; -q, -0 and --ndjson follow them."}]}` + "\n"})
	check(t, "raw pages", runArgs(debugArgs("--pages", "3", "--raw", `{"i":[{"id":"x"}]}`, "--raw-list-key", "i", "--raw-id-field", "id", "-q")),
		result{stdout: "x\nx\nx\n", stderr: "Page 3 of 3.\n"})
	check(t, "pages 0", runArgs(debugArgs("--pages", "0")), result{
		stderr: "--pages 0 is too small; there is at least 1 page.\nCode: USAGE\nFix: Pass --pages 1 or more.\n", code: 2})
	check(t, "pages and batch", runArgs(debugArgs("--pages", "2", "--batch", "2")), result{
		stderr: "--pages and --batch cannot be used together.\nCode: USAGE\nFix: Pass only one of --pages and --batch.\n", code: 2})
	// Non-interactive: same stdout.
	rc, _, _ := runctx.NewTest("", map[string]string{"CI": "true"})
	check(t, "non-interactive", runWith(context.Background(), rc, debugArgs("--pages", "3", "-q", "--no-input")),
		result{stdout: ids(9), stderr: "Page 3 of 3: 3 records.\n"})
}

// Progress goes to stderr: plain lines, JSON lines with --json (the summary line still last),
// nothing with --quiet. Stdout is unchanged.
func TestDebugContractProgress(t *testing.T) {
	t.Parallel()
	const plain = "debug.step: step=1 of=2\ndebug.step: step=2 of=2\n"
	check(t, "plain", runArgs(debugArgs("--progress", "2")), result{stdout: debugTable, stderr: plain + debugOutcome})
	check(t, "quiet", runArgs(debugArgs("--progress", "2", "--quiet")), result{stdout: debugTable})
	check(t, "json quiet", runArgs(debugArgs("--progress", "2", "--json", "--quiet")), result{stdout: debugJSON})
	check(t, "zero", runArgs(debugArgs("--progress", "0")), result{stdout: debugTable, stderr: debugOutcome})

	for _, args := range [][]string{{"--json"}, {"--jq", ".[0].id"}, {"--fail", "NOT_FOUND", "--json"}, {"--pages", "2", "--json"}} {
		got := runArgs(debugArgs(append([]string{"--progress", "3"}, args...)...))
		lines := strings.Split(strings.TrimSuffix(got.stderr, "\n"), "\n")
		if len(lines) != 4 {
			t.Errorf("%q: stderr %q, want 3 events and the summary line", args, got.stderr)
			continue
		}
		for i, line := range lines {
			var obj map[string]any
			if err := json.Unmarshal([]byte(line), &obj); err != nil {
				t.Errorf("%q: stderr line %d is not JSON: %q", args, i, line)
				continue
			}
			if i < 3 && (obj["event"] != "debug.step" || obj["step"] != float64(i+1) || obj["of"] != float64(3)) {
				t.Errorf("%q: event %d = %q", args, i, line)
			}
		}
		if err := checkSummaryLine(lines[3]); err != nil {
			t.Errorf("%q: the last stderr line is not the summary line: %q: %v", args, lines[3], err)
		}
	}

	// CLD_NO_SUMMARY drops only the summary line: the events stay JSON with --json.
	rc, _, _ := runctx.NewTest("", map[string]string{"CLD_NO_SUMMARY": "1"})
	check(t, "no summary", runWith(context.Background(), rc, debugArgs("--progress", "1", "--json")), result{
		stdout: debugJSON, stderr: `{"event":"debug.step","step":1,"of":1}` + "\n" + debugOutcome})
	check(t, "negative", runArgs(debugArgs("--progress", "-1")), result{
		stderr: "--progress -1 is negative.\nCode: USAGE\nFix: Pass --progress 0 or more.\n", code: 2})
}

// A server that always answers with another page must not keep the run going for ever: after
// maxFollowPages pages following the first, the run stops with API. Not parallel: it lowers the
// package-level limit, and parallel tests only start once the sequential ones have finished.
func TestPagingStopsAfterTooManyPages(t *testing.T) {
	saved := maxFollowPages
	maxFollowPages = 3
	t.Cleanup(func() { maxFollowPages = saved })

	p := &pager{pages: 1 << 30} // Next never ends within the test
	got := p.run(context.Background(), "--ndjson")
	if fmt.Sprint(p.calls) != "[2 3 4]" {
		t.Errorf("Next asked for pages %v, want [2 3 4]", p.calls)
	}
	if got.code != 6 {
		t.Errorf("exit %d, want 6 (API); stderr %q", got.code, got.stderr)
	}
	for _, want := range []string{
		"The listing still had more pages after 3; the run stopped there.",
		"Run the command again with --json to fetch one page. Report it at " + clierr.IssuesURL + " with the command that was run.",
	} {
		if !strings.Contains(got.stderr, want) {
			t.Errorf("stderr %q lacks %q", got.stderr, want)
		}
	}
	// The pages fetched before the limit stay on stdout.
	if !strings.Contains(got.stdout, `"p4-b"`) || strings.Contains(got.stdout, "p5-") {
		t.Errorf("stdout %q", got.stdout)
	}
}
