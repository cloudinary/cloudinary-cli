package cli

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/apicmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/get"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/initcmd"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/ls"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/search"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/searchfolders"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/upload"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/uploaddir"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/style"
)

// The default table columns of ls, search, upload and search_folders (withDefaultFields): in
// table mode with no --fields these commands show a subset of their fields; --fields names
// any field, --fields all shows every one, and the machine modes always have every field.

// defaultColumnsCmd is one command with default columns, as the tests run it.
type defaultColumnsCmd struct {
	name string
	// args runs the command successfully against the fake API; dir holds exampleDir's files.
	args func(dir string) []string
	// defaults are its default columns; all are its records' fields, in order.
	defaults, all []string
	// hidden is a field not among the defaults, for --fields.
	hidden string
}

func defaultColumnsCmds() []defaultColumnsCmd {
	same := func(args ...string) func(string) []string { return func(string) []string { return args } }
	return []defaultColumnsCmd{
		{"ls", same("ls"), []string{"public_id", "format", "bytes", "created_at", "asset_folder"}, ls.Fields(), "secure_url"},
		{"search", same("search", "cat"), []string{"public_id", "resource_type", "format", "bytes", "created_at"}, search.Fields(), "secure_url"},
		{"upload", func(d string) []string {
			return []string{"upload", filepath.Join(d, "photo.jpg"), filepath.Join(d, "images", "a.jpg"), "--folder", "f"}
		}, []string{"public_id", "format", "bytes", "width", "height", "existing"}, upload.RecordFields(), "file"},
		{"search_folders", same("search_folders", "name:archive"), []string{"path", "created_at"}, searchfolders.Fields(), "external_id"},
	}
}

// tableHeader returns the column names of a table's header row, lower-cased.
func tableHeader(stdout string) []string {
	header, _, _ := strings.Cut(stdout, "\n")
	return strings.Fields(strings.ToLower(header))
}

// TestDefaultColumnsTable: each command's default table has exactly its default columns, in
// order, piped and on a terminal; --fields all is the table of every field (as before this
// change); --fields names a field outside the defaults; the machine modes have every field and
// are the same with --fields all.
func TestDefaultColumnsTable(t *testing.T) {
	t.Parallel()
	dir := exampleDir(t)
	for _, c := range defaultColumnsCmds() {
		args := c.args(dir)
		for terminals := 0; terminals < 8; terminals++ {
			got, _ := taskRun(t, nil, terminals, nil, nil, args...)
			got = unstyled(got)
			if h := tableHeader(got.stdout); got.code != 0 || !slices.Equal(h, c.defaults) {
				t.Errorf("%s (terminals %03b): exit %d, columns %q, want %q", c.name, terminals, got.code, h, c.defaults)
			}
		}

		all, _ := taskRun(t, nil, 0, nil, nil, append(args, "--fields", "all")...)
		named, _ := taskRun(t, nil, 0, nil, nil, append(args, "--fields", strings.Join(c.all, ","))...)
		if all.code != 0 || all.stdout != named.stdout || !slices.Equal(tableHeader(all.stdout), c.all) {
			t.Errorf("%s --fields all: exit %d, columns %q, want %q\n got %q\nwant %q", c.name, all.code,
				tableHeader(all.stdout), c.all, all.stdout, named.stdout)
		}

		pick := []string{c.defaults[0], c.hidden}
		got, _ := taskRun(t, nil, 0, nil, nil, append(args, "--fields", strings.Join(pick, ","))...)
		if got.code != 0 || !slices.Equal(tableHeader(got.stdout), pick) {
			t.Errorf("%s --fields %v: exit %d, columns %q", c.name, pick, got.code, tableHeader(got.stdout))
		}

		for _, mode := range [][]string{{"--json"}, {"--ndjson"}, {"--jq", "."}} {
			plain, _ := taskRun(t, nil, 0, nil, nil, append(args, mode...)...)
			withAll, _ := taskRun(t, nil, 0, nil, nil, append(append(args, mode...), "--fields", "all")...)
			if plain.code != 0 || plain.stdout == "" || withAll.stdout != plain.stdout {
				t.Errorf("%s %v: --fields all changed stdout\n got %q\nwant %q", c.name, mode, withAll.stdout, plain.stdout)
			}
		}
		// -q and -0 take no --fields, all included: the same USAGE as for a field name.
		for _, mode := range []string{"-q", "-0"} {
			withAll, _ := taskRun(t, nil, 0, nil, nil, append(args, mode, "--fields", "all")...)
			withName, _ := taskRun(t, nil, 0, nil, nil, append(args, mode, "--fields", c.defaults[0])...)
			if withAll.code != 2 || withAll != withName {
				t.Errorf("%s %s --fields all: %v, want %v", c.name, mode, withAll, withName)
			}
		}
		js, _ := taskRun(t, nil, 0, nil, nil, append(args, "--json")...)
		var recs []map[string]any
		if err := json.Unmarshal([]byte(js.stdout), &recs); err != nil || len(recs) == 0 {
			t.Fatalf("%s --json: %v %q", c.name, err, js.stdout)
		}
		for _, f := range c.all {
			if _, ok := recs[0][f]; !ok {
				t.Errorf("%s --json: no %s in %v", c.name, f, recs[0])
			}
		}
	}
}

// TestDefaultColumnsBatchAndExtras: upload's batch outcomes keep id, ok and error before the
// default columns; search's -f fields follow its default columns; a result of another shape
// (search_folders -d, search -u) is shown whole, and with --fields all as with --fields url.
func TestDefaultColumnsBatchAndExtras(t *testing.T) {
	t.Parallel()
	dir := exampleDir(t)
	failA := func(req *http.Request) (*http.Response, error) {
		if _, file := fakeParams(req); file == "a.jpg" {
			return jsonResponse(req, 400, `{"error":{"message":"Invalid image file"}}`), nil
		}
		return fakeCloudinary(req)
	}
	got, _ := taskRun(t, nil, 0, nil, failA, "upload", filepath.Join(dir, "photo.jpg"), filepath.Join(dir, "images", "a.jpg"))
	want := []string{"id", "ok", "error", "public_id", "format", "bytes", "width", "height", "existing"}
	if h := tableHeader(got.stdout); got.code != 11 || !slices.Equal(h, want) {
		t.Errorf("upload with a failed file: exit %d, columns %q, want %q", got.code, h, want)
	}

	got, _ = taskRun(t, nil, 0, nil, nil, "search", "cat", "-f", "tags")
	want = []string{"public_id", "resource_type", "format", "bytes", "created_at", "tags"}
	if h := tableHeader(got.stdout); got.code != 0 || !slices.Equal(h, want) {
		t.Errorf("search -f tags: exit %d, columns %q, want %q", got.code, h, want)
	}

	for _, args := range [][]string{{"search_folders", "-d"}, {"search", "tags:hero", "-u"}, {"upload_dir", dir, "-d"}} {
		got, _ = taskRun(t, nil, 0, nil, nil, args...)
		withURL, _ := taskRun(t, nil, 0, nil, nil, append(slices.Clone(args), "--fields", "url")...)
		withAll, _ := taskRun(t, nil, 0, nil, nil, append(slices.Clone(args), "--fields", "all")...)
		if got.code != 0 || !strings.HasPrefix(got.stdout, "http") || withAll != withURL || !strings.HasPrefix(withAll.stdout, "url: ") {
			t.Errorf("%q: exit %d, stdout %q; with --fields all %q, with --fields url %q", args, got.code, got.stdout,
				withAll.stdout, withURL.stdout)
		}
	}
}

// TestDefaultColumnsUnchangedElsewhere: get shows the asset's fields up to secure_url, then
// display_name, tags, context and metadata when the asset has them, and --fields all every
// field; a command with no default columns shows every field, and --fields all does not change
// it.
func TestDefaultColumnsUnchangedElsewhere(t *testing.T) {
	t.Parallel()
	names := func(stdout string) []string {
		var out []string
		for _, line := range strings.Split(strings.TrimSuffix(stdout, "\n"), "\n") {
			name, _, _ := strings.Cut(line, ": ")
			out = append(out, name)
		}
		return out
	}
	got, _ := taskRun(t, nil, 0, nil, nil, "get", "sample")
	want := assets.Fields()[:10] // the fake's asset has no display_name, tags, context or metadata
	if got.code != 0 || !slices.Equal(names(got.stdout), want) {
		t.Errorf("get: exit %d, fields %q, want %q", got.code, names(got.stdout), want)
	}
	withAll, _ := taskRun(t, nil, 0, nil, nil, "get", "sample", "--fields", "all")
	if !slices.Equal(names(withAll.stdout), get.Fields()) {
		t.Errorf("get --fields all: %q, want %q", names(withAll.stdout), get.Fields())
	}

	errs := runArgs([]string{"errors"})
	if h := tableHeader(errs.stdout); errs.code != 0 || !slices.Equal(h, []string{"code", "exit_code", "meaning", "fix"}) {
		t.Errorf("errors: exit %d, columns %q", errs.code, h)
	}
	if all := runArgs([]string{"errors", "--fields", "all"}); all != errs {
		t.Errorf("errors --fields all: %q, want %q", all.stdout, errs.stdout)
	}
}

// TestFieldsAllAlone: all with any other name, before or after it, is USAGE with a fix, and
// nothing is sent.
func TestFieldsAllAlone(t *testing.T) {
	t.Parallel()
	for _, fields := range []string{"all,public_id", "public_id,all", "all,all", " all ,format"} {
		for _, args := range [][]string{{"ls"}, {"errors"}, {"api", "usage", "get-usage"}} {
			got, api := taskRun(t, nil, 0, nil, nil, append(args, "--fields", fields, "--json")...)
			s, err := lastSummary(got.stderr, false)
			if got.code != 2 || got.stdout != "" || len(api.requests()) != 0 || err != nil || s.Error.Code != "USAGE" ||
				!strings.Contains(s.Error.Message, "--fields all") || !strings.Contains(s.Error.Fix, "--fields all alone") {
				t.Errorf("%q --fields %q: exit %d, %d requests, stderr %q", args, fields, got.code, len(api.requests()), got.stderr)
			}
		}
	}
}

// TestFieldsAllLenient: on a command whose fields are lenient (api, admin, uploader) or
// decided at run time (config, upload_dir, search_folders), --fields all means every field the
// data has: stdout is what it is with no --fields, in table mode and with --json, and no
// warning names a field called all.
func TestFieldsAllLenient(t *testing.T) {
	t.Parallel()
	dir := exampleDir(t)
	for _, args := range [][]string{
		{"api", "usage", "get-usage"},
		{"api", "assets", "list-images"},
		{"admin", "resources", "max_results=2"},
		{"uploader", "explicit", "sample", "type=upload"},
		// upload_dir has default columns since it gained asset_folder; --json is checked below.
	} {
		for _, mode := range [][]string{nil, {"--json"}} {
			line := append(slices.Clone(args), mode...)
			plain, _ := taskRun(t, nil, 0, nil, nil, line...)
			withAll, _ := taskRun(t, nil, 0, nil, nil, append(slices.Clone(line), "--fields", "all")...)
			if plain.code != 0 || withAll.code != 0 || withAll.stdout != plain.stdout || strings.Contains(withAll.stderr, "Field all") {
				t.Errorf("%q --fields all: exit %d (%d without)\n got %q\nwant %q\nstderr %q", line, withAll.code, plain.code,
					withAll.stdout, plain.stdout, withAll.stderr)
			}
		}
	}

	// upload_dir: --fields all is the --json output's fields, whatever the default columns.
	line := []string{"upload_dir", filepath.Join(dir, "images"), "--json"}
	plain, _ := taskRun(t, nil, 0, nil, nil, line...)
	withAll, _ := taskRun(t, nil, 0, nil, nil, append(slices.Clone(line), "--fields", "all")...)
	if plain.code != 0 || withAll.code != 0 || withAll.stdout != plain.stdout {
		t.Errorf("%q --fields all: %q, want %q", line, withAll.stdout, plain.stdout)
	}

	h := newCfgHome(t)
	h.write(cfgFile)
	for _, args := range [][]string{{"config", "-ls"}, {"config", "-s", "proxy"}} {
		plain, _ := h.run(cfgOpts{}, args...)
		withAll, _ := h.run(cfgOpts{}, append(slices.Clone(args), "--fields", "all")...)
		if plain.code != 0 || withAll != plain {
			t.Errorf("%q --fields all: %v, want %v", args, withAll, plain)
		}
	}
}

// TestDefaultFieldsDeclared: every command's default columns are among the fields of its
// records, in their order, hold the command's ID field and name no field twice; exactly the
// four commands have them; and no command declares a field named all, the --fields keyword.
func TestDefaultFieldsDeclared(t *testing.T) {
	t.Parallel()
	ids := map[string]string{"ls": assets.IDField, "search": assets.IDField, "upload": assets.IDField,
		"search_folders": searchfolders.FieldPath, "init": initcmd.FieldName, apicmd.FindUse: "command",
		uploaddir.Name: "id", "receive": "handle"}
	seen := map[string]bool{}
	walkCommands(commandTree(), func(cmd *cobra.Command) {
		if slices.Contains(declaredFields(cmd), fieldsAllName) || slices.Contains(recordFields(cmd), fieldsAllName) {
			t.Errorf("%s declares a field named %q", cmd.CommandPath(), fieldsAllName)
		}
		defaults := defaultFields(cmd)
		if len(defaults) == 0 {
			return
		}
		seen[cmd.Name()] = true
		id, ok := ids[cmd.Name()]
		if !ok || !slices.Contains(defaults, id) {
			t.Errorf("%s: default columns %q lack the ID %q", cmd.CommandPath(), defaults, id)
		}
		record, declared := recordFields(cmd), declaredFields(cmd)
		last := -1
		for _, d := range defaults {
			i := slices.Index(record, d)
			if i < 0 || !slices.Contains(declared, d) {
				t.Errorf("%s: default column %q is not a declared field of its records %q", cmd.CommandPath(), d, record)
			}
			if i <= last {
				t.Errorf("%s: default column %q is out of declared order or repeated", cmd.CommandPath(), d)
			}
			last = i
		}
	})
	if len(seen) != len(ids) {
		t.Errorf("commands with default columns: %v, want %v", seen, ids)
	}
}

// TestDefaultColumnsHelp: the help of each command with default columns lists them and the
// other fields of its records, and --fields all; no other command's help has the lines.
func TestDefaultColumnsHelp(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"ls":             "Columns: public_id, format, bytes, created_at, asset_folder\nMore with --fields: resource_type, type, width, height, secure_url, display_name, asset_id\n(or --fields all)\n",
		"search":         "Columns: public_id, resource_type, format, bytes, created_at\nMore with --fields: type, width, height, asset_folder, secure_url, display_name, asset_id, url\n(or --fields all)\n",
		"upload":         "Columns: public_id, format, bytes, width, height, existing\nMore with --fields: resource_type, type, created_at, asset_folder, secure_url, display_name,\nasset_id, access_control, file, wait, batch_id, eager, unrecognised (or --fields all)\n",
		"search_folders": "Columns: path, created_at\nMore with --fields: name, external_id (or --fields all)\n",
		// A dry run's table adds asset_folder; a run that uploads keeps these columns.
		"upload_dir": "Columns: id, ok, error, action, public_id, bytes\nMore with --fields: asset_folder (or --fields all)\n",
	}
	for name, lines := range want {
		got := runArgs([]string{name, "--help"})
		if got.code != 0 || !strings.Contains(got.stdout, "\n\n"+lines+"\n") {
			t.Errorf("%s --help has no %q:\n%s", name, lines, got.stdout)
		}
		for _, line := range strings.Split(got.stdout, "\n") {
			if n := utf8.RuneCountInString(line); n > helpProseWidth && !strings.HasPrefix(line, " ") {
				t.Errorf("%s --help: a prose line of %d columns: %q", name, n, line)
			}
		}
	}
	for _, name := range []string{"get", "tag", "errors"} {
		if got := runArgs([]string{name, "--help"}); strings.Contains(got.stdout, "Columns:") {
			t.Errorf("%s --help lists columns", name)
		}
	}
}

// TestDefaultColumnsWidth: with typical values (a 30-character public ID, an ISO timestamp, a
// 15-character folder) each command's default table is as wide as listed. upload and
// search_folders fit in 80 columns. ls and search are 85 and 83 columns with these values:
// wider than an 80-column terminal by the timestamp's and the long ID's share, so there the
// terminal fit (output.TableForTerminal) shortens a column, keeping the ID whole, and they fit.
func TestDefaultColumnsWidth(t *testing.T) {
	t.Parallel()
	const (
		id      = "products/summer/hero-banner-01" // 30 characters
		folder  = "products/summer"                // 15 characters
		created = "2026-11-18T10:00:00Z"
	)
	asset := map[string]any{"public_id": id, "resource_type": "image", "type": "upload", "format": "jpg",
		"bytes": 482133, "width": 1920, "height": 1080, "created_at": created, "asset_folder": folder,
		"secure_url": "https://res.cloudinary.com/demo/image/upload/v1731000000/" + id + ".jpg",
		"url":        "http://res.cloudinary.com/demo/image/upload/v1731000000/" + id + ".jpg", "existing": false,
		"file": "/home/someone/photos/summer/hero-banner-01.jpg",
		"path": folder, "name": "summer", "external_id": "c0ffee00c0ffee00c0ffee00c0ffee00"}
	for _, c := range []struct {
		cmd   defaultColumnsCmd
		width int
	}{
		{defaultColumnsCmds()[0], 85},
		{defaultColumnsCmds()[1], 83},
		{defaultColumnsCmds()[2], 71},
		{defaultColumnsCmds()[3], 37},
	} {
		idField := assets.IDField
		if c.cmd.name == "search_folders" {
			idField = searchfolders.FieldPath
		}
		rec := func() output.Record {
			fields := make([]output.Field, len(c.cmd.all))
			for i, n := range c.cmd.all {
				fields[i] = output.Field{Name: n, Value: asset[n]}
			}
			return output.NewRecord(idField, fields...)
		}
		res := output.DefaultColumns(output.List(rec(), rec()), c.cmd.defaults, c.cmd.all)
		data, _, err := output.Table(res)
		if err != nil {
			t.Fatal(err)
		}
		widest := 0
		for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
			widest = max(widest, utf8.RuneCountInString(line))
		}
		if widest != c.width {
			t.Errorf("%s: default table is %d columns, want %d:\n%s", c.cmd.name, widest, c.width, data)
		}
		if c.width <= 80 {
			continue
		}
		fit, _, cut, err := output.TableForTerminal(res, output.TerminalTable{
			Profile: style.Profile{Mode: style.Color256, Unicode: true}, Width: 80})
		if err != nil || !cut {
			t.Fatalf("%s on 80 columns: cut %v, %v", c.cmd.name, cut, err)
		}
		for _, line := range strings.Split(strings.TrimSuffix(style.Strip(string(fit)), "\n"), "\n")[1:] {
			if n := utf8.RuneCountInString(line); n > 80 || !strings.HasPrefix(line, id+" ") {
				t.Errorf("%s on 80 columns: a line of %d columns, or the ID cut: %q", c.cmd.name, n, line)
			}
		}
	}
}
