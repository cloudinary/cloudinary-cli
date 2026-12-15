package apicmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/api/ops"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// testBinder records declared fields and examples on the commands, and runs nothing.
func testBinder() Binder {
	return Binder{
		Run: func(*cobra.Command, RunFunc) error { return errors.New("not run in these tests") },
		Fields: func(cmd *cobra.Command, lenient bool, names ...string) {
			if cmd.Annotations == nil {
				cmd.Annotations = map[string]string{}
			}
			cmd.Annotations["test:fields"] = strings.Join(names, ",")
			cmd.Annotations["test:lenient"] = fmt.Sprint(lenient)
		},
		Examples:  func(cmd *cobra.Command, lines ...string) { cmd.Example = strings.Join(lines, "\n") },
		GroupArgs: cobra.NoArgs,
		NoArgs:    cobra.NoArgs,
		ShowHelp:  func(*cobra.Command) {},
	}
}

func usageCode(t *testing.T, where string, err error) *clierr.Error {
	t.Helper()
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Usage || e.Fix == "" {
		t.Fatalf("%s: err = %v, want USAGE with a fix", where, err)
	}
	return e
}

func TestNormalizeFlag(t *testing.T) {
	for in, want := range map[string]string{
		"max_results": "max-results", "max-results": "max-results", "maxResults": "max-results",
		"X-Unique-Upload-Id": "x-unique-upload-id", "jobId": "job-id", "dry_run": "dry-run",
		"public_id": "public-id", "a__b": "a-b", "trailing_": "trailing", "v2Name": "v2-name", "": "",
	} {
		if got := NormalizeFlag(in); got != want {
			t.Errorf("NormalizeFlag(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestFlagNames lists every parameter whose flag would take a reserved name, with the name it
// gets instead, and checks that no operation has two flags of one name and that no parameter
// flag is a global flag or one of the operation's own.
func TestFlagNames(t *testing.T) {
	var renamed []string
	for i := range ops.Operations {
		op := &ops.Operations[i]
		seen := map[string]bool{}
		for _, n := range localFlags(op) {
			seen[n] = true
		}
		for _, p := range paramFlags(op) {
			if seen[p.flag] || slices.Contains(globalFlags, p.flag) {
				t.Errorf("%s %s: flag --%s is taken twice", op.Group, op.Name, p.flag)
			}
			seen[p.flag] = true
			if p.flag != NormalizeFlag(p.flag) || strings.ContainsAny(p.flag, "_ ") {
				t.Errorf("%s %s: flag --%s is not normalised", op.Group, op.Name, p.flag)
			}
			if strings.HasSuffix(p.flag, paramSuffix) {
				renamed = append(renamed, op.Name+":"+p.Name+"->"+p.flag)
			}
		}
	}
	want := []string{
		"delete-resources-by-public-id:all->all-param",
		"list-images:fields->fields-param",
		"list-raw-files:fields->fields-param",
		"list-resources-by-asset-folder:fields->fields-param",
		"list-resources-by-asset-ids:fields->fields-param",
		"list-resources-by-context:fields->fields-param",
		"list-resources-by-moderation-kind-and-status:fields->fields-param",
		"list-videos:fields->fields-param",
		"get-product-environments:ids->ids-param",
		"search-assets:fields->fields-param",
		"get-users:ids->ids-param",
	}
	if !slices.Equal(renamed, want) {
		t.Errorf("renamed flags:\n got %q\nwant %q", renamed, want)
	}
	flags, ok := OperationFlags("assets", "list-images")
	if !ok || !flags["max-results"] || flags["tags"] || !flags["fields-param"] || flags[flagAll] {
		t.Errorf("OperationFlags(assets, list-images) = %v, %v", flags, ok)
	}
	if _, ok := flags[flagBody]; ok {
		t.Error("list-images, a GET with no body, has --body")
	}
	if f, _ := OperationFlags("search", "search-assets"); !f[flagBody] {
		t.Error("search-assets has no --body")
	}
	if f, _ := OperationFlags("collections", "add-collection-assets"); !f[flagBody] {
		t.Error("an array-body operation has no --body")
	}
	if _, ok := OperationFlags("assets", "nope"); ok {
		t.Error("OperationFlags found an operation that does not exist")
	}
	if f, ok := OperationFlags("asset-metadata", "manage-asset-context"); !ok || !f["public-ids"] {
		t.Errorf("OperationFlags by alias = %v, %v", f, ok)
	}
	if f, _ := OperationFlags("assets", "download-asset"); !f[flagTo] {
		t.Error("a download has no --to")
	}
}

// templateRE turns a path template into a pattern that any filled-in path matches.
func templateRE(path string) *regexp.Regexp {
	parts := regexp.MustCompile(`\{[^}]+\}`).Split(path, -1)
	for i, p := range parts {
		parts[i] = regexp.QuoteMeta(p)
	}
	return regexp.MustCompile("^" + strings.Join(parts, "[^?]+") + "$")
}

// TestEveryOperation walks all the operations: each is reachable by group and name and by
// each alias, has help within budget and an example, declares its fields, and builds, with
// sample values for its required parameters, a request with the table's method and a path
// that fills the table's template.
func TestEveryOperation(t *testing.T) {
	root := BuildAll(testBinder())
	// Under `cld api`: one command per group, and `cld api find`.
	if n := len(root.Commands()); n != len(ops.Groups())+1 {
		t.Fatalf("%d commands, want %d groups and find", n, len(ops.Groups()))
	}
	count := 0
	for i := range ops.Operations {
		op := &ops.Operations[i]
		where := op.Group + " " + op.Name
		for _, name := range append([]string{op.Name}, op.Aliases...) {
			cmd, rest, err := root.Find([]string{op.Group, name})
			if err != nil || len(rest) != 0 || cmd.Annotations[annoOp] != op.Group+"/"+op.Name {
				t.Errorf("%s: `cld api %s %s` does not reach it (%v)", where, op.Group, name, err)
			}
		}
		cmd, _, _ := root.Find([]string{op.Group, op.Name})
		count++
		if cmd.Annotations["test:fields"] == "" {
			t.Errorf("%s declares no fields", where)
		}
		if cmd.Short == "" || cmd.Example == "" || !strings.HasPrefix(cmd.Example, "cld api "+op.Group+" "+op.Name) {
			t.Errorf("%s: summary %q, example %q", where, cmd.Short, cmd.Example)
		}
		if strings.ContainsAny(cmd.Example, `"'\$`+"`<>|;&") {
			t.Errorf("%s: example %q needs shell quoting", where, cmd.Example)
		}
		required := 0
		for _, p := range op.Params {
			if p.Required {
				required++
			}
		}
		text, ok := HelpText(cmd, HelpRequest{})
		budget := required + shownParams + 20
		if lines := strings.Count(text, "\n"); !ok || lines > budget {
			t.Errorf("%s: help is %d lines, budget %d", where, lines, budget)
		}
		if !strings.HasPrefix(text, "Usage:\n  cld api "+op.Group+" "+op.Name+" [flags]\n") ||
			!strings.Contains(text, "HTTP: "+op.Method+" "+op.Path) {
			t.Errorf("%s: help:\n%s", where, text)
		}

		o := newOpCmd(testBinder(), op)
		for _, p := range o.params {
			if !p.Required {
				continue
			}
			v := sampleValue(p.Param)
			if p.Type == ops.TypeBoolean {
				v = "true"
			}
			if err := o.cmd.Flags().Set(p.flag, v); err != nil {
				t.Fatalf("%s: set --%s: %v", where, p.flag, err)
			}
		}
		if op.BodyIsArray {
			if err := o.cmd.Flags().Set(flagBody, "[]"); err != nil {
				t.Fatal(err)
			}
		}
		if op.Binary {
			o.to = "out.bin"
		}
		rc, _, _ := runctx.NewTest("", nil)
		in, err := o.collect(rc, nil)
		if err != nil {
			t.Errorf("%s: minimal flags rejected: %v", where, err)
			continue
		}
		req, done, err := o.request(in, "demo", "acct-1")
		done()
		if err != nil {
			t.Errorf("%s: request: %v", where, err)
			continue
		}
		if req.Method != op.Method || !templateRE(op.Path).MatchString(req.Path) || strings.Contains(req.Path, "{") {
			t.Errorf("%s: request %s %s, want %s %s", where, req.Method, req.Path, op.Method, op.Path)
		}
		if req.Write != op.Write || req.Idempotent == op.Write || (op.Auth == ops.AuthSigned) != (req.Auth == transport.AuthSigned) {
			t.Errorf("%s: write %v, idempotent %v, auth %v", where, req.Write, req.Idempotent, req.Auth)
		}
	}
	if count != 177 {
		t.Errorf("walked %d operations, want %d", count, len(ops.Operations))
	}
}

func TestHelpBudgets(t *testing.T) {
	root := BuildAll(testBinder())
	text, ok := HelpText(root, HelpRequest{})
	if lines := strings.Count(text, "\n"); !ok || lines > APIHelpBudget {
		t.Errorf("cld api help is %d lines, budget %d:\n%s", lines, APIHelpBudget, text)
	}
	for _, g := range ops.Groups() {
		if !strings.Contains(text, "\n  "+g.Name+" ") {
			t.Errorf("cld api help does not list %s", g.Name)
		}
	}
	for _, gc := range root.Commands() {
		text, _ := HelpText(gc, HelpRequest{})
		n := len(ops.InGroup(gc.Name()))
		if lines := strings.Count(text, "\n"); lines > n+GroupHelpExtra {
			t.Errorf("cld api %s help is %d lines, budget %d", gc.Name(), lines, n+GroupHelpExtra)
		}
		for _, op := range ops.InGroup(gc.Name()) {
			line := "\n  " + op.Name + " "
			if !strings.Contains(text, line) {
				t.Errorf("cld api %s does not list %s", gc.Name(), op.Name)
			}
		}
	}
	assets, _, _ := root.Find([]string{"upload"})
	text, _ = HelpText(assets, HelpRequest{})
	for _, want := range []string{"destroy-asset ", "[destructive]\n", "upload ", "[write]\n", "eval-upload-params "} {
		if !strings.Contains(text, want) {
			t.Errorf("upload group help lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "eval-upload-params  Evaluate a dynamic upload-parameter expression [") {
		t.Error("a read is marked as a write")
	}
}

func TestOperationHelpLayers(t *testing.T) {
	root := BuildAll(testBinder())
	cmd, _, _ := root.Find([]string{"upload", "upload"})
	op, _ := operationOf(cmd)
	required, optional := 0, 0
	for _, p := range op.Params {
		if p.Required {
			required++
		} else {
			optional++
		}
	}
	if optional <= shownParams {
		t.Fatalf("upload has %d optional parameters; the test needs more than %d", optional, shownParams)
	}
	text, _ := HelpText(cmd, HelpRequest{})
	if got := strings.Count(text, "\n  --") - len(localFlags(op)); got != required+shownParams { // the operation's own flags
		t.Errorf("default help shows %d parameters, want %d:\n%s", got, required+shownParams, text)
	}
	more := fmt.Sprintf("and %d more: add --all, or a word to search", optional-shownParams)
	if !strings.Contains(text, more) || !strings.Contains(text, "--file path") || !strings.Contains(text, "(required)") {
		t.Errorf("help lacks %q or the required file:\n%s", more, text)
	}
	all, _ := HelpText(cmd, HelpRequest{All: true})
	if got := strings.Count(all, "\n  --") - len(localFlags(op)); got != len(op.Params) || strings.Contains(all, "more: add --all") {
		t.Errorf("--all shows %d parameters, want %d", got, len(op.Params))
	}
	word, _ := HelpText(cmd, HelpRequest{Word: "OVERWRITE"})
	if !strings.Contains(word, `Parameters matching "OVERWRITE":`) || !strings.Contains(word, "--overwrite") || strings.Contains(word, "\n  --file ") {
		t.Errorf("--help OVERWRITE:\n%s", word)
	}
	none, _ := HelpText(cmd, HelpRequest{Word: "zzzz"})
	if !strings.Contains(none, `No parameter matches "zzzz".`) {
		t.Errorf("--help zzzz:\n%s", none)
	}
	keep, describe, ok := HelpFlags(cmd, HelpRequest{})
	if !ok || !keep("--file") || !keep("--"+flagBody) || keep("--"+op.Params[len(op.Params)-1].Name) {
		t.Error("HelpFlags does not follow the text help")
	}
	if d, ok := describe("--file"); !ok || d == "" {
		t.Errorf("HelpFlags describes --file as %q", d)
	}
	if _, ok := describe("--" + flagBody); ok {
		t.Error("HelpFlags describes --body, which is not a parameter")
	}
	if _, _, ok := HelpFlags(root, HelpRequest{}); ok {
		t.Error("HelpFlags answered for cld api")
	}
	dl, _, _ := root.Find([]string{"assets", "download-asset"})
	text, _ = HelpText(dl, HelpRequest{})
	if !strings.Contains(text, "--to path") {
		t.Errorf("download help lacks --to:\n%s", text)
	}
	if _, ok := HelpText(&cobra.Command{Use: "x"}, HelpRequest{}); ok {
		t.Error("HelpText answered for a command not built here")
	}
}

func TestStub(t *testing.T) {
	s := Stub(testBinder())
	if s.Name() != Use || len(s.Commands()) != 0 || s.Short != Short() || !strings.HasPrefix(s.Example, "cld api\n") {
		t.Errorf("stub: %q %q %q", s.Name(), s.Short, s.Example)
	}
	if !strings.Contains(Short(), "(177 operations in 34 groups)") {
		t.Errorf("Short = %q", Short())
	}
	b := Build(testBinder(), "usage")
	for _, g := range b.Commands() {
		if (g.Name() == "usage") != g.HasSubCommands() {
			t.Errorf("Build(usage): group %s has operations: %v", g.Name(), g.HasSubCommands())
		}
	}
}

func TestParse(t *testing.T) {
	pf := func(name string, typ, item ops.Type, enum ...string) paramFlag {
		return paramFlag{Param: ops.Param{Name: name, Type: typ, ItemType: item, Enum: enum}, flag: NormalizeFlag(name)}
	}
	ok := []struct {
		p    paramFlag
		raw  []string
		json string
		text string
	}{
		{pf("n", ops.TypeInteger, 0), []string{" 42 "}, "42", "42"},
		{pf("f", ops.TypeNumber, 0), []string{"1.5"}, "1.5", "1.5"},
		{pf("b", ops.TypeBoolean, 0), []string{"true", "false"}, "false", "false"},
		{pf("o", ops.TypeObject, 0), []string{`{ "a" : [1, 2] }`}, `{"a":[1,2]}`, `{"a":[1,2]}`},
		{pf("s", ops.TypeString, 0, "image", "video"), []string{"video"}, `"video"`, "video"},
		{pf("s", ops.TypeString, 0), []string{"café <&>"}, `"café <&>"`, "café <&>"},
		{pf("l", ops.TypeArray, ops.TypeString), []string{"a, b", "c", ""}, `["a","b","c"]`, ""},
		{pf("l", ops.TypeArray, ops.TypeString), []string{`["x,y","z"]`}, `["x,y","z"]`, ""},
		{pf("l", ops.TypeArray, ops.TypeInteger), []string{"1,2", "[3]"}, `[1,2,3]`, ""},
		{pf("l", ops.TypeArray, ops.TypeObject), []string{`{"a":1,"b":2}`, `[{"c":3}]`}, `[{"a":1,"b":2},{"c":3}]`, ""},
	}
	for _, c := range ok {
		v, err := parse(c.p, c.raw, false)
		if err != nil || string(v.jsonValue()) != c.json || (c.text != "" && v.one.text != c.text) {
			t.Errorf("parse(%s %q) = %s / %q, %v; want %s", c.p.Name, c.raw, v.jsonValue(), v.one.text, err, c.json)
		}
	}
	bad := []struct {
		p   paramFlag
		raw string
	}{
		{pf("n", ops.TypeInteger, 0), "1.5"},
		{pf("f", ops.TypeNumber, 0), "NaN"},
		{pf("b", ops.TypeBoolean, 0), "yes please"},
		{pf("o", ops.TypeObject, 0), "{"},
		{pf("s", ops.TypeString, 0, "image", "video"), "raw"},
		{pf("l", ops.TypeArray, ops.TypeInteger), "1,x"},
		{pf("l", ops.TypeArray, ops.TypeString), "[unclosed"},
		{pf("l", ops.TypeArray, ops.TypeString, "a", "b"), "a,c"},
	}
	for _, c := range bad {
		_, err := parse(c.p, []string{c.raw}, false)
		e := usageCode(t, c.p.Name+" "+c.raw, err)
		if !strings.Contains(e.Message, "--"+c.p.flag) {
			t.Errorf("%q: message %q does not name the flag", c.raw, e.Message)
		}
	}
	_, err := parse(pf("s", ops.TypeString, 0, "image", "video"), []string{"raw"}, false)
	if e := usageCode(t, "enum", err); !strings.Contains(e.Fix, "image, video") || !strings.Contains(e.Fix, "--allow-unknown") {
		t.Errorf("enum fix %q", e.Fix)
	}
	if v, err := parse(pf("s", ops.TypeString, 0, "image"), []string{"raw"}, true); err != nil || v.one.text != "raw" {
		t.Errorf("lenient enum: %v", err)
	}
	if v, _ := parse(pf("s", ops.TypeString, 0), nil, false); v.isSet {
		t.Error("a flag not given is set")
	}
}

func TestIsRemote(t *testing.T) {
	for s, want := range map[string]bool{
		"https://x/y.jpg": true, "s3://b/k": true, "gs://b/k": true, "data:image/png;base64,AA": true,
		"photo.jpg": false, "C:\\x.jpg": false, "./a://b": false, "": false,
	} {
		if got := isRemote(s); got != want {
			t.Errorf("isRemote(%q) = %v", s, got)
		}
	}
}

func TestBodyConversions(t *testing.T) {
	pairs, err := objectPairs([]byte(`{"b":1,"a":"x","l":["p",2],"o":{"k":[1]},"n":null,"t":true,"lo":[{"a":1}]}`))
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	var got []string
	for _, p := range pairs {
		keys = append(keys, p.Key)
		v, ok := formValue(p.Value.(json.RawMessage))
		got = append(got, fmt.Sprintf("%v:%v", ok, v))
	}
	if strings.Join(keys, ",") != "b,a,l,o,n,t,lo" {
		t.Errorf("order %q", keys)
	}
	want := []string{"true:1", "true:x", "true:[p 2]", `true:{"k":[1]}`, "false:<nil>", "true:true", `true:[{"a":1}]`}
	if !slices.Equal(got, want) {
		t.Errorf("form values %q, want %q", got, want)
	}
	for _, bad := range []string{`[1]`, `{"a":}`, `"x"`, `{1:2}`} {
		if _, err := objectPairs([]byte(bad)); err == nil {
			t.Errorf("objectPairs(%s) accepted it", bad)
		}
	}
	for in, want := range map[string]string{"true": "true", "12": "12", "-1.5": "-1.5", `{ "a":1 }`: `{"a":1}`, "[1, 2]": "[1,2]", "plain": `"plain"`, "1x": `"1x"`} {
		if got := string(guessJSON(in)); got != want {
			t.Errorf("guessJSON(%q) = %s, want %s", in, got, want)
		}
	}
}

func TestWithParam(t *testing.T) {
	req := transport.Request{Query: []transport.Pair{{Key: "next_cursor", Value: "old"}, {Key: "max_results", Value: "2"}}}
	got, _ := withParam(req, ops.InQuery, "next_cursor", "new")
	wantQuery := []transport.Pair{{Key: "max_results", Value: "2"}, {Key: "next_cursor", Value: "new"}}
	before := []transport.Pair{{Key: "next_cursor", Value: "old"}, {Key: "max_results", Value: "2"}}
	if !slices.Equal(got.Query, wantQuery) || !slices.Equal(req.Query, before) {
		t.Errorf("query: %v (was %v)", got.Query, req.Query)
	}
	req = transport.Request{JSONBody: []byte(`{"expression":"x","next_cursor":"old","max_results":5}`)}
	got, err := withParam(req, ops.InBody, "next_cursor", "n\"2")
	if err != nil || string(got.JSONBody) != `{"expression":"x","max_results":5,"next_cursor":"n\"2"}` {
		t.Errorf("JSON body: %s, %v", got.JSONBody, err)
	}
	req = transport.Request{Body: []transport.Pair{{Key: "a", Value: "1"}}}
	got, _ = withParam(req, ops.InBody, "cursor", "c")
	if !slices.Equal(got.Body, []transport.Pair{{Key: "a", Value: "1"}, {Key: "cursor", Value: "c"}}) {
		t.Errorf("body: %v", got.Body)
	}
}

func TestFillPath(t *testing.T) {
	params := []paramFlag{{Param: ops.Param{Name: "public_id"}, flag: "public-id"}}
	got, err := fillPath("/v1_1/demo/x/{public_id}", map[string]string{"public_id": "a/b%20c"}, params)
	if err != nil || got != "/v1_1/demo/x/a/b%20c" {
		t.Errorf("fillPath = %q, %v", got, err)
	}
	_, err = fillPath("/x/{public_id}/y", nil, params)
	if e := usageCode(t, "missing", err); !strings.Contains(e.Message, "--public-id") {
		t.Errorf("message %q", e.Message)
	}
}

func TestCommandLine(t *testing.T) {
	op, _ := ops.Find("assets", "list-images")
	o := newOpCmd(testBinder(), op)
	o.sent = []Unknown{{Name: "new_thing", Value: "a b"}}
	for _, kv := range [][2]string{{"max-results", "2"}, {"prefix", "it's here"}, {"tags", "true"}, {"public-ids", "a,b"}, {"next-cursor", "old"}} {
		if err := o.cmd.Flags().Set(kv[0], kv[1]); err != nil {
			t.Fatal(err)
		}
	}
	got, ok := o.commandLine("linux", "next-cursor", "c/1+2")
	want := `cld api assets list-images --max-results 2 --prefix 'it'\''s here' --tags --public-ids a,b --new_thing='a b' --next-cursor c/1+2`
	if got != want || !ok {
		t.Errorf("commandLine:\n got %s %v\nwant %s", got, ok, want)
	}
	// On Windows the value with a ' (or a space) cannot be written for every shell: no command.
	if got, ok := o.commandLine("windows", "next-cursor", "c/1+2"); got != "" || ok {
		t.Errorf("windows, a value with ': %q %v", got, ok)
	}
	w := newOpCmd(testBinder(), op)
	w.sent = []Unknown{{Name: "new_thing", Value: "a,b"}}
	for _, kv := range [][2]string{{"max-results", "2"}, {"prefix", "here"}, {"tags", "true"}, {"public-ids", "a,b"}} {
		if err := w.cmd.Flags().Set(kv[0], kv[1]); err != nil {
			t.Fatal(err)
		}
	}
	if got, ok := w.commandLine("windows", "next-cursor", "c/1+2"); !ok || got != `cld api assets list-images --max-results 2 --prefix here --tags --public-ids 'a,b' --new_thing='a,b' --next-cursor 'c/1+2'` {
		t.Errorf("windows: %q %v", got, ok)
	}
	dl, _ := ops.Find("assets", "download-asset")
	o = newOpCmd(testBinder(), dl)
	_ = o.cmd.Flags().Set("signature", "topsecretvalue")
	if got, _ := o.commandLine("linux", "x", "1"); strings.Contains(got, "topsecretvalue") || !strings.Contains(got, "--signature ****") {
		t.Errorf("a secret parameter is shown: %s", got)
	}
}

func TestFilePart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "photo.jpg")
	if err := os.WriteFile(path, []byte("12345"), 0o600); err != nil {
		t.Fatal(err)
	}
	part, _, err := filePart(path)
	if err != nil || part.Name != "photo.jpg" || part.Size != 5 {
		t.Fatalf("filePart = %+v, %v", part, err)
	}
	_ = part.Reader.(*os.File).Close()
	for _, bad := range []string{filepath.Join(dir, "missing.jpg"), dir} {
		_, _, err := filePart(bad)
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.IO || e.Fix == "" {
			t.Errorf("filePart(%q) = %v, want IO", bad, err)
		}
	}
	if part, pair, err := filePart("https://x/y.jpg"); part != nil || err != nil || pair.Value != "https://x/y.jpg" {
		t.Errorf("remote: %v %v %v", part, pair, err)
	}
}

func TestDeclared(t *testing.T) {
	n := 0
	for i := range ops.Operations {
		op := &ops.Operations[i]
		d := declared(op)
		if len(op.ResponseFields) == 0 && !op.Binary {
			n++
			if !slices.Equal(d, []string{placeholderField}) && !slices.Equal(d, []string{op.IDField}) {
				t.Errorf("%s: declared %q", op.Name, d)
			}
		}
	}
	if n != 9 {
		t.Errorf("%d operations declare a placeholder field, want 9", n)
	}
}

// A parameter the table marks secret is sent unchanged but described as **** in a dry run,
// wherever it goes; an unknown parameter is never secret.
func TestSecretParameters(t *testing.T) {
	op := &ops.Operation{
		ID: "synthetic", Group: "test", Name: "secret-op", Method: "POST", Path: "/v1_1/{cloud_name}/thing",
		Params: []ops.Param{
			{Name: "token", In: ops.InQuery, Type: ops.TypeString, Secret: true},
			{Name: "X-Key", In: ops.InHeader, Type: ops.TypeString, Secret: true},
			{Name: "password", In: ops.InBody, Type: ops.TypeString, Secret: true},
			{Name: "plain", In: ops.InBody, Type: ops.TypeString},
		},
		Encoding: ops.EncJSON, Write: true,
	}
	o := newOpCmd(testBinder(), op)
	for flag, v := range map[string]string{"token": "q-secret-value", "x-key": "h-secret-value", "password": "b-secret-value", "plain": "shown"} {
		if err := o.cmd.Flags().Set(flag, v); err != nil {
			t.Fatal(err)
		}
	}
	rc, _, _ := runctx.NewTest("", nil)
	in, err := o.collect(rc, []Unknown{{Name: "extra", Value: "visible"}})
	if err != nil {
		t.Fatal(err)
	}
	req, done, err := o.request(in, "demo", "")
	done()
	if err != nil {
		t.Fatal(err)
	}
	secret := map[string]bool{}
	for _, p := range append(append(slices.Clone(req.Query), req.Headers...), req.Body...) {
		secret[p.Key] = p.Secret
	}
	if !secret["token"] || !secret["X-Key"] || !secret["password"] || secret["plain"] || secret["extra"] {
		t.Errorf("secret marks %v", secret)
	}
	cl := &transport.Client{DryRun: true, HTTP: nil}
	resp, err := cl.Do(context.Background(), req)
	if err != nil || !resp.DryRun {
		t.Fatalf("dry run: %v", err)
	}
	desc := string(resp.Body)
	for _, v := range []string{"q-secret-value", "h-secret-value", "b-secret-value"} {
		if strings.Contains(desc, v) {
			t.Errorf("dry run shows %q: %s", v, desc)
		}
	}
	if strings.Count(desc, "****") < 3 || !strings.Contains(desc, `"plain":"shown"`) || !strings.Contains(desc, `"extra":"visible"`) {
		t.Errorf("dry run: %s", desc)
	}
}

func TestNearCLIFlag(t *testing.T) {
	for name, want := range map[string]string{
		"dry": "dry-run", "dr": "dry-run", "dry-run-only": "dry-run", "ye": "yes", "n": "ndjson",
		"quite": "quiet", "josn": "json", "dry-rn": "dry-run", "alow-unknown": "allow-unknown", "t": "timeout",
	} {
		if got, ok := nearCLIFlag(name); !ok || got != want {
			t.Errorf("nearCLIFlag(%q) = %q, %v; want %q", name, got, ok, want)
		}
	}
	for _, name := range []string{"brand-new-thing", "colour", "zzzzzz", "notify-me", "topic"} {
		if got, ok := nearCLIFlag(name); ok {
			t.Errorf("nearCLIFlag(%q) = %q; want none", name, got)
		}
	}
}

// `cld api` is raw: its help says it sends what it is given and never asks because of a
// parameter's value, only before an operation marked [destructive]; --dry-run shows the request.
func TestHelpSaysAPIIsRaw(t *testing.T) {
	text, _ := HelpText(BuildAll(testBinder()), HelpRequest{})
	if !strings.Contains(text, "\n"+RawRule+"\n") {
		t.Errorf("cld api help does not carry the rule %q:\n%s", RawRule, text)
	}
	for _, w := range []string{"[destructive]", "--overwrite", "--public-id", "--dry-run", "a read sends nothing"} {
		if !strings.Contains(RawRule, w) {
			t.Errorf("rule does not name %s", w)
		}
	}
	// The rule names every operation that is an exception to "sends what it is given".
	for _, op := range ops.Operations {
		if op.Replaces != nil && !strings.Contains(RawRule, op.Name+" merges") {
			t.Errorf("rule does not name %s, which merges", op.Name)
		}
	}
}

// A positional argument to an operation that takes its values as flags: the fix names the
// required flag with the value when there is one, the required flags when there are several,
// and never echoes a secret's value.
func TestPositionalFix(t *testing.T) {
	op := func(params ...ops.Param) *ops.Operation {
		return &ops.Operation{Group: "upload-presets", Name: "get-upload-preset", Params: params}
	}
	name := ops.Param{Name: "name", In: ops.InPath, Type: ops.TypeString, Required: true}
	other := ops.Param{Name: "max_results", In: ops.InQuery, Type: ops.TypeInteger}
	for _, c := range []struct {
		op   *ops.Operation
		args []string
		want string
	}{
		{op(name, other), []string{"web-uploads"}, "Pass the value as a flag: cld api upload-presets get-upload-preset --name web-uploads"},
		{op(name), []string{"web uploads"}, "Pass the value as a flag: cld api upload-presets get-upload-preset --name 'web uploads'"},
		{op(name), []string{"a", "b"}, "Pass the value as a flag: cld api upload-presets get-upload-preset --name <string>"},
		{op(name, ops.Param{Name: "folder", In: ops.InQuery, Type: ops.TypeString, Required: true}), []string{"a"},
			"This operation takes its values as flags; the required ones are: cld api upload-presets get-upload-preset --name <string> --folder <string>"},
		{op(ops.Param{Name: "api_secret", In: ops.InQuery, Type: ops.TypeString, Required: true}), []string{"s3cr3t"},
			"Pass the value as a flag: cld api upload-presets get-upload-preset --api-secret <string>"},
		{op(other), []string{"x"}, ""},
	} {
		if got := positionalFix("linux", c.op, paramFlags(c.op), c.args); got != c.want {
			t.Errorf("%v: %q, want %q", c.args, got, c.want)
		}
	}
}

// --help --all lists every allowed value; the short form says where they are.
func TestEnumListAll(t *testing.T) {
	var enum []string
	for i := 0; i < 12; i++ {
		enum = append(enum, fmt.Sprintf("v%d", i))
	}
	p := ops.Param{Name: "type", Help: "The type.", Enum: enum}
	if got := flagUsage(p, false); got != "The type. One of: v0, v1, v2, v3, v4, v5, v6, v7 and 4 more (--help --all lists them)." {
		t.Errorf("short: %q", got)
	}
	if got := flagUsage(p, true); got != "The type. One of: "+strings.Join(enum, ", ")+"." {
		t.Errorf("all: %q", got)
	}
}

// A switch that defaults to true, or that the API reads as true, false or absent,
// shows as --name[=false] in help; any other switch as --name.
func TestTakesFalse(t *testing.T) {
	for _, c := range []struct {
		p    ops.Param
		want bool
	}{
		{ops.Param{Name: "named", In: ops.InQuery, Type: ops.TypeBoolean, Help: "Whether to return only named (`true`) or unnamed (`false`) transformations."}, true},
		{ops.Param{Name: "enabled", In: ops.InQuery, Type: ops.TypeBoolean, Help: "Whether to only return enabled ones (true) or disabled ones (false)."}, true},
		{ops.Param{Name: "enabled", In: ops.InBody, Type: ops.TypeBoolean, Default: "true"}, true},
		{ops.Param{Name: "tags", In: ops.InQuery, Type: ops.TypeBoolean, Help: "Whether to include the list of tag names."}, false},
		{ops.Param{Name: "force", In: ops.InQuery, Type: ops.TypeBoolean, Help: "Determines whether the role should be deleted when it has associated principals."}, false},
		{ops.Param{Name: "named", In: ops.InBody, Type: ops.TypeBoolean, Help: "Only named (`true`) or unnamed (`false`)."}, false},
		{ops.Param{Name: "mode", In: ops.InQuery, Type: ops.TypeString, Default: "true"}, false},
	} {
		if got := takesFalse(c.p); got != c.want {
			t.Errorf("takesFalse(%s %q) = %v", c.p.Name, c.p.Help, got)
		}
	}
	op, _ := ops.Find("transformations", "list-transformations")
	root := BuildAll(testBinder())
	cmd, _, _ := root.Find([]string{op.Group, op.Name})
	if text, _ := HelpText(cmd, HelpRequest{}); !strings.Contains(text, "\n  --named[=false] ") {
		t.Errorf("list-transformations help:\n%s", text)
	}
}
