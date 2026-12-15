package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/compat"
)

// Which old methods ask before they run. The rule is
// compat.ConfirmReason: a DELETE request, a method that deletes with a POST, a true overwrite on
// an Upload API call, or a destructive operation other than the reversible tag, context and
// metadata writes. This table classifies every method of the frozen table, one by one:
//
//   - read: never changes anything; never asks.
//   - write: changes data that can be put back or adds data; does not ask, unless a request of
//     that command line is a DELETE (call_metadata_rules_api delete) or, for an Upload API call,
//     it sends a true overwrite (upload, rename, explicit, ...).
//   - destructive: deletes data whatever the parameters; always asks.
//   - unmapped: not sent at all (USAGE).
//
// TestCompatConfirmEveryMethod fails when a method of the table is not in this map.
var methodClass = map[string]struct{ class, why string }{
	// admin
	"admin ack_notifications":                  {"write", "marks notifications as read"},
	"admin add_metadata_field":                 {"write", "creates a metadata field"},
	"admin add_metadata_rule":                  {"write", "creates a metadata rule"},
	"admin add_related_assets":                 {"write", "adds relations"},
	"admin add_related_assets_by_asset_ids":    {"write", "adds relations"},
	"admin analyze":                            {"read", "analyses an asset; stores nothing"},
	"admin call_metadata_rules_api":            {"write", "any verb; asks when it is DELETE"},
	"admin config":                             {"read", "GET the product environment's settings"},
	"admin create_folder":                      {"write", "creates a folder"},
	"admin create_streaming_profile":           {"write", "creates a profile"},
	"admin create_transformation":              {"write", "creates a named transformation"},
	"admin create_trigger":                     {"write", "creates a webhook trigger"},
	"admin create_upload_mapping":              {"write", "creates a mapping"},
	"admin create_upload_preset":               {"write", "creates a preset; its overwrite is a preset setting"},
	"admin delete_all_resources":               {"destructive", "DELETE every asset of a type (old bulk delete)"},
	"admin delete_backed_up_assets":            {"destructive", "DELETE backup versions"},
	"admin delete_datasource_entries":          {"destructive", "DELETE datasource entries"},
	"admin delete_derived_by_transformation":   {"destructive", "DELETE derived assets"},
	"admin delete_derived_resources":           {"destructive", "DELETE derived assets"},
	"admin delete_folder":                      {"destructive", "DELETE a folder"},
	"admin delete_metadata_field":              {"destructive", "DELETE a metadata field"},
	"admin delete_metadata_rule":               {"destructive", "DELETE a metadata rule"},
	"admin delete_related_assets":              {"destructive", "DELETE relations"},
	"admin delete_related_assets_by_asset_ids": {"destructive", "DELETE relations"},
	"admin delete_resources":                   {"destructive", "DELETE assets"},
	"admin delete_resources_by_asset_ids":      {"destructive", "DELETE assets"},
	"admin delete_resources_by_prefix":         {"destructive", "DELETE assets by prefix (old bulk delete)"},
	"admin delete_resources_by_tag":            {"destructive", "DELETE assets by tag (old bulk delete)"},
	"admin delete_streaming_profile":           {"destructive", "DELETE a profile"},
	"admin delete_transformation":              {"destructive", "DELETE a named transformation"},
	"admin delete_trigger":                     {"destructive", "DELETE a trigger"},
	"admin delete_upload_mapping":              {"destructive", "DELETE a mapping"},
	"admin delete_upload_preset":               {"destructive", "DELETE a preset"},
	"admin get_streaming_profile":              {"read", "GET"},
	"admin list_metadata_fields":               {"read", "GET"},
	"admin list_metadata_rules":                {"read", "GET"},
	"admin list_streaming_profiles":            {"read", "GET"},
	"admin metadata_field_by_field_id":         {"read", "GET"},
	"admin notifications":                      {"read", "GET"},
	"admin ping":                               {"read", "GET"},
	"admin publish_by_ids":                     {"write", "changes access mode; reversible"},
	"admin publish_by_prefix":                  {"write", "changes access mode; reversible"},
	"admin publish_by_tag":                     {"write", "changes access mode; reversible"},
	"admin rename_folder":                      {"write", "PUT a new folder name; reversible"},
	"admin reorder_metadata_field_datasource":  {"write", "reorders; reversible"},
	"admin reorder_metadata_fields":            {"write", "reorders; reversible"},
	"admin resource":                           {"read", "GET"},
	"admin resource_by_asset_id":               {"read", "GET"},
	"admin resource_types":                     {"read", "GET"},
	"admin resources":                          {"read", "GET"},
	"admin resources_by_asset_folder":          {"read", "GET"},
	"admin resources_by_asset_ids":             {"read", "GET"},
	"admin resources_by_context":               {"read", "GET"},
	"admin resources_by_ids":                   {"read", "GET"},
	"admin resources_by_moderation":            {"read", "GET"},
	"admin resources_by_tag":                   {"read", "GET"},
	"admin restore":                            {"write", "restores deleted assets"},
	"admin restore_by_asset_ids":               {"write", "restores deleted assets"},
	"admin restore_metadata_field_datasource":  {"write", "restores datasource entries"},
	"admin root_folders":                       {"read", "GET"},
	"admin subfolders":                         {"read", "GET"},
	"admin tags":                               {"read", "GET"},
	"admin test_trigger":                       {"write", "sends a test notification"},
	"admin transformation":                     {"read", "GET"},
	"admin transformations":                    {"read", "GET"},
	"admin triggers":                           {"read", "GET"},
	"admin update":                             {"write", "updates an asset's attributes"},
	"admin update_metadata_field":              {"write", "PUT field settings"},
	"admin update_metadata_field_datasource":   {"write", "PUT datasource entries"},
	"admin update_metadata_rule":               {"write", "PUT a rule"},
	"admin update_streaming_profile":           {"write", "PUT a profile"},
	"admin update_transformation":              {"write", "PUT transformation settings"},
	"admin update_trigger":                     {"write", "PUT a trigger"},
	"admin update_upload_mapping":              {"write", "PUT a mapping"},
	"admin update_upload_preset":               {"write", "PUT preset settings"},
	"admin upload_mapping":                     {"read", "GET"},
	"admin upload_mappings":                    {"read", "GET"},
	"admin upload_preset":                      {"read", "GET"},
	"admin upload_presets":                     {"read", "GET"},
	"admin usage":                              {"read", "GET"},
	"admin visual_search":                      {"read", "POST that only searches"},
	// uploader
	"uploader add_context":               {"write", "adds context; reversible, as cld tag"},
	"uploader add_tag":                   {"write", "adds a tag; reversible, as cld tag add"},
	"uploader create_archive":            {"write", "creates an archive"},
	"uploader create_slideshow":          {"write", "creates a video; asks with a true overwrite"},
	"uploader create_zip":                {"write", "creates an archive"},
	"uploader destroy":                   {"destructive", "deletes an asset (POST)"},
	"uploader download_generated_sprite": {"unmapped", "signs a URL locally"},
	"uploader download_multi":            {"unmapped", "signs a URL locally"},
	"uploader explicit":                  {"write", "updates or adds derived assets; asks with a true overwrite"},
	"uploader explode":                   {"write", "creates derived pages"},
	"uploader generate_sprite":           {"write", "creates a sprite"},
	"uploader multi":                     {"write", "creates an animated image or PDF"},
	"uploader remove_all_context":        {"destructive", "wipes every context value of the assets (POST)"},
	"uploader remove_all_tags":           {"destructive", "wipes every tag of the assets (POST)"},
	"uploader remove_tag":                {"write", "removes one tag; reversible, as cld tag rm"},
	"uploader rename":                    {"write", "renames; asks with a true overwrite"},
	"uploader replace_tag":               {"write", "sets one tag; does not ask, as decided"},
	"uploader text":                      {"write", "creates a text image"},
	"uploader unsigned_upload":           {"write", "uploads; asks with a true overwrite"},
	"uploader update_metadata":           {"write", "sets structured metadata; reversible"},
	"uploader upload":                    {"write", "uploads; asks with a true overwrite"},
	"uploader upload_large":              {"write", "uploads in parts; asks with a true overwrite"},

	// collections
	"collections add_collection_assets":         {"write", "adds assets to a collection"},
	"collections collection":                    {"read", "GET a collection"},
	"collections collection_assets":             {"read", "GET a collection's assets"},
	"collections collection_public_page":        {"read", "GET a public page"},
	"collections collection_public_pages":       {"read", "GET the public pages"},
	"collections collections":                   {"read", "GET the collections"},
	"collections create_collection":             {"write", "creates a collection"},
	"collections create_collection_public_page": {"write", "publishes a page"},
	"collections delete_collection":             {"destructive", "DELETE a collection"},
	"collections delete_collection_public_page": {"destructive", "DELETE a public page"},
	"collections remove_collection_assets":      {"destructive", "DELETE assets from a collection"},
	"collections update_collection":             {"write", "updates a collection"},
	"collections update_collection_public_page": {"write", "updates a public page"},

	// provisioning
	"provisioning access_keys":            {"read", "GET access keys"},
	"provisioning add_user_to_group":      {"write", "adds a user to a group"},
	"provisioning create_agent_account":   {"unmapped", "no equivalent; signs up an account"},
	"provisioning create_cloud":           {"unmapped", "cld init --claimable instead"},
	"provisioning create_sub_account":     {"write", "creates a product environment"},
	"provisioning create_user":            {"write", "creates a user"},
	"provisioning create_user_group":      {"write", "creates a user group"},
	"provisioning delete_access_key":      {"destructive", "DELETE an access key"},
	"provisioning delete_sub_account":     {"destructive", "DELETE a product environment"},
	"provisioning delete_user":            {"destructive", "DELETE a user"},
	"provisioning delete_user_group":      {"destructive", "DELETE a user group"},
	"provisioning generate_access_key":    {"write", "creates an access key"},
	"provisioning remove_user_from_group": {"destructive", "DELETE a user from a group"},
	"provisioning sub_account":            {"read", "GET a product environment"},
	"provisioning sub_accounts":           {"read", "GET the product environments"},
	"provisioning update_access_key":      {"write", "updates an access key"},
	"provisioning update_sub_account":     {"write", "updates a product environment"},
	"provisioning update_user":            {"write", "updates a user"},
	"provisioning update_user_group":      {"write", "renames a user group"},
	"provisioning user":                   {"read", "GET a user"},
	"provisioning user_group":             {"read", "GET a user group"},
	"provisioning user_group_users":       {"read", "GET a group's users"},
	"provisioning user_groups":            {"read", "GET the user groups"},
	"provisioning user_in_user_groups":    {"read", "GET a user's groups"},
	"provisioning users":                  {"read", "GET the users"},
}

// truthyOverwrite reports whether a recorded Upload API body sends overwrite as true.
func truthyOverwrite(rq compatFixtureRq) bool {
	var pairs [][2]string
	if rq.BodyEncoding != "multipart" || json.Unmarshal(rq.Body, &pairs) != nil {
		return false
	}
	for _, p := range pairs {
		if p[0] == "overwrite" && slices.Contains([]string{"1", "true", "True"}, p[1]) {
			return true
		}
	}
	return false
}

// TestCompatConfirmEveryMethod walks the whole method table. Every method is classified above,
// and every mapped method runs at least one recorded command line non-interactively, without -F
// or --yes: a plan with a DELETE, a destructive method, or a true overwrite is refused with
// USAGE and nothing sent; any other plan is sent without asking.
func TestCompatConfirmEveryMethod(t *testing.T) {
	cases := loadCompatFixtures(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "sample.jpg"), bytes.Repeat([]byte("x"), 22), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	env := map[string]string{"CLOUDINARY_URL": "cloudinary://key:secret@demo", "CLOUDINARY_ACCOUNT_URL": "account://pkey:psecret@acct1"}

	// utils sends nothing and asks nothing: it is not classified.
	apiFamilies := []compat.Family{compat.Admin, compat.Uploader, compat.Collections, compat.Provisioning}
	ran := map[string]int{}
	total := 0
	for _, f := range apiFamilies {
		total += len(compat.Methods(f))
		for _, m := range compat.Methods(f) {
			key := string(f) + " " + m.Name
			c, ok := methodClass[key]
			switch {
			case !ok:
				t.Errorf("%s is not classified in methodClass", key)
			case (c.class == "unmapped") == m.Mapped:
				t.Errorf("%s: class %s, mapped %v", key, c.class, m.Mapped)
			}
		}
	}
	if len(methodClass) != total {
		t.Errorf("methodClass has %d entries for a table of %d", len(methodClass), total)
	}

	for _, fc := range cases {
		key := fc.Family + " " + fc.Method
		c := methodClass[key]
		if fc.Family == string(compat.Utils) || fc.ExitCode != 0 || len(fc.Requests) == 0 || c.class == "unmapped" || fc.Method == "upload_large" {
			continue
		}
		var argv []string
		skip := false
		for _, a := range fixtureArgv(fc) {
			switch a {
			case "--yes", "-F", "--force":
				continue
			case "-A":
				skip = true
			}
			argv = append(argv, a)
		}
		if skip {
			continue // -A without -F is refused before anything else (TestCompatAutoPaginate)
		}
		wantAsk := c.class == "destructive"
		for _, rq := range fc.Requests {
			if rq.Method == "DELETE" || (fc.Family == "uploader" && truthyOverwrite(rq)) {
				wantAsk = true
			}
		}
		if c.class == "read" && wantAsk {
			t.Errorf("%s: classified read, but %s sends a DELETE or an overwrite", key, fc.ID)
		}
		rec := &compatRecorder{responses: fc.Responses, fallback: `{"resources":[]}`}
		got, _ := compatRun(t, env, rec.respond, append([]string{"--json"}, argv...)...)
		_ = os.Remove("out.json")
		ran[key]++
		if wantAsk {
			if got.code != 2 || len(rec.seen) != 0 {
				t.Errorf("%s (%s): exit %d, %d requests; want refused with nothing sent", fc.ID, c.class, got.code, len(rec.seen))
				continue
			}
			if e := errorOf(t, got.stderr); e["fix"] != "Pass -F or --yes to confirm." {
				t.Errorf("%s: fix %v", fc.ID, e["fix"])
			}
			continue
		}
		if got.code != 0 || len(rec.seen) != len(fc.Requests) {
			t.Errorf("%s (%s): exit %d, %d requests, stderr %q; want sent without asking", fc.ID, c.class, got.code, len(rec.seen), got.stderr)
		}
	}
	for key, c := range methodClass {
		if c.class != "unmapped" && ran[key] == 0 && key != "uploader upload_large" {
			t.Errorf("%s: no recorded command line ran", key)
		}
	}
}

// IMPORTANT 2: a true overwrite on rename or upload replaces an asset, so it asks; false does
// not. The old upload form routed from cld upload asks too.
func TestCompatOverwriteAsks(t *testing.T) {
	dir := exampleDir(t)
	t.Chdir(dir)
	refused := [][]string{
		{"rename", "a", "b", "overwrite=true"},
		{"uploader", "rename", "a", "b", "overwrite=True"},
		{"uploader", "rename", "a", "b", "-O", "overwrite", "1"},
		{"uploader", "rename", "a", "b", "-o", "overwrite", "true"},
		{"uploader", "upload", "photo.jpg", "overwrite=true"},
		{"upload", "photo.jpg", "overwrite=true"},
		{"uploader", "explicit", "x", "type=upload", "overwrite=true"},
		{"uploader", "remove_all_tags", "a"},
		{"admin", "delete_resources_by_asset_ids", "aid1,aid2"},
		{"delete_resources_by_asset_ids", "aid1"},
		{"admin", "call_metadata_rules_api", "delete", `["rid"]`, "{}"},
	}
	for _, args := range refused {
		got, api := compatRun(t, nil, noRequest(t), append([]string{"--json"}, args...)...)
		if e := wantUsage(t, strings.Join(args, " "), got, api); e["fix"] != "Pass -F or --yes to confirm." {
			t.Errorf("%q: fix %v", args, e["fix"])
		}
		got, api = compatRun(t, nil, answering(200, `{"ok":1}`), append(args, "-F")...)
		if got.code != 0 || len(api.requests()) != 1 {
			t.Errorf("%q -F: exit %d, %d requests, stderr %q", args, got.code, len(api.requests()), got.stderr)
		}
	}
	for _, args := range [][]string{
		{"rename", "a", "b", "overwrite=false"},
		{"uploader", "rename", "a", "b", "invalidate=true"},
		{"uploader", "upload", "photo.jpg", "overwrite=false"},
		{"uploader", "add_tag", "t", "a", "b"},
		{"uploader", "remove_tag", "t", "a"},
		{"uploader", "replace_tag", "t", "a"},
		{"uploader", "add_context", "alt=x", "a"},
		{"uploader", "update_metadata", "f=v", "a"},
		{"admin", "create_upload_preset", "name=p", "overwrite=true"},
	} {
		got, api := compatRun(t, nil, answering(200, `{"ok":1}`), args...)
		if got.code != 0 || len(api.requests()) != 1 {
			t.Errorf("%q: exit %d, %d requests, stderr %q; want sent without asking", args, got.code, len(api.requests()), got.stderr)
		}
	}
}

// Keys that mean a cld flag are refused, naming the flag; nothing is sent.
func TestCompatFlagKeysRefused(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		args []string
		flag string
	}{
		{[]string{"admin", "delete_resources", "a", "dry_run=true", "-F"}, "--dry-run"},
		{[]string{"admin", "resources", "dry-run=1"}, "--dry-run"},
		{[]string{"admin", "resources", "dryrun=true"}, "--dry-run"},
		{[]string{"uploader", "destroy", "a", "yes=true"}, "--yes"},
		{[]string{"uploader", "destroy", "a", "force=true"}, "-F"},
		{[]string{"admin", "resources", "-o", "json", "true"}, "--json"},
		{[]string{"admin", "resources", "-O", "quiet", "true"}, "--quiet"},
		{[]string{"admin", "resources", "no_input=true"}, "--no-input"},
		{[]string{"resources", "DRY_RUN=true"}, "--dry-run"},
	} {
		got, api := compatRun(t, nil, noRequest(t), append([]string{"--json"}, c.args...)...)
		if e := wantUsage(t, strings.Join(c.args, " "), got, api); !strings.Contains(fmt.Sprint(e["fix"]), c.flag) {
			t.Errorf("%q: fix %v, want it to name %s", c.args, e["fix"], c.flag)
		}
	}
	// The first required positional word is the method's, whatever it holds.
	got, api := compatRun(t, nil, answering(200, `{}`), "admin", "resource", "yes=1")
	if got.code != 0 || len(api.requests()) != 1 {
		t.Errorf("positional yes=1: exit %d, stderr %q", got.code, got.stderr)
	}
}

// --save into a folder that does not exist, or a path under a file, is IO before
// anything is sent.
func TestCompatSaveDestinationChecked(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{filepath.Join(dir, "missing", "out.json"), filepath.Join(file, "out.json")} {
		got, api := compatRun(t, nil, noRequest(t), "admin", "ping", "--save", target, "--json")
		if got.code != 10 || len(api.requests()) != 0 {
			t.Errorf("%s: exit %d, %d requests, stderr %q", target, got.code, len(api.requests()), got.stderr)
			continue
		}
		if e := errorOf(t, got.stderr); e["code"] != "IO" || e["fix"] == "" {
			t.Errorf("%s: %v", target, e)
		}
	}
}

// A global value flag with no value after old words is USAGE naming the flag.
func TestCompatGlobalFlagMissingValue(t *testing.T) {
	t.Parallel()
	for _, flag := range []string{"--profile", "--timeout", "--max-wait", "--fields", "--jq", "--referral"} {
		for _, args := range [][]string{{"admin", "resources", flag}, {"resources", flag}} {
			got, api := compatRun(t, nil, noRequest(t), append([]string{"--json"}, args...)...)
			e := wantUsage(t, strings.Join(args, " "), got, api)
			if !strings.Contains(fmt.Sprint(e["message"]), flag) || !strings.Contains(fmt.Sprint(e["fix"]), flag) {
				t.Errorf("%q: %v", args, e)
			}
		}
	}
}

// The old upload form is decided by shape, not by the file system: a word after the
// first that looks like key=value is a parameter, even when a file of that name exists; ./name
// uploads the file.
func TestCompatUploadFormByShape(t *testing.T) {
	dir := exampleDir(t)
	t.Chdir(dir)
	if err := os.WriteFile("tags=a", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, _ := compatRun(t, nil, nil, "upload", "photo.jpg", "tags=a", "--json")
	if !strings.Contains(got.stderr, "Old form detected") {
		t.Errorf("tags=a with a file of that name: not the old form: %q", got.stderr)
	}
	got, _ = compatRun(t, nil, nil, "upload", "photo.jpg", "./tags=a", "--json")
	if got.code != 0 || strings.Contains(got.stderr, "Old form") || !strings.HasPrefix(got.stdout, "[{") {
		t.Errorf("./tags=a: exit %d, stdout %q, stderr %q", got.code, got.stdout, got.stderr)
	}
}
