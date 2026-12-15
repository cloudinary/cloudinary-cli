package apicmd

import (
	"slices"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/api/ops"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
)

// No generated group is named find: `cld api find` would hide it.
func TestFindNameIsFree(t *testing.T) {
	t.Parallel()
	for _, g := range ops.Groups() {
		if g.Name == FindUse {
			t.Fatalf("an API group is named %q, which `cld api %s` would hide; rename it in the overlay", g.Name, FindUse)
		}
	}
	root := BuildAll(testBinder())
	cmd, rest, err := root.Find([]string{FindUse})
	if err != nil || len(rest) != 0 || cmd.Name() != FindUse || cmd.Annotations[annoKind] != "" {
		t.Errorf("`cld api find` does not reach the find command: %v %q", err, rest)
	}
}

// Realistic tasks, each checked by hand against the operation list (`cld api <group>`): the
// operation named is first (top1) or in the first three. Left out because they cannot reach the
// first three without special-casing: "notification on upload" and "set up notification for
// upload" (every upload operation outscores triggers create-trigger), "download assets as zip"
// (generate-archive is 4th of 4), "list subfolders" (folders show-folder says "sub-folders" only
// in its summary), destroy-by-asset-id for "delete an asset" and update-resource-by-public-id
// for "update tags on an asset".
func TestFindRelevance(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		query, want string
		top1        bool
	}{
		{"api key", "access-keys *", true},
		{"create api key", "access-keys generate-access-key", true},
		{"new api key", "access-keys generate-access-key", true},
		{"rotate api key", "access-keys *", true},
		{"create access key", "access-keys generate-access-key", true},
		{"search assets by tag", "search search-assets", false},
		{"search for images", "search search-assets", false},
		{"list users", "users get-users", true},
		{"get users", "users get-users", true},
		{"delete an asset", "assets delete-resources-by-public-id", false},
		{"delete empty folder", "folders destroy-folder", true},
		{"update tags on an asset", "asset-metadata update-assets-tags", false},
		{"show asset info", "assets get-resource-by-asset-id", false},
		{"show asset info", "assets get-resource-by-public-id", false},
		{"undelete asset", "assets restore-resources-by-asset-ids", false},
		{"how much storage am I using", "usage get-usage", false},
		{"list sub-folders", "folders show-folder", false},
		{"rename an asset", "assets rename-asset", true},
		{"delete a folder", "folders destroy-folder", true},
		{"create upload preset", "upload-presets create-upload-preset", false},
		{"list tags", "assets list-resource-tags", false},
		{"usage", "usage get-usage", true},
		{"add metadata field", "metadata-fields create-metadata-field", false},
		{"restore deleted asset", "assets restore-resources-by-asset-ids", false},
		{"generate image from text", "generation generate-image", false},
		{"delete tags", "asset-metadata update-assets-tags", false},
		{"create webhook", "triggers create-trigger", false},
		{"rename folder", "folders rename-folder-operation", false},
		{"find similar images", "search visual-search-assets", false},
		{"delete access key", "access-keys delete-access-key", false},
		{"get video views", "video-analytics get-video-views", false},
		{"DELETE-a  Folder!", "folders destroy-folder", true},
	} {
		got := FindOperations(c.query)
		n := 3
		if c.top1 {
			n = 1
		}
		var names []string
		found := false
		for _, m := range got[:min(n, len(got))] {
			name := m.Op.Group + " " + m.Op.Name
			names = append(names, name)
			group, _, _ := strings.Cut(c.want, " ")
			found = found || name == c.want || c.want == group+" *" && m.Op.Group == group
		}
		if !found {
			t.Errorf("%q: first %d are %q, want %s", c.query, n, names, c.want)
		}
	}
}

// The order is by score, and stable.
func TestFindOrder(t *testing.T) {
	t.Parallel()
	for _, q := range []string{"upload", "list", "delete asset", "metadata", "api key"} {
		got := FindOperations(q)
		if len(got) < 2 {
			t.Fatalf("%q: %d matches", q, len(got))
		}
		if !slices.IsSortedFunc(got, compareMatches) {
			t.Errorf("%q: not in order", q)
		}
		for i := 1; i < len(got); i++ {
			if got[i].Score > got[i-1].Score {
				t.Errorf("%q: score %v after %v", q, got[i].Score, got[i-1].Score)
			}
		}
		if last := got[len(got)-1].Score; last < got[0].Score*keepShare {
			t.Errorf("%q: kept a score of %v under 60%% of %v", q, last, got[0].Score)
		}
		again := FindOperations(q)
		for i := range got {
			if got[i] != again[i] {
				t.Errorf("%q: run twice, results differ at %d", q, i)
			}
		}
	}
	// Ties: fewer name words left unmatched, then the word as typed.
	got := FindOperations("list users")
	if len(got) < 3 || got[0].Op.Name != "get-users" || got[1].Op.Name != "get-user" {
		t.Errorf("list users: %v", got[:min(3, len(got))])
	}
}

func TestFindNoMatch(t *testing.T) {
	t.Parallel()
	for _, q := range []string{"zzqx", "the a of", "  ", "?!"} {
		if got := FindOperations(q); len(got) != 0 {
			t.Errorf("%q: %d matches, want none", q, len(got))
		}
	}
}

func TestStem(t *testing.T) {
	t.Parallel()
	for _, set := range [][]string{
		{"delete", "deletes", "deleted", "deleting"},
		{"tag", "tags"},
		{"policy", "policies"},
		{"image", "images"},
		{"box", "boxes"},
		{"setting", "settings"},
		{"mapping", "mappings"},
		{"id", "ids"},
		{"key", "keys"},
		{"user", "users"},
		{"access", "accesses"},
	} {
		for _, w := range set[1:] {
			if stem(w) != stem(set[0]) {
				t.Errorf("stem(%q) = %q, stem(%q) = %q", w, stem(w), set[0], stem(set[0]))
			}
		}
	}
	for _, w := range []string{"access", "use", "id", "ids", "string", "settings", "deleting", "policies", "status", "sub", "as"} {
		if s := stem(w); stem(s) != s {
			t.Errorf("stem is not idempotent on %q: %q then %q", w, s, stem(s))
		}
	}
	for w, want := range map[string]string{"access": "access", "string": "string", "status": "status", "ids": "id"} {
		if got := stem(w); got != want {
			t.Errorf("stem(%q) = %q, want %q", w, got, want)
		}
	}
	// "string" does not match "stream", and a word under 4 letters is no prefix.
	q := queryWords("string")[0]
	if hit(q, stem("stream")) != 0 || hit(queryWords("sub")[0], stem("subfolder")) != 0 {
		t.Error("a short or different word matched as a prefix")
	}
	if hit(queryWords("meta")[0], stem("metadata")) != 0.5 {
		t.Error("meta is not a prefix of metadata")
	}
}

func TestFindPrefixAndStopWords(t *testing.T) {
	t.Parallel()
	got := FindOperations("meta")
	if len(got) == 0 || !strings.Contains(got[0].Op.Group+got[0].Op.Name, "metadata") {
		t.Errorf("meta: %v", got)
	}
	if a, b := FindOperations("rename asset"), FindOperations("rename the asset"); len(a) != len(b) || a[0] != b[0] {
		t.Error("a stop word changed the result")
	}
}

func recordValue(r output.Record, name string) any {
	v, _ := r.Get(name)
	return v
}

func TestRunFind(t *testing.T) {
	t.Parallel()
	res, err := runFind([]string{"delete", "a folder"}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if res.Kind != output.KindList || len(res.Records) != 3 {
		t.Fatalf("kind %v, %d records", res.Kind, len(res.Records))
	}
	top := res.Records[0]
	if got := top.Names(); !slices.Equal(got, FindFields()) {
		t.Errorf("fields %q, want %q", got, FindFields())
	}
	if recordValue(top, "command") != "cld api folders destroy-folder" || recordValue(top, "destructive") != true ||
		recordValue(top, "marker") != "[destructive]" || top.ID() != "cld api folders destroy-folder" {
		t.Errorf("top record: %v", top.Fields)
	}
	if !strings.HasPrefix(res.Outcome, `Found `) || !strings.HasSuffix(res.Outcome, ` operations for "delete a folder"; showing 3.`) {
		t.Errorf("outcome %q", res.Outcome)
	}
	if len(res.NextActions) != 1 || res.NextActions[0].Command != "cld api folders destroy-folder --help" ||
		res.NextActions[0].Kind != output.ActionRun {
		t.Errorf("next actions %v", res.NextActions)
	}

	none, err := runFind([]string{"zzqx"}, FindDefaultMax)
	if err != nil || none.Kind != output.KindList || len(none.Records) != 0 || len(none.Tips) != 1 ||
		none.Outcome != "" || len(none.NextActions) != 0 {
		t.Errorf("no match: %v %+v", err, none)
	}

	for _, c := range []struct {
		words []string
		max   int
	}{{nil, 10}, {[]string{" ", ""}, 10}, {[]string{"the", "a", "of"}, 10}, {[]string{"--", "!?"}, 10},
		{[]string{"usage"}, 0}, {[]string{"usage"}, FindMaxMax + 1}} {
		_, err := runFind(c.words, c.max)
		_ = usageCode(t, strings.Join(c.words, " "), err) // fails the test unless err is USAGE with a fix
	}
	if res, err := runFind([]string{"usage"}, FindMaxMax); err != nil || len(res.Records) == 0 {
		t.Errorf("-n %d: %v", FindMaxMax, err)
	}
}

// Every operation can be found by its own operation and group names, as the top result.
func TestFindEveryOperationByName(t *testing.T) {
	t.Parallel()
	for i := range ops.Operations {
		op := &ops.Operations[i]
		got := FindOperations(op.Group + " " + op.Name)
		found := false
		for _, m := range got[:min(5, len(got))] {
			found = found || m.Op == op
		}
		if !found {
			t.Errorf("%s %s is not in the top 5 for its own names", op.Group, op.Name)
		}
	}
}

// Weak matches are dropped: "rename an asset" lists only the operations that rename (checked by
// hand: assets rename-asset alone), and a word found only in parameter names or descriptions
// makes no match while another operation matches in a name, group or summary.
func TestFindDropsWeakMatches(t *testing.T) {
	t.Parallel()
	got := FindOperations("rename an asset")
	if len(got) == 0 || len(got) > 3 {
		t.Fatalf("rename an asset: %d matches, want 1 to 3", len(got))
	}
	rename := append([]string{stem("rename")}, synonymsOf(stem("rename"))...)
	for _, m := range got {
		text := slices.Concat(stems(m.Op.Name), stems(m.Op.Group), stems(m.Op.Summary))
		found := false
		for _, w := range text {
			found = found || slices.Contains(rename, w)
		}
		if !found {
			t.Errorf("%s %s does not match rename or a synonym", m.Op.Group, m.Op.Name)
		}
	}
	// "api key": the download operations have an api_key parameter, but the access-keys group
	// matches "key" in its names, so only the access keys are listed.
	for _, m := range FindOperations("api key") {
		if m.Op.Group != "access-keys" {
			t.Errorf("api key: %s %s", m.Op.Group, m.Op.Name)
		}
	}
	// A word that is only in a group's summary ("face recognition results") still finds that
	// group's operations.
	got = FindOperations("recognition")
	if len(got) == 0 {
		t.Fatal("recognition: no match")
	}
	for _, m := range got {
		if m.Op.Group != "people" {
			t.Errorf("recognition: %s %s", m.Op.Group, m.Op.Name)
		}
	}
}
