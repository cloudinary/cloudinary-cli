package errorscmd

import (
	"fmt"
	"slices"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

func TestRunReturnsTheRegistry(t *testing.T) {
	t.Parallel()
	rc, stdout, stderr := runctx.NewTest("", nil)
	res, err := Run(rc, nil)
	if err != nil {
		t.Fatalf("Run returned %v", err)
	}
	if res.Kind != output.KindList {
		t.Fatalf("kind = %v, want list", res.Kind)
	}
	rows := clierr.All()
	if len(res.Records) != len(rows) {
		t.Fatalf("got %d records, want %d", len(res.Records), len(rows))
	}
	if want := fmt.Sprintf("%d error codes.", len(rows)); res.Outcome != want {
		t.Errorf("outcome = %q, want %q", res.Outcome, want)
	}
	if len(res.Warnings)+len(res.Tips)+len(res.NextActions) != 0 || res.DryRun {
		t.Errorf("unexpected extras in %+v", res)
	}
	if stdout.Len()+stderr.Len() != 0 {
		t.Errorf("Run wrote to a stream: stdout %q, stderr %q", stdout, stderr)
	}

	seen := map[string]bool{}
	for i, rec := range res.Records {
		row := rows[i]
		name := string(row.Code)
		if want := []string{"code", "exit_code", "meaning", "fix"}; !slices.Equal(rec.Names(), want) {
			t.Errorf("%s: fields = %v, want %v", name, rec.Names(), want)
		}
		if rec.IDField != "code" || rec.ID() != name {
			t.Errorf("%s: ID field %q = %q, want code = %q", name, rec.IDField, rec.ID(), name)
		}
		if seen[rec.ID()] {
			t.Errorf("%s: duplicate code", name)
		}
		seen[rec.ID()] = true
		for _, c := range []struct {
			field string
			want  any
		}{
			{"code", name},
			{"exit_code", row.ExitCode},
			{"meaning", row.Meaning},
			{"fix", row.Fix},
		} {
			got, _ := rec.Get(c.field)
			if got != c.want {
				t.Errorf("%s: %s = %#v (%T), want %#v (%T)", name, c.field, got, got, c.want, c.want)
			}
		}
		if v, _ := rec.Get("exit_code"); fmt.Sprintf("%T", v) != "int" {
			t.Errorf("%s: exit_code is %T, want int", name, v)
		}
	}
}

func TestRunDoesNotShareTheRegistry(t *testing.T) {
	t.Parallel()
	first, _ := Run(nil, nil)
	first.Records[0].Fields[0].Value = "CHANGED"
	second, _ := Run(nil, nil)
	if got := second.Records[0].ID(); got != string(clierr.Internal) {
		t.Errorf("second run's first code = %q, want %q", got, clierr.Internal)
	}
}

func TestFieldsMatchesRun(t *testing.T) {
	t.Parallel()
	want := []string{"code", "exit_code", "meaning", "fix"}
	if got := Fields(); !slices.Equal(got, want) {
		t.Fatalf("Fields() = %v, want %v", got, want)
	}
	res, _ := Run(nil, nil)
	for _, rec := range res.Records {
		if !slices.Equal(rec.Names(), Fields()) {
			t.Fatalf("record %s fields = %v, want Fields() = %v", rec.ID(), rec.Names(), Fields())
		}
	}
	// Each call returns a fresh slice.
	f := Fields()
	f[0] = "CHANGED"
	if Fields()[0] != "code" {
		t.Errorf("Fields() shares its slice between calls")
	}
}
