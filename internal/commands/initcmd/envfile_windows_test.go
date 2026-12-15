package initcmd

import (
	"encoding/base64"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"unicode/utf16"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private/privatetest"
)

// The --env-file warning on Windows comes from the file's DACL: none for a private file, and
// for one other users can read, their names and an icacls command that, run as printed in cmd
// and in PowerShell, leaves the file exactly as private as cld's own (a path with a space
// included).
func TestEnvFileACLWarning(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "my project")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, shell := range []string{"cmd", "powershell"} {
		path := filepath.Join(dir, shell+".env")
		f, err := private.CreateNew(path)
		if err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		if w := createdWarning(path); w != "" {
			t.Errorf("%s: a private file is warned about: %q", shell, w)
		}
		privatetest.Share(t, path)
		w := readableWarning(path, nil)
		if !strings.HasPrefix(w, path+" "+privatetest.SharedWarning()+", and now holds the API secret; restrict it with: icacls ") {
			t.Fatalf("%s: warning %q", shell, w)
		}
		// Exactly what follows "restrict it with: ", to the end of the warning, as a person or an
		// agent would paste it.
		_, command, _ := strings.Cut(w, "restrict it with: ")
		var c *exec.Cmd
		if shell == "cmd" {
			c = exec.Command("cmd")
			c.SysProcAttr = &syscall.SysProcAttr{CmdLine: "cmd /c " + command}
		} else {
			// -EncodedCommand: the command exactly as a person would type it at the prompt.
			u := utf16.Encode([]rune(command))
			b := make([]byte, 2*len(u))
			for i, r := range u {
				b[2*i], b[2*i+1] = byte(r), byte(r>>8)
			}
			c = exec.Command("powershell", "-NoProfile", "-NonInteractive", "-EncodedCommand", base64.StdEncoding.EncodeToString(b))
		}
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%s: %s: %v\n%s", shell, command, err, out)
		}
		privatetest.File(t, path)
		if w := readableWarning(path, nil); w != "" {
			t.Errorf("%s: still warned after the fix: %q", shell, w)
		}
	}
}
