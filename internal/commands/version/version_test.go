package version

import (
	"slices"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	buildinfo "github.com/cloudinary/cloudinary-cli/v2/internal/version"
)

func TestRunReturnsTheBuildMetadata(t *testing.T) {
	rc, stdout, stderr := runctx.NewTest("", nil)
	res, err := Run(rc, nil)
	if err != nil {
		t.Fatalf("Run returned %v", err)
	}
	if res.Kind != output.KindObject {
		t.Fatalf("kind = %v, want object", res.Kind)
	}
	rec := res.Object
	if want := []string{"version", "commit", "date"}; !slices.Equal(rec.Names(), want) {
		t.Errorf("fields = %v, want %v", rec.Names(), want)
	}
	if rec.IDField != "version" || rec.ID() != buildinfo.Version {
		t.Errorf("ID field %q = %q, want version = %q", rec.IDField, rec.ID(), buildinfo.Version)
	}
	for name, want := range map[string]string{"commit": buildinfo.Commit, "date": buildinfo.Date} {
		if v, _ := rec.Get(name); v != want {
			t.Errorf("%s = %v, want %q", name, v, want)
		}
	}
	if res.Outcome != "" || len(res.Warnings)+len(res.Tips)+len(res.NextActions) != 0 || res.DryRun {
		t.Errorf("unexpected extras in %+v", res)
	}
	if stdout.Len()+stderr.Len() != 0 {
		t.Errorf("Run wrote to a stream: stdout %q, stderr %q", stdout, stderr)
	}
}

func TestFieldsMatchesRun(t *testing.T) {
	want := []string{"version", "commit", "date"}
	if got := Fields(); !slices.Equal(got, want) {
		t.Fatalf("Fields() = %v, want %v", got, want)
	}
	res, _ := Run(nil, nil)
	if !slices.Equal(res.Object.Names(), Fields()) {
		t.Fatalf("object fields = %v, want Fields() = %v", res.Object.Names(), Fields())
	}
	f := Fields()
	f[0] = "CHANGED"
	if Fields()[0] != "version" {
		t.Errorf("Fields() shares its slice between calls")
	}
}
