package assets

import (
	"encoding/json"
	"errors"
	"fmt"
	neturl "net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/keychain"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
)

func TestFields(t *testing.T) {
	want := []string{"public_id", "resource_type", "type", "format", "bytes", "width", "height",
		"created_at", "asset_folder", "secure_url", "display_name", "asset_id"}
	got := Fields()
	if !slices.Equal(got, want) {
		t.Fatalf("Fields() = %v", got)
	}
	got[0] = "x"
	if Fields()[0] != "public_id" {
		t.Error("Fields returned a shared slice")
	}
}

func TestRecordFromDecoded(t *testing.T) {
	m, err := Decode([]byte(`{"public_id":"a/b c","bytes":12345678901234567890,"width":64,` +
		`"format":"png","extra":"ignored","created_at":"2026-11-18T10:00:00Z"}`))
	if err != nil {
		t.Fatal(err)
	}
	r := Record(m)
	if !slices.Equal(r.Names(), Fields()) || r.ID() != "a/b c" || r.IDField != "public_id" {
		t.Fatalf("record %v, ID %q", r.Names(), r.ID())
	}
	data, err := output.JSON(output.Object(r))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"public_id":"a/b c","resource_type":null,"type":null,"format":"png",` +
		`"bytes":12345678901234567890,"width":64,"height":null,"created_at":"2026-11-18T10:00:00Z",` +
		`"asset_folder":null,"secure_url":null,"display_name":null,"asset_id":null}` + "\n"
	if string(data) != want {
		t.Errorf("JSON\n got %s\nwant %s", data, want)
	}
	table, _, _ := output.Table(output.List(r))
	if !strings.Contains(string(table), "12345678901234567890") {
		t.Errorf("table lost the exact number: %s", table)
	}
	if nilRec := Record(nil); nilRec.ID() != "<nil>" && nilRec.ID() != "" {
		t.Errorf("Record(nil).ID() = %q", nilRec.ID())
	}
}

func TestDecodeRejectsNonObject(t *testing.T) {
	for _, body := range []string{"", "<html>", "[1]", "null"} {
		_, err := Decode([]byte(body))
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.API || e.Fix == "" {
			t.Errorf("Decode(%q) = %v", body, err)
		}
	}
}

func TestDecodePage(t *testing.T) {
	p, err := DecodePage([]byte(`{"resources":[{"public_id":"x","bytes":1},"odd"],"next_cursor":"abc","total_count":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if p.NextCursor != "abc" || len(p.Resources) != 2 {
		t.Fatalf("page %+v", p)
	}
	recs := p.Records()
	if recs[0].ID() != "x" {
		t.Errorf("first ID %q", recs[0].ID())
	}
	if v, _ := recs[0].Get("bytes"); v != json.Number("1") {
		t.Errorf("bytes %#v, want json.Number", v)
	}
	p, err = DecodePage([]byte(`{"resources":[]}`))
	if err != nil || p.NextCursor != "" || p.Records() != nil {
		t.Errorf("empty page %+v, %v", p, err)
	}
	// An answer without its list is not an empty page.
	for _, body := range []string{`{"resources":null}`, `{}`, `{"resources":{}}`, `{"error":{"message":"x"}}`} {
		var e *clierr.Error
		if _, err := DecodePage([]byte(body)); !errors.As(err, &e) || e.Code != clierr.API || e.Fix == "" {
			t.Errorf("%s: %v", body, err)
		}
	}
}

func readIDs(t *testing.T, stdin string, args ...string) ([]string, error) {
	t.Helper()
	rc, _, _ := runctx.NewTest(stdin, nil)
	return ReadIDs(rc, args)
}

func TestReadIDs(t *testing.T) {
	cases := []struct {
		name  string
		stdin string
		args  []string
		want  []string
	}{
		{"args", "", []string{"a", "b/c", "a", "d e"}, []string{"a", "b/c", "d e"}},
		{"lines", "one\r\ntwo words\n\nfolder/ünï\n", []string{"-"}, []string{"one", "two words", "folder/ünï"}},
		{"nul", "a b\x00c\nd\x00\x00a b\x00", []string{"-"}, []string{"a b", "c\nd"}},
		{"no final newline", "x\ny", []string{"-"}, []string{"x", "y"}},
		{"spaces kept", "  padded  \n", []string{"-"}, []string{"  padded  "}},
	}
	for _, c := range cases {
		got, err := readIDs(t, c.stdin, c.args...)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, %v; want %q", c.name, got, err, c.want)
		}
	}
}

func TestReadIDsFromTerminal(t *testing.T) {
	rc, _, _ := runctx.NewTest("typed\n", nil)
	rc.StdinIsTerminal = true
	got, err := ReadIDs(rc, []string{"-"})
	if err != nil || !slices.Equal(got, []string{"typed"}) {
		t.Errorf("%q, %v", got, err)
	}
}

func TestReadIDsErrors(t *testing.T) {
	for _, c := range []struct {
		stdin string
		args  []string
	}{
		{"", nil},
		{"", []string{"-"}},
		{"\n\n\r\n", []string{"-"}},
		{"x\n", []string{"-", "a"}},
		{"", []string{""}},
	} {
		_, err := readIDs(t, c.stdin, c.args...)
		var e *clierr.Error
		if !errors.As(err, &e) || e.Code != clierr.Usage || e.Fix == "" {
			t.Errorf("%q %q: %v, want USAGE with a fix", c.stdin, c.args, err)
		}
	}
}

func TestBatches(t *testing.T) {
	ids := []string{"a", "b", "c", "d", "e"}
	got := Batches(ids, 2)
	if len(got) != 3 || !slices.Equal(got[0], []string{"a", "b"}) || !slices.Equal(got[2], []string{"e"}) {
		t.Errorf("Batches = %q", got)
	}
	got[0] = append(got[0], "z")
	if ids[2] != "c" {
		t.Error("appending to a batch changed the input")
	}
	if got := Batches(ids, 0); len(got) != 1 || len(got[0]) != 5 {
		t.Errorf("Batches(n=0) = %q", got)
	}
	if got := Batches(nil, 3); got != nil {
		t.Errorf("Batches(nil) = %q", got)
	}
	if got := Batches(ids, 5); len(got) != 1 {
		t.Errorf("Batches(n=len) = %q", got)
	}
}

// GetHint is cld get with the ID quoted for the platform, or prose with no command on Windows
// when the ID cannot be written safely there.
func TestGetHint(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ goos, id, want string }{
		{"linux", "a b", "cld get 'a b'"},
		{"linux", "a & calc", "cld get 'a & calc'"},
		{"windows", "a,b", "cld get 'a,b'"},
		{"windows", "a b", "cld get and the asset's public ID (" + shellword.NotShown + ")"},
		{"windows", "a & calc", "cld get and the asset's public ID (" + shellword.NotShown + ")"},
		{"windows", "a';calc;'", "cld get and the asset's public ID (" + shellword.NotShown + ")"},
	} {
		if got := GetHint(c.goos, c.id); got != c.want {
			t.Errorf("%s %q: %q, want %q", c.goos, c.id, got, c.want)
		}
	}
}

func TestPaths(t *testing.T) {
	if got, err := Path("demo", "resources", "image", "tags", "a/b c"); err != nil || got != "/v1_1/demo/resources/image/tags/a%2Fb%20c" {
		t.Errorf("Path = %s %v", got, err)
	}
	if got, err := ResourcePath("demo", "image", "upload", "f/a b/ü?#"); err != nil || got != "/v1_1/demo/resources/image/upload/f/a%20b/%C3%BC%3F%23" {
		t.Errorf("ResourcePath = %s %v", got, err)
	}
}

func TestCheckChoiceAndItemError(t *testing.T) {
	if err := CheckChoice("--type", "upload", "upload", "private"); err != nil {
		t.Error(err)
	}
	err := CheckChoice("--type", "x", "upload", "private")
	var e *clierr.Error
	if !errors.As(err, &e) || e.Code != clierr.Usage || !strings.Contains(e.Fix, "upload, private") {
		t.Errorf("CheckChoice = %v", err)
	}
	api := clierr.FromHTTP(400, "Invalid image file", nil)
	if got := ItemError(api); got.Code != "API" || got.Message != "The API rejected the request (HTTP 400): Invalid image file" {
		t.Errorf("ItemError = %+v", got)
	}
	// The request runtime has already appended the server's message (flattened, cut when long):
	// it is not appended a second time.
	long := "Line one\n  of a " + strings.Repeat("very long ", 40) + "message"
	ran := clierr.FromHTTP(400, long, nil)
	ran.Message = "The API rejected the request (HTTP 400): " + string([]rune(strings.Join(strings.Fields(long), " "))[:300]) + "..."
	if got := ItemError(ran); got.Message != ran.Message {
		t.Errorf("ItemError(runtime) = %+v", got)
	}
	if got := ItemError(errors.New("boom")); got.Code != "INTERNAL" {
		t.Errorf("ItemError(plain) = %+v", got)
	}
}

func TestProgressAndSetInt(t *testing.T) {
	rc, _, stderr := runctx.NewTest("", nil)
	Progress(rc)("upload.part", "file", "a.png", "part", 1, "odd")
	if got := stderr.String(); got != "upload.part: file=a.png part=1 odd=\n" {
		t.Errorf("progress %q", got)
	}
	n, set := 50, false
	v := &SetInt{P: &n, Given: &set}
	if v.String() != "50" || v.Type() != "int" {
		t.Errorf("String %q", v.String())
	}
	if err := v.Set(" 7 "); err != nil || n != 7 || !set {
		t.Errorf("Set: %v n=%d set=%v", err, n, set)
	}
	if err := v.Set("x"); err == nil {
		t.Error("Set(x) succeeded")
	}
}

// TestUnclaimedText: the contract's two warnings,
// and what is said when a part is not known.
func TestUnclaimedText(t *testing.T) {
	now := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	full := config.Credentials{ExpiresAt: "2026-11-21T10:12:43Z", DeliveryIPs: []string{"203.0.113.7", "198.51.100.2"}}
	saved := full
	saved.Source = config.DefaultSource("trial")
	named := full
	named.Source = config.ProfileSource("trial")
	claimed := saved
	claimed.Options = map[string]string{config.ClaimedOption: "true"}
	for _, c := range []struct {
		name  string
		creds config.Credentials
		now   time.Time
		want  string
	}{
		{"unclaimed", full, now,
			"This cloud was created unclaimed, and cld cannot tell whether it has been claimed since. If it has not, media is delivered only to 203.0.113.7, 198.51.100.2 (elsewhere a delivery URL answers 401 with x-cld-error: ACL deny) and the cloud is removed on 2026-11-21T10:12:43Z; cld init shows the claim link. If it has, add the query option claimed=true to its address (?claimed=true, or &claimed=true after other options) to record that and stop this warning."},
		{"unclaimed, the saved default", saved, now,
			"This cloud was created unclaimed, and cld cannot tell whether it has been claimed since. If it has not, media is delivered only to 203.0.113.7, 198.51.100.2 (elsewhere a delivery URL answers 401 with x-cld-error: ACL deny) and the cloud is removed on 2026-11-21T10:12:43Z; cld init shows the claim link. If it has, run cld init --mark-claimed to record that and stop this warning."},
		{"unclaimed, saved and named with --profile", named, now,
			"This cloud was created unclaimed, and cld cannot tell whether it has been claimed since. If it has not, media is delivered only to 203.0.113.7, 198.51.100.2 (elsewhere a delivery URL answers 401 with x-cld-error: ACL deny) and the cloud is removed on 2026-11-21T10:12:43Z; cld init shows the claim link. If it has, run cld init --mark-claimed --profile trial to record that and stop this warning."},
		{"recorded as claimed", claimed, now, ""},
		{"expired, from the environment", full, now.Add(48 * time.Hour),
			"This cloud was created unclaimed; unless it was claimed, it expired on 2026-11-21T10:12:43Z. If it was claimed, add the query option claimed=true to its address (?claimed=true, or &claimed=true after other options) to record that and stop this warning."},
		{"expired, saved", saved, now.Add(48 * time.Hour),
			"This cloud was created unclaimed; unless it was claimed, it expired on 2026-11-21T10:12:43Z. Run cld init to check it. If it was claimed, run cld init --mark-claimed to record that and stop this warning."},
		{"old address", config.Credentials{ClaimURL: "https://c"}, now,
			"This cloud was created unclaimed, and cld cannot tell whether it has been claimed since. If it has not, media is delivered only to the addresses it was created for (elsewhere a delivery URL answers 401 with x-cld-error: ACL deny) and the cloud is removed; cld init shows the claim link. If it has, add the query option claimed=true to its address (?claimed=true, or &claimed=true after other options) to record that and stop this warning."},
		{"marked only", config.Credentials{Options: map[string]string{"claimable": "true"}}, now,
			"This cloud was created unclaimed, and cld cannot tell whether it has been claimed since. If it has not, media is delivered only to the addresses it was created for (elsewhere a delivery URL answers 401 with x-cld-error: ACL deny) and the cloud is removed; cld init shows the claim link. If it has, add the query option claimed=true to its address (?claimed=true, or &claimed=true after other options) to record that and stop this warning."},
	} {
		if got := UnclaimedText("linux", c.creds, c.now); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
		if strings.Contains(UnclaimedText("linux", c.creds, c.now), "https://") {
			t.Errorf("%s: the warning carries a link", c.name)
		}
	}
	for err, want := range map[error]string{
		keychain.ErrUnavailable: "no keychain is available here", keychain.ErrNotFound: "it has no entry for it",
		keychain.ErrTimeout: "it did not answer", keychain.ErrFailed: "it refused or failed",
	} {
		if got := ClaimReadWarning(err); got != "The claim link could not be read from the keychain: "+want+"." {
			t.Errorf("%v: %q", err, got)
		}
	}
	// Recorded as claimed: no warning, before or after the expiry.
	claimedCloud := full
	claimedCloud.Options = map[string]string{"claimable": "true", "claimed": "true"}
	for _, at := range []time.Time{now, now.Add(48 * time.Hour)} {
		if got := UnclaimedWarning(&runctx.Context{Now: func() time.Time { return at }}, claimedCloud); got != "" {
			t.Errorf("claimed: %q", got)
		}
	}
	// Not a claimable cloud: no warning, and no keychain call.
	if got := UnclaimedWarning(nil, config.Credentials{CloudName: "demo"}); got != "" {
		t.Errorf("not claimable: %q", got)
	}
	for d, want := range map[time.Duration]string{25 * time.Hour: "25h", 59 * time.Minute: "59m", 10 * time.Second: "less than a minute", -time.Hour: "0m"} {
		if got := TimeLeft(d); got != want {
			t.Errorf("TimeLeft(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestNoteGiven(t *testing.T) {
	fs := pflag.NewFlagSet("x", pflag.ContinueOnError)
	var v string
	var set bool
	fs.StringVar(&v, "type", "upload", "help")
	NoteGiven(fs, "type", &set)
	if set || fs.Lookup("type").DefValue != "upload" {
		t.Fatal("given before parsing")
	}
	if err := fs.Parse([]string{"--type", "private"}); err != nil || !set || v != "private" {
		t.Errorf("parse: %v set=%v v=%q", err, set, v)
	}
	defer func() {
		if recover() == nil {
			t.Error("NoteGiven on a missing flag did not panic")
		}
	}()
	NoteGiven(fs, "missing", &set)
}

func TestReadIDsOrNone(t *testing.T) {
	for _, in := range []string{"", "\n\n", "\x00", "\r\n"} {
		rc, _, _ := runctx.NewTest(in, nil)
		if ids, none, err := ReadIDsOrNone(rc, []string{"-"}); err != nil || !none || ids != nil {
			t.Errorf("%q: %q %v %v", in, ids, none, err)
		}
	}
	rc, _, _ := runctx.NewTest("a\n", nil)
	if ids, none, err := ReadIDsOrNone(rc, []string{"-"}); err != nil || none || !slices.Equal(ids, []string{"a"}) {
		t.Errorf("a: %q %v %v", ids, none, err)
	}
	// The argument form with no IDs stays USAGE.
	rc, _, _ = runctx.NewTest("", nil)
	if _, none, err := ReadIDsOrNone(rc, []string{""}); none || err == nil {
		t.Errorf("empty argument: %v %v", none, err)
	}
	if res := NothingToDo(); res.Kind != output.KindBatch || len(res.Items) != 0 || res.Outcome != "No IDs on stdin; nothing to do." {
		t.Errorf("NothingToDo %+v", res)
	}
}

// Path and ResourcePath refuse a segment that is empty, ".", ".." or has a "." or ".." part
// (also percent-encoded, or after a "/" that is escaped), with the old grammar's USAGE; a new
// delivery type and a public ID in a folder still pass.
func TestPathRefusesDotSegments(t *testing.T) {
	for _, bad := range []string{"..", ".", "", "a/../b", "%2e%2e", "%2E.", "../x"} {
		if _, err := Path("demo", "resources", "image", bad); !isDotUsage(err) {
			t.Errorf("Path segment %q: %v, want USAGE", bad, err)
		}
		if _, err := Path(bad, "ping"); !isDotUsage(err) {
			t.Errorf("Path cloud %q: %v, want USAGE", bad, err)
		}
		if _, err := ResourcePath("demo", "image", bad, "x"); !isDotUsage(err) {
			t.Errorf("ResourcePath type %q: %v, want USAGE", bad, err)
		}
	}
	for _, bad := range []string{"..", "a/../b", "../x", "x/.", "%2e%2e/x", ""} {
		if _, err := ResourcePath("demo", "image", "upload", bad); !isDotUsage(err) {
			t.Errorf("ResourcePath public ID %q: %v, want USAGE", bad, err)
		}
	}
	if p, err := Path("demo", "resources", "image", "my_new_type"); err != nil || p != "/v1_1/demo/resources/image/my_new_type" {
		t.Errorf("new type: %q %v", p, err)
	}
	if p, err := Path("demo", "a/b"); err != nil || p != "/v1_1/demo/a%2Fb" {
		t.Errorf("slash: %q %v", p, err)
	}
	if p, err := ResourcePath("demo", "image", "upload", "folder/x..y/z"); err != nil || p != "/v1_1/demo/resources/image/upload/folder/x..y/z" {
		t.Errorf("public ID in a folder: %q %v", p, err)
	}
}

func isDotUsage(err error) bool {
	var ce *clierr.Error
	return errors.As(err, &ce) && ce.Code == clierr.Usage && strings.Contains(ce.Fix, "Remove the . or .. part")
}

func TestOtherResourceTypesAndMessages(t *testing.T) {
	if got := OtherResourceTypes("image"); !slices.Equal(got, []string{"video", "raw"}) {
		t.Errorf("others of image: %v", got)
	}
	if got := OtherResourceTypes("raw"); !slices.Equal(got, []string{"image", "video"}) {
		t.Errorf("others of raw: %v", got)
	}
	img, raw := Place{"image", "upload"}, Place{"raw", "upload"}
	if got := ElsewhereMessage("a.docx", img, raw); got != "a.docx is not an image; it exists as raw. Pass --resource-type raw." {
		t.Errorf("message %q", got)
	}
	priv := Place{"image", "private"}
	if got := ElsewhereMessage("p", img, priv); got != "p is not an image with delivery type upload; it exists as image with delivery type private. Pass --type private." {
		t.Errorf("message %q", got)
	}
	if got := ElsewhereMessage("p", img, Place{"raw", "authenticated"}); got != "p is not an image with delivery type upload; it exists as "+
		"raw with delivery type authenticated. Pass --resource-type raw --type authenticated." {
		t.Errorf("message %q", got)
	}
	e := ElsewhereError("linux", "my file", Place{"video", "upload"}, img, []string{"cld", "get"}, nil, []string{"my file"})
	if e.Code != clierr.NotFound || e.Message != "my file is not a video; it exists as image." ||
		e.Fix != "Pass --resource-type image: cld get --resource-type image 'my file'" {
		t.Errorf("error %+v", e)
	}
	// An ID that starts with "-": the fix runs, with "--" before the positional arguments.
	e = ElsewhereError("linux", "-x", img, priv, []string{"cld", "download"}, []string{"--to", "d"}, []string{"-x"})
	if e.Fix != "Pass --type private: cld download --to d --type private -- -x" {
		t.Errorf("fix %q", e.Fix)
	}
	// On Windows the same, quoted for every shell there; an ID none can take gives the flags only.
	if e = ElsewhereError("windows", "my,file", Place{"video", "upload"}, img, []string{"cld", "get"}, nil, []string{"my,file"}); e.Fix != "Pass --resource-type image: cld get --resource-type image 'my,file'" {
		t.Errorf("windows fix %q", e.Fix)
	}
	for _, id := range []string{"a & calc", "my file"} {
		if e = ElsewhereError("windows", id, Place{"video", "upload"}, img, []string{"cld", "get"}, nil, []string{id}); e.Fix != "Pass --resource-type image ("+shellword.NotShown+")." {
			t.Errorf("windows, unsafe ID %q: fix %q", id, e.Fix)
		}
	}
	tips := ElsewhereTips(img, map[string]Place{"a": raw, "b": raw, "c": {"video", "upload"}, "d": priv})
	if !slices.Equal(tips, []string{
		"1 ID exists as image with delivery type private and was left alone: run it again with --type private.",
		"1 ID exists as video and was left alone: run it again with --resource-type video.",
		"2 IDs exist as raw and were left alone: run them again with --resource-type raw.",
	}) {
		t.Errorf("tips %q", tips)
	}
	if ElsewhereTips(img, nil) != nil {
		t.Error("tips for none")
	}
}

func TestLocateBatches(t *testing.T) {
	ids := make([]string, 250)
	for i := range ids {
		ids[i] = fmt.Sprintf("id%03d", i)
	}
	if b := LocateBatches(ids); len(b) != 3 || len(b[0]) != 100 || len(b[2]) != 50 {
		t.Errorf("count batches %d", len(b))
	}
	// 100 IDs of 110 characters: each batch stays under LocateQueryBytes of encoded pairs.
	long := make([]string, 100)
	for i := range long {
		long[i] = fmt.Sprintf("%03d", i) + strings.Repeat("ü", 50) + strings.Repeat("a", 7)
	}
	batches := LocateBatches(long)
	n := 0
	for _, b := range batches {
		size := 0
		for _, id := range b {
			size += len(neturl.QueryEscape("public_ids[]")) + 2 + len(neturl.QueryEscape(id))
		}
		if size > LocateQueryBytes && len(b) > 1 {
			t.Errorf("a batch of %d IDs is %d bytes", len(b), size)
		}
		n += len(b)
	}
	if n != 100 || len(batches) < 3 {
		t.Errorf("%d IDs in %d batches", n, len(batches))
	}
	// One ID longer than the limit still goes, alone.
	huge := strings.Repeat("x", 5000)
	if b := LocateBatches([]string{"a", huge, "b"}); len(b) != 3 || b[1][0] != huge {
		t.Errorf("huge: %d batches", len(b))
	}
}

// RecordClaimHint and RecordedClaimGoneFix name a configuration in a command, quoted for the
// platform; on Windows a name that cannot be written safely there is named in words, never in a
// command.
func TestClaimHintsQuoting(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ goos, name, hint, remove string }{
		{"linux", "my trial", "run cld init --mark-claimed --profile 'my trial'", "Remove the configuration with cld config -rm 'my trial' --yes, "},
		{"windows", "my,trial", "run cld init --mark-claimed --profile 'my,trial'", "Remove the configuration with cld config -rm 'my,trial' --yes, "},
		{"windows", "my trial", "run cld init --mark-claimed with --profile and the configuration's name, my trial (" + shellword.NotShown + ")",
			"Remove the configuration (my trial) with cld config -rm and --yes (" + shellword.NotShown + "), "},
		{"windows", "a&calc", "run cld init --mark-claimed with --profile and the configuration's name, a&calc (" + shellword.NotShown + ")",
			"Remove the configuration (a&calc) with cld config -rm and --yes (" + shellword.NotShown + "), "},
	} {
		creds := config.Credentials{Source: config.ProfileSource(c.name), CloudName: "c1", ExpiresAt: "2026-01-01T00:00:00Z",
			Options: map[string]string{"claimable": "true", "claimed": "true"}}
		if got := RecordClaimHint(c.goos, creds); got != c.hint {
			t.Errorf("%s %q: hint %q, want %q", c.goos, c.name, got, c.hint)
		}
		fix, ok := RecordedClaimGoneFix(c.goos, creds, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
		if !ok || !strings.Contains(fix, c.remove) {
			t.Errorf("%s %q: fix %q (%v), want it to hold %q", c.goos, c.name, fix, ok, c.remove)
		}
		if c.goos == "windows" && (strings.Contains(fix, "-rm "+c.name) || strings.Contains(fix, "-rm '"+c.name)) && !strings.Contains(c.remove, "-rm '") {
			t.Errorf("%s %q: the name is in a command: %q", c.goos, c.name, fix)
		}
	}
}
