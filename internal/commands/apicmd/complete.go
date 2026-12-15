package apicmd

import (
	"slices"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/api/ops"
)

// FlagValues says what shell completion offers for the value of the flag called name (its
// canonical spelling) of an operation's command: the parameter's allowed values when it has a
// fixed set (Param.Enum), or path true when the value is a local path (--to, a file parameter,
// --body, which takes @file). ok is false when cmd is not an operation or has no such flag;
// any other flag of an operation offers nothing. It reads the table only and builds nothing.
func FlagValues(cmd *cobra.Command, name string) (values []string, path, ok bool) {
	op, found := operationOf(cmd)
	if !found {
		return nil, false, false
	}
	for _, p := range paramFlags(op) {
		if p.flag == name {
			return slices.Clone(p.Enum), p.Type == ops.TypeFile, true
		}
	}
	if !slices.Contains(localFlags(op), name) {
		return nil, false, false
	}
	return nil, name == flagTo || name == flagBody, true
}
