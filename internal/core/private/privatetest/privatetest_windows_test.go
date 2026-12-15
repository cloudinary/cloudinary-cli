package privatetest_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private/privatetest"
)

// On Windows, File and Dir fail a list that is broad, unprotected, or has one entry too many or
// too few, though the right accounts are in it.
func TestChecksWindows(t *testing.T) {
	t.Parallel()
	user, err := private.UserSID()
	if err != nil {
		t.Fatal(err)
	}
	three := "(A;;FA;;;" + user + ")(A;;FA;;;SY)(A;;FA;;;BA)"
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, sddl string
		fail       bool
	}{
		{"the private list", "D:P" + three, false},
		{"broad", "D:P(A;;FA;;;WD)", true},
		{"unprotected", "D:" + three, true}, // takes the temporary folder's entries too
		{"an extra entry", "D:P" + three + "(A;;FR;;;" + privatetest.SIDUsers + ")", true},
		{"a missing entry", "D:P(A;;FA;;;" + user + ")(A;;FA;;;SY)", true},
		{"read only for the user", "D:P(A;;FR;;;" + user + ")(A;;FA;;;SY)(A;;FA;;;BA)", true},
		// No case puts folder (OICI) flags on a file: Windows drops inheritance flags from a
		// file's entries when the list is set (on the CI runner the list read back had flags 0,
		// though OICI was set), so such a file ends up private and File rightly passes it. The
		// flags are compared all the same: the folder cases below fail a folder whose entries
		// lack them.
	} {
		privatetest.SetDACL(t, p, c.sddl)
		expect(t, c.name, privatetest.File, p, c.fail)
	}
	d := filepath.Join(t.TempDir(), "d")
	if err := os.Mkdir(d, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, sddl string
		fail       bool
	}{
		{"the private folder list", "D:P(A;OICI;FA;;;" + user + ")(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)", false},
		{"a folder list not passed on", "D:P" + three, true},
		{"a folder list passed to files only", "D:P(A;OI;FA;;;" + user + ")(A;OI;FA;;;SY)(A;OI;FA;;;BA)", true},
	} {
		privatetest.SetDACL(t, d, c.sddl)
		expect(t, c.name, privatetest.Dir, d, c.fail)
	}
}
