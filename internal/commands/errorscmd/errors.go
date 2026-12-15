// Package errorscmd is the `cld errors` command: it lists the error-code registry, one record
// per code, so agents can learn the codes, their exit codes and their fixes from the CLI itself.
package errorscmd

import (
	"fmt"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// Use is the command's name.
const Use = "errors"

// Short is the command's one-line summary.
const Short = "List the error codes, their exit codes and how to fix them."

// Examples returns example command lines for help, as a new slice. Each one runs as written
// and has no shell quoting.
func Examples() []string {
	return []string{"cld errors", "cld errors --json", "cld errors -q"}
}

// The record's field names, in declared order. code is the ID.
const (
	fieldCode     = "code"
	fieldExitCode = "exit_code"
	fieldMeaning  = "meaning"
	fieldFix      = "fix"
)

// Fields returns the field names of every record Run returns, in order, as a new slice, so
// the runner can check --fields before the command runs.
func Fields() []string {
	return []string{fieldCode, fieldExitCode, fieldMeaning, fieldFix}
}

// Run returns the error-code registry as a list of records.
// Each record has the fields code (the ID), exit_code, meaning and fix, in that order, and the
// records follow the registry's order. It never writes to a stream and never fails.
func Run(_ *runctx.Context, _ []string) (output.Result, error) {
	rows := clierr.All()
	records := make([]output.Record, len(rows))
	for i, info := range rows {
		records[i] = output.NewRecord(fieldCode,
			output.Field{Name: fieldCode, Value: string(info.Code)},
			output.Field{Name: fieldExitCode, Value: info.ExitCode},
			output.Field{Name: fieldMeaning, Value: info.Meaning},
			output.Field{Name: fieldFix, Value: info.Fix},
		)
	}
	res := output.List(records...)
	res.Outcome = fmt.Sprintf("%d error codes.", len(rows))
	return res, nil
}
