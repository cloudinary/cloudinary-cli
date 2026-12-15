package apicmd

import (
	"testing"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/api/ops"
)

// FlagValues gives every enum parameter's values, marks --to, --body and file parameters as
// paths, and knows nothing of other commands or flags.
func TestFlagValues(t *testing.T) {
	t.Parallel()
	enums, files := 0, 0
	for i := range ops.Operations {
		op := &ops.Operations[i]
		cmd := newOperation(testBinder(), op)
		for _, p := range paramFlags(op) {
			values, path, ok := FlagValues(cmd, p.flag)
			if !ok {
				t.Fatalf("%s %s --%s: not found", op.Group, op.Name, p.flag)
			}
			if len(values) != len(p.Enum) || path != (p.Type == ops.TypeFile) {
				t.Errorf("%s %s --%s: values %q path %v", op.Group, op.Name, p.flag, values, path)
			}
			if len(p.Enum) > 0 {
				enums++
			}
			if path {
				files++
			}
		}
		if _, path, ok := FlagValues(cmd, flagTo); op.Binary && (!ok || !path) {
			t.Errorf("%s %s --to: ok %v path %v", op.Group, op.Name, ok, path)
		}
		if _, path, ok := FlagValues(cmd, flagBody); ok != hasBody(op) || path != ok {
			t.Errorf("%s %s --body: ok %v path %v", op.Group, op.Name, ok, path)
		}
		if v, path, ok := FlagValues(cmd, flagAllowUnknown); !ok || path || v != nil {
			t.Errorf("%s %s --allow-unknown: %q %v %v", op.Group, op.Name, v, path, ok)
		}
		if _, _, ok := FlagValues(cmd, "no-such-flag"); ok {
			t.Errorf("%s %s: an unknown flag was found", op.Group, op.Name)
		}
	}
	if enums == 0 {
		t.Error("no operation has an enum parameter")
	}
	t.Logf("%d enum parameters, %d file parameters", enums, files)
	if _, _, ok := FlagValues(&cobra.Command{Use: "x"}, "to"); ok {
		t.Error("a command that is not an operation has flag values")
	}
}
