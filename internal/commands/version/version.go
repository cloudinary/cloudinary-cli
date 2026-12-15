// Package version is the `cld --version` command: it returns the build metadata as an object.
package version

import (
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	buildinfo "github.com/cloudinary/cloudinary-cli/v2/internal/version"
)

// Examples returns example command lines for help, as a new slice. The version is the root
// command's own action, so these are the root's examples. Each one runs as written and has no
// shell quoting.
func Examples() []string {
	return []string{"cld --version", "cld --version --json"}
}

// The object's field names, in declared order. version is the ID.
const (
	fieldVersion = "version"
	fieldCommit  = "commit"
	fieldDate    = "date"
)

// Fields returns the field names of the object Run returns, in order, as a new slice, so the
// runner can check --fields before the command runs.
func Fields() []string {
	return []string{fieldVersion, fieldCommit, fieldDate}
}

// Run returns the version, commit and build date, in that order; the ID is the version.
// It has no outcome sentence and never fails.
func Run(_ *runctx.Context, _ []string) (output.Result, error) {
	return output.Object(output.NewRecord(fieldVersion,
		output.Field{Name: fieldVersion, Value: buildinfo.Version},
		output.Field{Name: fieldCommit, Value: buildinfo.Commit},
		output.Field{Name: fieldDate, Value: buildinfo.Date},
	)), nil
}
