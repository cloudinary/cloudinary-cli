package cli

import (
	"bufio"
	"os"
	"sort"
	"strings"
	"testing"
)

// The licence texts of every module the binary is built with ship in THIRD_PARTY_LICENSES. Each
// module has one entry headed "Module: <path> <version>".
const licenceHeaderPrefix = "Module: "

// goModRequires returns "path version" for every module in go.mod's require directives,
// direct and indirect, in both the single-line and the block form.
func goModRequires(t *testing.T, name string) map[string]bool {
	t.Helper()
	f, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()

	mods := map[string]bool{}
	add := func(fields []string) {
		if len(fields) < 2 {
			t.Fatalf("%s: malformed require line %q", name, strings.Join(fields, " "))
		}
		mods[fields[0]+" "+fields[1]] = true
	}
	inBlock := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if i := strings.Index(line, "//"); i >= 0 {
			line = line[:i]
		}
		fields := strings.Fields(line)
		switch {
		case len(fields) == 0:
		case inBlock && fields[0] == ")":
			inBlock = false
		case inBlock:
			add(fields)
		case fields[0] == "require" && len(fields) == 2 && fields[1] == "(":
			inBlock = true
		case fields[0] == "require":
			add(fields[1:])
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if inBlock {
		t.Fatalf("%s: unterminated require block", name)
	}
	return mods
}

// licenceEntries returns the "path version" of each entry header, with the number of
// licence text lines in the entry: blank lines, "=====" separators and "--- FILE ---"
// markers are not counted.
func licenceEntries(t *testing.T, name string) map[string]int {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	entries := map[string]int{}
	current := ""
	for _, line := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(line, licenceHeaderPrefix); ok {
			current = rest
			if _, dup := entries[current]; dup {
				t.Errorf("%s: duplicate entry for %q", name, current)
			}
			entries[current] = 0
			continue
		}
		isSeparator := strings.Trim(line, "=") == ""
		isFileMarker := strings.HasPrefix(line, "--- ") && strings.HasSuffix(line, " ---")
		if current != "" && strings.TrimSpace(line) != "" && !isSeparator && !isFileMarker {
			entries[current]++
		}
	}
	return entries
}

func TestThirdPartyLicensesMatchGoMod(t *testing.T) {
	t.Parallel()
	required := goModRequires(t, "../../go.mod")
	if len(required) == 0 {
		t.Fatal("go.mod: no required modules found; the parser is out of step with go.mod")
	}
	entries := licenceEntries(t, "../../THIRD_PARTY_LICENSES")

	for _, mod := range sortedKeys(required) {
		lines, ok := entries[mod]
		switch {
		case !ok:
			t.Errorf("THIRD_PARTY_LICENSES has no entry headed %q; copy the module's licence from the module cache", licenceHeaderPrefix+mod)
		case lines == 0:
			t.Errorf("THIRD_PARTY_LICENSES entry %q has no licence text", mod)
		}
	}
	for _, mod := range sortedKeys(entries) {
		if !required[mod] {
			t.Errorf("THIRD_PARTY_LICENSES has an entry for %q, which go.mod does not require at that version", mod)
		}
	}
}

func TestGoModRequiresParser(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	name := dir + "/go.mod"
	content := "module example.com/m\n\ngo 1.27\n\n" +
		"require example.com/single v1.0.0\n\n" +
		"require (\n\texample.com/a v0.1.0\n\texample.com/b v0.2.0 // indirect\n)\n"
	if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	got := sortedKeys(goModRequires(t, name))
	want := []string{"example.com/a v0.1.0", "example.com/b v0.2.0", "example.com/single v1.0.0"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("goModRequires = %v, want %v", got, want)
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
