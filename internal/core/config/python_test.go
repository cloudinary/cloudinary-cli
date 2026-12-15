package config

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The interoperability tests run the old CLI's own Python code. Default CI has no Python with
// the old CLI's dependencies, so they are skipped there with the reason: tests
// must not depend on tools the default CI lacks.
//
//	CLD_TEST_PYTHON  a Python with filelock (and, for the reader test, the old CLI's other
//	                 dependencies).
//	CLD_TEST_OLDCLI  the old CLI's source checkout.
//
// Neither has a default: without them the tests are skipped.
func envOrExisting(name, _ string) string { return os.Getenv(name) }

const (
	devVenvPython = ""
	devOldCLI     = ""
)

// pythonEnv is an environment for the Python helpers: no Cloudinary variables, the given home.
func pythonEnv(home string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "CLOUDINARY") || strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "PYTHON") {
			continue
		}
		env = append(env, kv)
	}
	if home != "" {
		env = append(env, "HOME="+home, "CLOUDINARY_HOME="+home)
	}
	return env
}

// pythonWithFilelock returns a Python that can import filelock, or skips the test.
func pythonWithFilelock(t *testing.T) string {
	t.Helper()
	py := envOrExisting("CLD_TEST_PYTHON", devVenvPython)
	if py == "" {
		t.Skip("no Python for the interoperability test: set CLD_TEST_PYTHON to a Python with filelock")
	}
	cmd := exec.Command(py, "-I", "-c", "import filelock")
	cmd.Env = pythonEnv("")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("%s cannot import filelock (%v): %s", py, err, out)
	}
	return py
}

// pythonWithOldCLI returns a Python and the old CLI's source that it can import, or skips.
func pythonWithOldCLI(t *testing.T) (py, src string) {
	t.Helper()
	py = pythonWithFilelock(t)
	src = envOrExisting("CLD_TEST_OLDCLI", devOldCLI)
	if src == "" {
		t.Skip("no old CLI source for the interoperability test: set CLD_TEST_OLDCLI to its checkout")
	}
	cmd := exec.Command(py, "-I", "-c", "import sys; sys.path.insert(0, sys.argv[1]); import cloudinary_cli.utils.config_utils", src)
	cmd.Env = pythonEnv(t.TempDir())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("%s cannot import the old CLI from %s (%v): %s", py, src, err, out)
	}
	return py, src
}
