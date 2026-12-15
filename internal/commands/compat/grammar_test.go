package compat

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
)

func wantUsage(t *testing.T, err error, contains string) {
	t.Helper()
	_ = usageError(t, err, contains)
}

// usageError checks err is USAGE with a fix of its own mentioning contains, and returns it.
func usageError(t *testing.T, err error, contains string) *clierr.Error {
	t.Helper()
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Usage {
		t.Fatalf("error %v, want USAGE", err)
	}
	if e.Fix == "" || e.Fix == clierr.New(clierr.Usage, "").Fix {
		t.Errorf("USAGE %q has no fix of its own: %q", e.Message, e.Fix)
	}
	if contains != "" && !strings.Contains(e.Message+" "+e.Fix, contains) {
		t.Errorf("error %q / %q does not mention %q", e.Message, e.Fix, contains)
	}
	return e
}

// Value typing (utils.py parse_option_value): true/false in either case, then JSON, then the
// string; an integer 0 becomes "0"; null is None.
func TestParseOptionValue(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]any{
		"true": true, "True": true, "false": false, "False": false, "TRUE": "TRUE",
		"5": pyInt("5"), "-0": "0", "0": "0", "1.5": 1.5, "1e2": 100.0, "007": "007",
		`"quoted"`: "quoted", "null": nil, "abc": "abc", "a,b": "a,b", "": "",
		"[1,\"a\"]": []any{pyInt("1"), "a"}, " 7 ": pyInt("7"), "1 2": "1 2", "NaN": "NaN",
		"12345678901234567890": pyInt("12345678901234567890"),
	} {
		if got := parseOptionValue(in); !reflect.DeepEqual(got, want) {
			t.Errorf("parseOptionValue(%q) = %#v, want %#v", in, got, want)
		}
	}
	d, ok := parseOptionValue(`{"b":1,"a":{"c":[true]}}`).(*Dict)
	if !ok || strings.Join(d.Keys(), ",") != "b,a" {
		t.Fatalf("object order lost: %#v", d)
	}
	if got := pyDumps(d, true); got != `{"b":1,"a":{"c":[true]}}` {
		t.Errorf("dumps %s", got)
	}
	if got := pyDumps(dictOf("k", "café", "l", []any{1.0, nil}), false); got != `{"k": "caf\u00e9", "l": [1.0, null]}` {
		t.Errorf("dumps %s", got)
	}
}

// group_params: -o values first, then -O values typed; a repeated key collects a list, a first
// list value is extended, and an -o value followed by an -O list nests it.
func TestGroupParams(t *testing.T) {
	t.Parallel()
	d := groupParams(
		[]KV{{"x", "1"}, {"x", "2"}, {"skip_backup", "false"}, {"tags", "a"}},
		[]KV{{"skip_backup", "true"}, {"n", "5"}, {"tags", `["b","c"]`}, {"l", "[1]"}, {"l", "2"}})
	want := map[string]any{
		"x": []any{"1", "2"}, "skip_backup": []any{"false", true}, "tags": []any{"a", []any{"b", "c"}},
		"n": pyInt("5"), "l": []any{pyInt("1"), pyInt("2")},
	}
	if strings.Join(d.Keys(), ",") != "x,skip_backup,tags,n,l" {
		t.Errorf("order %v", d.Keys())
	}
	for k, v := range want {
		if got := d.Get(k, nil); !reflect.DeepEqual(got, v) {
			t.Errorf("%s = %#v, want %#v", k, got, v)
		}
	}
}

func parseArgs(t *testing.T, f Family, method string, tokens []string, raw []KV) ([]any, *Dict, error) {
	t.Helper()
	m, ok := Lookup(f, method)
	if !ok {
		t.Fatalf("no method %s", method)
	}
	kw := groupParams(raw, nil)
	args, err := parseArgsKwargs(m, tokens, kw)
	return args, kw, err
}

func TestParseArgsKwargs(t *testing.T) {
	t.Parallel()
	// The first Required tokens are positional even when they hold "=".
	args, kw, err := parseArgs(t, Admin, "resource", []string{"public_id=sample", "max_results=2"}, []KV{{"max_results", "1"}})
	if err != nil || !reflect.DeepEqual(args, []any{"public_id=sample"}) || kw.Get("max_results", nil) != pyInt("2") {
		t.Errorf("args %v kwargs %v err %v", args, kw.Keys(), err)
	}
	// A value with "=" splits at the first one only.
	_, kw, _ = parseArgs(t, Admin, "resource", []string{"s", "derived_next_cursor=a=b"}, nil)
	if kw.Get("derived_next_cursor", nil) != "a=b" {
		t.Errorf("value %v", kw.Get("derived_next_cursor", nil))
	}
	// Extra positional tokens go to the overflow list parameter, split on commas.
	args, _, _ = parseArgs(t, Uploader, "add_tag", []string{"t1", "a", "b", "c,d"}, nil)
	if !reflect.DeepEqual(args, []any{"t1", []any{"a", "b", "c", "d"}}) {
		t.Errorf("overflow %#v", args)
	}
	// ... and are dropped when that parameter is not positional (delete_resources'
	// transformations).
	args, _, _ = parseArgs(t, Admin, "delete_resources", []string{"a", "b", "c,d"}, nil)
	if !reflect.DeepEqual(args, []any{[]any{"a"}}) {
		t.Errorf("dropped overflow %#v", args)
	}
	// When the last list parameter is given as a keyword, the previous one takes them.
	args, _, _ = parseArgs(t, Admin, "delete_resources", []string{"a", "b", "transformations=w_1"}, nil)
	if !reflect.DeepEqual(args, []any{[]any{"a", "b"}}) {
		t.Errorf("overflow to public_ids %#v", args)
	}
	// Comma splitting applies only to list parameters.
	args, _, _ = parseArgs(t, Admin, "create_transformation", []string{"n", "c_crop,w_10"}, nil)
	if !reflect.DeepEqual(args, []any{"n", "c_crop,w_10"}) {
		t.Errorf("non-list split %#v", args)
	}
	// The required count includes -o keys naming a required argument.
	if _, _, err := parseArgs(t, Admin, "resources_by_ids", nil, []KV{{"public_ids", "a"}}); err != nil {
		t.Errorf("required by -o: %v", err)
	}
	_, _, err = parseArgs(t, Admin, "resource", nil, nil)
	wantUsage(t, err, "requires 1 positional arguments")
	// An optional positional before a list parameter fails as the old CLI did (IndexError).
	_, _, err = parseArgs(t, Uploader, "generate_sprite", []string{"t1"}, nil)
	wantUsage(t, err, "tag=")
}

func TestBind(t *testing.T) {
	t.Parallel()
	m, _ := Lookup(Admin, "resources_by_ids")
	_, _, err := bind(m, []any{[]any{"a"}}, dictOf("public_ids", "b"))
	wantUsage(t, err, "multiple values")
	m, _ = Lookup(Admin, "resource")
	_, _, err = bind(m, []any{"a", "b"}, newDict())
	wantUsage(t, err, "takes 1 positional argument but 2 were given")
	m, _ = Lookup(Admin, "add_related_assets")
	named, opts, err := bind(m, []any{"p", []any{"x"}}, dictOf("type", "private", "timeout", pyInt("5")))
	if err != nil || named["resource_type"] != "image" || named["type"] != "private" || opts.Len() != 1 {
		t.Errorf("bind %v %v %v", named, opts.Keys(), err)
	}
}

func TestParseArgv(t *testing.T) {
	t.Parallel()
	inv, fl, err := ParseArgv(Admin, []string{"resources", "-o", "prefix", "-x", "max_results=5", "-AF", "-ff", "public_id",
		"--save=out.json", "-O", "tags", "true", "-otype", "upload", "--", "-1"})
	if err != nil {
		t.Fatal(err)
	}
	want := Invocation{Family: Admin, Method: "resources", Args: []string{"max_results=5", "-1"},
		Raw: []KV{{"prefix", "-x"}, {"type", "upload"}}, Parsed: []KV{{"tags", "true"}}}
	if !reflect.DeepEqual(inv, want) {
		t.Errorf("invocation %+v, want %+v", inv, want)
	}
	if !fl.AutoPaginate || !fl.Force || fl.Save != "out.json" || !reflect.DeepEqual(fl.FilterFields, []string{"public_id"}) {
		t.Errorf("flags %+v", fl)
	}
	// -ls and no method list the methods; -d is the docs.
	if _, fl, _ := ParseArgv(Admin, []string{"-ls"}); !fl.List {
		t.Error("-ls")
	}
	if _, fl, _ := ParseArgv(Uploader, nil); !fl.List {
		t.Error("no method")
	}
	if _, fl, _ := ParseArgv(Uploader, []string{"--doc"}); !fl.Doc {
		t.Error("--doc")
	}
	// Admin-only options are unknown to uploader; options need their values.
	_, _, err = ParseArgv(Uploader, []string{"upload", "f", "-A"})
	wantUsage(t, err, "-A")
	_, _, err = ParseArgv(Admin, []string{"resources", "-o", "prefix"})
	wantUsage(t, err, "requires 2 arguments")
	_, _, err = ParseArgv(Admin, []string{"resources", "--nope"})
	wantUsage(t, err, "--nope")
	_, _, err = ParseArgv(Admin, []string{"resources", "-ls=1"})
	wantUsage(t, err, "does not take a value")
}

func TestUnquoteAndEscape(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"a b/c?d#e%":        "a%20b/c%3Fd%23e%25",
		"folder/café 1+2&x": "folder/caf%C3%A9%201%2B2%26x",
		"a%20b%2Fc":         "a%20b/c",
		"bad%e2%82x%ffz":    "bad%EF%BF%BDx%EF%BF%BDz",
		"x:y_z.-":           "x:y_z.-",
	} {
		if got := smartEscape(pyUnquote(in)); got != want {
			t.Errorf("escape(%q) = %q, want %q", in, got, want)
		}
	}
}

// -F is accepted by both families: cld confirms uploader destroy, so uploader needs it too.
func TestForceOnBothFamilies(t *testing.T) {
	t.Parallel()
	for _, f := range []Family{Admin, Uploader} {
		if _, fl, err := ParseArgv(f, []string{"destroy", "x", "-F"}); err != nil || !fl.Force {
			t.Errorf("%s -F: %v %v", f, fl.Force, err)
		}
		if _, fl, err := ParseArgv(f, []string{"destroy", "x", "--force"}); err != nil || !fl.Force {
			t.Errorf("%s --force: %v %v", f, fl.Force, err)
		}
	}
}

// OptionValues agrees with ParseArgv on how many words an option takes.
func TestOptionValues(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		f     Family
		token string
		want  int
	}{
		{Admin, "-o", 2}, {Admin, "-O", 2}, {Admin, "--optional_parameter", 2}, {Admin, "-otags", 1},
		{Admin, "-ff", 1}, {Admin, "--filter_fields=x", 0}, {Admin, "--save", 1}, {Admin, "--save=f", 0},
		{Admin, "-A", 0}, {Admin, "-AF", 0}, {Admin, "-Ao", 2}, {Admin, "-ls", 0}, {Admin, "-d", 0},
		{Uploader, "-ff", 0}, {Uploader, "-A", 0}, {Uploader, "-o", 2},
		{Admin, "--", 0}, {Admin, "-", 0}, {Admin, "x=1", 0}, {Admin, "--nope", 0}, {Admin, "-x", 0},
	} {
		if got := OptionValues(c.f, c.token); got != c.want {
			t.Errorf("OptionValues(%s, %q) = %d, want %d", c.f, c.token, got, c.want)
		}
	}
	// ParseArgv takes the same words: what follows them is the method's.
	inv, _, err := ParseArgv(Admin, []string{"resources", "-Ao", "k", "--json", "-ff", "-q", "--save=f", "x=1"})
	if err != nil || len(inv.Raw) != 1 || inv.Raw[0] != (KV{"k", "--json"}) || !slices.Equal(inv.Args, []string{"x=1"}) {
		t.Errorf("ParseArgv: %+v %v", inv, err)
	}
}

// A global option of the old CLI after the command is USAGE whose fix moves it, with its value,
// before the command; an address given with -c is never echoed (it may hold a secret).
func TestGlobalOptionAfterCommand(t *testing.T) {
	// The fix's line is written for a POSIX shell on Linux, and for Windows' shells there
	// (shellword): max_results=5 is quoted (= is not bare there), and a word with a space cannot
	// be written at all, so the fix says what to move in words.
	notShown := "Move it and its value before the command: cld --config_saved ... uploader (" + shellword.NotShown + ")."
	for _, c := range []struct {
		f        Family
		argv     []string
		msg      string
		fix, win string
	}{
		{Admin, []string{"ping", "-C", "mvbtmkjr"}, "No such option: -C. -C is a global option, read only before the command.",
			"Move it before the command: cld -C mvbtmkjr admin ping", "Move it before the command: cld -C mvbtmkjr admin ping"},
		{Admin, []string{"resources", "-Cprod", "max_results=5"}, "No such option: -C. -C is a global option, read only before the command.",
			"Move it before the command: cld -C prod admin resources max_results=5", "Move it before the command: cld -C prod admin resources 'max_results=5'"},
		{Uploader, []string{"upload", "a b.jpg", "--config_saved=prod"}, "No such option: --config_saved. --config_saved is a global option, read only before the command.",
			"Move it before the command: cld --config_saved prod uploader upload 'a b.jpg'", notShown},
		{Admin, []string{"ping", "-c", "cloudinary://1:SECRETX@demo"}, "No such option: -c. -c is a global option, read only before the command.",
			"Move it before the command: cld -c <url> admin ping", "Move it before the command: cld -c <url> admin ping"},
		{Admin, []string{"ping", "-C"}, "No such option: -C. -C is a global option, read only before the command.",
			"Move it before the command: cld -C <name> admin ping", "Move it before the command: cld -C <name> admin ping"},
	} {
		for goos, fix := range map[string]string{"linux": c.fix, "windows": c.win} {
			_, _, err := ParseArgvFor(goos, c.f, c.argv)
			var e *clierr.Error
			if !errors.As(err, &e) || e.Code != clierr.Usage || e.Message != c.msg || e.Fix != fix {
				t.Errorf("%s %v: %v (fix %q, want %q)", goos, c.argv, err, func() string {
					if e != nil {
						return e.Fix
					}
					return ""
				}(), fix)
			}
			if e != nil && strings.Contains(e.Fix+e.Message, "SECRETX") {
				t.Errorf("%s %v: the address is echoed", goos, c.argv)
			}
		}
	}
	// Secret-named key=value words and -o KEY VALUE values are placeholders in the fix.
	_, _, err := ParseArgvFor("linux", Uploader, []string{"upload", "one.jpg", "api_secret=SUPERSECRETVALUE2", "-o", "api_secret", "SECRETTWO", "-C", "prod"})
	var se *clierr.Error
	if !errors.As(err, &se) || se.Fix != "Move it before the command: cld -C prod uploader upload one.jpg api_secret=<api_secret> -o api_secret <api_secret>" {
		t.Errorf("secrets: %v (fix %q)", err, se.Fix)
	}
	if strings.Contains(se.Fix+se.Message, "SUPERSECRET") || strings.Contains(se.Fix+se.Message, "SECRETTWO") {
		t.Errorf("a secret is in the error")
	}
	// -catalog is not -c atalog: an unknown option, with the generic fix.
	_, _, err = ParseArgv(Admin, []string{"resources", "-catalog"})
	if !errors.As(err, &se) || strings.Contains(se.Message, "global option") {
		t.Errorf("-catalog: %v", err)
	}
	// Any other unknown option keeps the generic fix.
	_, _, err = ParseArgv(Admin, []string{"ping", "-Z"})
	var e *clierr.Error
	if !errors.As(err, &e) || e.Message != "No such option: -Z" {
		t.Errorf("-Z: %v", err)
	}
}
