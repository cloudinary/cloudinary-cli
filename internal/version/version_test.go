package version

import "testing"

// The test binary is built without -ldflags, so every value keeps its default.
func TestDefaultsAreDev(t *testing.T) {
	for name, got := range map[string]string{"Version": Version, "Commit": Commit, "Date": Date} {
		if got != "dev" {
			t.Errorf("%s = %q, want %q when not injected at build time", name, got, "dev")
		}
	}
}

// The values are printed by --version; an empty one would hide a broken build.
func TestValuesAreNonEmpty(t *testing.T) {
	for name, got := range map[string]string{"Version": Version, "Commit": Commit, "Date": Date} {
		if got == "" {
			t.Errorf("%s is empty", name)
		}
	}
}
