package cli

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"
)

// The upload preset merge keeps transformation and eager by taking their stored text from
// list-upload-presets: the preset read does not include f_auto in them, the listing does. The forms
// are the service's own (testdata/recordings/api/upload-preset-list.json): for each of 22 presets,
// its read, its listing entry and the PUT that sent the listed text back (listed again after the
// PUT, the text was byte-identical).

// presetListRecording returns the recorded cases and the three recorded listing pages.
func presetListRecording(t *testing.T) (map[string]struct {
	Get  json.RawMessage `json:"get"`
	List json.RawMessage `json:"list"`
	Put  map[string]any  `json:"put"`
}, []string) {
	t.Helper()
	var doc struct {
		Cases map[string]struct {
			Get  json.RawMessage `json:"get"`
			List json.RawMessage `json:"list"`
			Put  map[string]any  `json:"put"`
		} `json:"cases"`
		Pages []json.RawMessage `json:"pages"`
	}
	if err := json.Unmarshal([]byte(recording(t, "upload-preset-list.json")), &doc); err != nil {
		t.Fatal(err)
	}
	pages := make([]string, len(doc.Pages))
	for i, p := range doc.Pages {
		pages[i] = string(p)
	}
	return doc.Cases, pages
}

// listAnswers answers GET upload_presets/<name> with read, the listing with pages (no cursor:
// the first; next_cursor cursor-N: page N), and a PUT with "updated". listStatus, when not 200,
// answers every listing call with that status.
func listAnswers(read string, listStatus int, pages ...string) func(*http.Request) (*http.Response, error) {
	return func(req *http.Request) (*http.Response, error) {
		switch {
		case req.Method == http.MethodPut:
			return jsonResponse(req, 200, `{"message":"updated"}`), nil
		case req.URL.Path == "/v1_1/demo/upload_presets" && listStatus != 200:
			return jsonResponse(req, listStatus, `{"error":{"message":"no"}}`), nil
		case req.URL.Path == "/v1_1/demo/upload_presets":
			n := 1
			if c := req.URL.Query().Get("next_cursor"); c != "" {
				if _, err := fmt.Sscanf(c, "cursor-%d", &n); err != nil {
					n = 0
				}
			}
			if n < 1 || n > len(pages) {
				return jsonResponse(req, 400, `{"error":{"message":"bad cursor"}}`), nil
			}
			return jsonResponse(req, 200, pages[n-1]), nil
		}
		return jsonResponse(req, 200, read), nil
	}
}

// onePage is a last listing page holding entries.
func onePage(entries ...string) string {
	return `{"presets":[` + strings.Join(entries, ",") + `]}`
}

// requestLine lists the run's requests as "METHOD path?query", in order.
func requestLine(api *fakeAPI) string {
	var out []string
	for _, r := range api.requests() {
		s := r.Method + " " + r.URL.Path
		if r.URL.RawQuery != "" {
			s += "?" + r.URL.RawQuery
		}
		out = append(out, s)
	}
	return strings.Join(out, " ; ")
}

// Every recorded preset with a transformation or eager is kept: the read, one listing call, and
// a PUT whose transformation and eager are the listed text, exactly as the service took them
// back (put; null for the cases recorded only as read and listing: a chain of f_auto alone, which
// reads as a non-empty {} step), with the given setting and the read's other settings.
func TestPresetMergeKeepsListedText(t *testing.T) {
	t.Parallel()
	cases, _ := presetListRecording(t)
	if len(cases) < 20 {
		t.Fatalf("%d recorded cases", len(cases))
	}
	for id, c := range cases {
		var entry struct {
			Name     string                     `json:"name"`
			Settings map[string]json.RawMessage `json:"settings"`
		}
		if err := json.Unmarshal(c.List, &entry); err != nil {
			t.Fatal(err)
		}
		got, api := apiRun(nil, listAnswers(string(c.Get), 200, onePage(string(c.List))),
			"api", "upload-presets", "update-upload-preset", "--name", entry.Name, "--moderation", "manual", "--json")
		want := "GET /v1_1/demo/upload_presets/" + entry.Name + " ; GET /v1_1/demo/upload_presets?max_results=500 ; PUT /v1_1/demo/upload_presets/" + entry.Name
		if got.code != 0 || requestLine(api) != want {
			t.Errorf("%s: exit %d requests %s stderr %q", id, got.code, requestLine(api), got.stderr)
			continue
		}
		raw := rawPutBody(api)
		var body map[string]any
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			t.Fatalf("%s: PUT %q", id, raw)
		}
		var listed []string
		for _, k := range []string{"transformation", "eager"} {
			lv, ok := entry.Settings[k]
			if !ok {
				if _, sent := body[k]; sent {
					t.Errorf("%s: %s sent though not listed: %s", id, k, raw)
				}
				continue
			}
			listed = append(listed, k)
			// The bytes the listing gave, and the value the service took back unchanged.
			if !strings.Contains(raw, `"`+k+`":`+string(lv)) || (c.Put != nil && body[k] != c.Put[k]) {
				t.Errorf("%s: %s in PUT %s; listed %s, proven %v", id, k, raw, lv, c.Put[k])
			}
		}
		if body["tags"] != "a" || body["moderation"] != "manual" || body["unsigned"] != false {
			t.Errorf("%s: PUT %s", id, raw)
		}
		tips := fmtAny(summaryOfRun(t, got.stderr)["tips"])
		if !strings.Contains(tips, "The "+strings.Join(listed, " and ")+" text was taken from the upload preset listing (list-upload-presets)") {
			t.Errorf("%s: tips %s", id, tips)
		}
	}
}

// The listing is paged: the preset is looked for page by page, 500 at a time, following
// next_cursor (the recorded pages: 10, 10 and 2 presets).
func TestPresetMergeListPages(t *testing.T) {
	t.Parallel()
	cases, pages := presetListRecording(t)
	got, api := apiRun(nil, listAnswers(string(cases["fauto_alone"].Get), 200, pages...),
		"api", "upload-presets", "update-upload-preset", "--name", "p_fauto_alone", "--tags", "b", "--json")
	want := "GET /v1_1/demo/upload_presets/p_fauto_alone ; GET /v1_1/demo/upload_presets?max_results=500 ; " +
		"GET /v1_1/demo/upload_presets?max_results=500&next_cursor=cursor-2 ; GET /v1_1/demo/upload_presets?max_results=500&next_cursor=cursor-3 ; " +
		"PUT /v1_1/demo/upload_presets/p_fauto_alone"
	if got.code != 0 || requestLine(api) != want {
		t.Fatalf("exit %d requests %s stderr %q", got.code, requestLine(api), got.stderr)
	}
	if raw := rawPutBody(api); raw != `{"transformation":"f_auto","unsigned":false,"tags":"b"}` {
		t.Errorf("PUT %s", raw)
	}
}

// A lone f_auto reads as [{}]: not empty, so it is kept through the listing as "f_auto"; when
// the listing cannot give it, the run is refused, naming the setting.
func TestPresetMergeLoneFAuto(t *testing.T) {
	t.Parallel()
	read := `{"name":"web-uploads","unsigned":false,"settings":{"transformation":[{}],"tags":["a"]}}`
	entry := `{"name":"web-uploads","unsigned":false,"settings":{"transformation":"f_auto","tags":"a"}}`
	got, api := apiRun(nil, listAnswers(read, 200, onePage(entry)), presetArgs("--moderation", "manual")...)
	if raw := rawPutBody(api); got.code != 0 || raw != `{"transformation":"f_auto","tags":"a","unsigned":false,"moderation":"manual"}` {
		t.Errorf("exit %d PUT %s stderr %q", got.code, raw, got.stderr)
	}
	got, api = apiRun(nil, listAnswers(read, 200, onePage()), presetArgs("--moderation", "manual", "--json")...)
	e := errorOf(t, got.stderr)
	if got.code != 6 || methods(api) != "GET GET" || e["code"] != "API" ||
		e["message"] != "The upload preset's current transformation cannot be sent back safely: the listing does not show the upload preset web-uploads. "+
			"Its read does not include f_auto, so the stored text is taken from list-upload-presets instead; nothing was written." ||
		e["fix"] != "Nothing was written. Pass --transformation with the full value from your own source, not from get-upload-preset, "+
			"or --replace to send only what is given (every other setting is cleared)." {
		t.Errorf("exit %d requests %q error %v", got.code, methods(api), e)
	}
}

// Anything the recordings do not prove is refused before the write, as API, naming every
// setting that needed the listing and both ways out.
func TestPresetMergeListRefusals(t *testing.T) {
	t.Parallel()
	both := `{"name":"web-uploads","unsigned":false,"settings":{"transformation":[{"quality":"auto"}],"eager":[[{"width":100,"crop":"fill"}]]}}`
	txOnly := `{"name":"web-uploads","settings":{"transformation":[{"quality":"auto"}],"eager":[]}}`
	entry := func(settings string) string {
		return `{"name":"web-uploads","unsigned":false,"settings":` + settings + `}`
	}
	// endless pages: each has a cursor to the next and never the preset.
	endless := make([]string, 12)
	for i := range endless {
		endless[i] = fmt.Sprintf(`{"presets":[{"name":"other","settings":{}}],"next_cursor":"cursor-%d"}`, i+2)
	}
	for _, c := range []struct {
		name, read string
		status     int
		pages      []string
		calls      int // listing calls
		code       string
		want       string // in the message
		flags      string // named in the fix
	}{
		{"not listed", both, 200, []string{onePage(`{"name":"web-uploads-2","settings":{"transformation":"q_auto"}}`, `{"name":"Web-Uploads","settings":{}}`)}, 1, "API",
			"does not show the upload preset web-uploads", "--transformation and --eager"},
		{"not text", both, 200, []string{onePage(entry(`{"transformation":[{"quality":"auto"}],"eager":"c_fill,w_100"}`))}, 1, "API",
			"shows its transformation as something other than text", "--transformation"},
		{"eager not text", both, 200, []string{onePage(entry(`{"transformation":"q_auto","eager":{"a":1}}`))}, 1, "API",
			"shows its eager as something other than text", "--eager"},
		{"listed empty", both, 200, []string{onePage(entry(`{"transformation":"","eager":"c_fill,w_100"}`))}, 1, "API",
			"the read shows a transformation and the listing shows none", "--transformation"},
		{"listed missing", both, 200, []string{onePage(entry(`{"eager":"c_fill,w_100"}`))}, 1, "API",
			"the read shows a transformation and the listing shows none", "--transformation"},
		{"read empty, listed", txOnly, 200, []string{onePage(entry(`{"transformation":"q_auto","eager":"c_fill,w_100"}`))}, 1, "API",
			"the listing shows an eager and the read shows none", "--eager"},
		{"both refused", both, 200, []string{onePage(entry(`{"transformation":null,"eager":["c_fill,w_100"]}`))}, 1, "API",
			"the read shows a transformation and the listing shows none; the listing shows its eager as something other than text", "--transformation and --eager"},
		{"chain count", both, 200, []string{onePage(entry(`{"transformation":"f_auto,q_auto","eager":"c_fill,w_100|w_200"}`))}, 1, "API",
			"the listing's eager has a different number of transformations from the read's", "--eager"},
		{"no list", both, 200, []string{`{"items":[]}`}, 1, "API", "the listing has no presets list", "--transformation and --eager"},
		{"list not a list", both, 200, []string{`{"presets":{}}`}, 1, "API", "the listing's presets is not a list", "--transformation and --eager"},
		{"past the cap", both, 200, endless, 10, "API",
			"the upload preset web-uploads was not found within the first 5,000 listed (10 pages of 500, the most read)", "--transformation and --eager"},
		{"listed twice, different text", both, 200, []string{onePage(entry(`{"transformation":"q_auto","eager":"c_fill,w_100"}`),
			entry(`{"transformation":"f_auto,q_auto","eager":"c_fill,w_100"}`))}, 1, "API",
			"the listing shows the upload preset web-uploads twice, with different transformation or eager text", "--transformation and --eager"},
		{"repeated cursor", both, 200, []string{`{"presets":[],"next_cursor":"cursor-2"}`, `{"presets":[],"next_cursor":"cursor-2"}`}, 2, "API",
			"the same page of the listing was returned twice", "--transformation and --eager"},
		{"listing fails", both, 403, nil, 1, "FORBIDDEN", "Listing upload presets (list-upload-presets) to keep the upload preset's transformation and eager failed", "--transformation and --eager"},
	} {
		got, api := apiRun(nil, listAnswers(c.read, c.status, c.pages...), presetArgs("--tags", "x", "--json")...)
		if got.code == 0 || got.stdout != "" || methods(api) != "GET"+strings.Repeat(" GET", c.calls) {
			t.Errorf("%s: exit %d requests %s stderr %q", c.name, got.code, requestLine(api), got.stderr)
			continue
		}
		e := errorOf(t, got.stderr)
		msg, fix := e["message"].(string), e["fix"].(string)
		if e["code"] != c.code || !strings.Contains(msg, c.want) || !strings.Contains(fix, "Pass "+c.flags+" with the full value from your own source") ||
			!strings.Contains(fix, "--replace") || !strings.Contains(fix, "Nothing was written") {
			t.Errorf("%s: error %v", c.name, e)
		}
	}
}

// The listing is read only when the read shows a transformation or eager that is not given: a
// preset with neither (or with them empty: null, "" or []) makes no listing call and sends none
// back; a given one is not looked up; with both given, no listing call.
func TestPresetMergeListOnlyWhenNeeded(t *testing.T) {
	t.Parallel()
	never := func(req *http.Request) bool { return req.URL.Path == "/v1_1/demo/upload_presets" }
	for _, c := range []struct {
		read  string
		given []string
		want  string
		list  bool
	}{
		{`{"settings":{"tags":["a"]}}`, []string{"--moderation", "manual"}, `{"tags":"a","moderation":"manual"}`, false},
		{`{"settings":{"transformation":"","eager":[],"tags":["a"]}}`, []string{"--moderation", "manual"}, `{"tags":"a","moderation":"manual"}`, false},
		{`{"settings":{"transformation":null,"eager":"","tags":["a"]}}`, []string{"--moderation", "manual"}, `{"tags":"a","moderation":"manual"}`, false},
		{`{"settings":{"transformation":[{"quality":"auto"}],"eager":[[{"width":10}]]}}`, []string{"--transformation", "w_5", "--eager", "w_6"},
			`{"eager":"w_6","transformation":"w_5"}`, false},
		{`{"name":"web-uploads","settings":{"transformation":[{"quality":"auto"}],"eager":[[{"width":10}]]}}`, []string{"--transformation", "w_5"},
			`{"eager":"w_10,f_auto","transformation":"w_5"}`, true},
	} {
		page := onePage(`{"name":"web-uploads","settings":{"transformation":"f_auto,q_auto","eager":"w_10,f_auto"}}`)
		got, api := apiRun(nil, listAnswers(c.read, 200, page), presetArgs(c.given...)...)
		listed := false
		for _, r := range api.requests() {
			listed = listed || never(r)
		}
		if raw := rawPutBody(api); got.code != 0 || raw != c.want || listed != c.list {
			t.Errorf("%s %q: exit %d listed %v PUT %s stderr %q", c.read, c.given, got.code, listed, raw, got.stderr)
		}
	}
}

// --replace sends only what is given: no read, no listing.
func TestPresetReplaceSkipsListing(t *testing.T) {
	t.Parallel()
	got, api := apiRun(nil, listAnswers(`{}`, 200), presetArgs("--replace", "--tags", "x")...)
	if raw := rawPutBody(api); got.code != 0 || methods(api) != "PUT" || raw != `{"tags":"x"}` {
		t.Errorf("exit %d requests %q PUT %s", got.code, methods(api), raw)
	}
}

// A dry run reads the preset and the listing, sends no write, and shows the merged request with
// the listed text; the tip says the text would be taken from the listing.
func TestPresetMergeListDryRun(t *testing.T) {
	t.Parallel()
	cases, _ := presetListRecording(t)
	c := cases["eager_chains"]
	got, api := apiRun(nil, listAnswers(string(c.Get), 200, onePage(string(c.List))),
		"api", "upload-presets", "update-upload-preset", "--name", "p_eager_chains", "--tags", "b", "--dry-run", "--json")
	if got.code != 0 || methods(api) != "GET GET" {
		t.Fatalf("exit %d requests %s stderr %q", got.code, requestLine(api), got.stderr)
	}
	var out struct {
		Method string         `json:"method"`
		Body   map[string]any `json:"body"`
	}
	if err := json.Unmarshal([]byte(got.stdout), &out); err != nil {
		t.Fatalf("stdout %q: %v", got.stdout, err)
	}
	if out.Method != "PUT" || out.Body["transformation"] != "f_auto" || out.Body["eager"] != "c_fill,w_100/jpg|sp_hd/m3u8" || out.Body["tags"] != "b" {
		t.Errorf("dry run %s", got.stdout)
	}
	tips, _ := summaryOfRun(t, got.stderr)["tips"].([]any)
	var texts []string
	for _, tip := range tips {
		texts = append(texts, tip.(string))
	}
	sort.Strings(texts)
	if len(texts) != 2 || texts[0] != "The transformation and eager text would be taken from the upload preset listing (list-upload-presets), not from its read, which does not include f_auto." {
		t.Errorf("tips %q", texts)
	}
}

// The help says where the transformation text comes from and the way out.
func TestPresetHelpNamesListing(t *testing.T) {
	t.Parallel()
	help := runArgs(presetArgs("--help"))
	for _, w := range []string{"takes the stored text from list-upload-presets", "--transformation and --eager", "--replace", "f_auto"} {
		if !strings.Contains(strings.Join(strings.Fields(help.stdout), " "), w) {
			t.Errorf("help lacks %q:\n%s", w, help.stdout)
		}
	}
}

// list-resources-by-asset-folder: it returns every resource type whatever resource_type is, and
// the flag's help says so.
func TestAssetFolderResourceTypeIgnored(t *testing.T) {
	t.Parallel()
	d, ok := helpFlagDescription(t, "--resource-type", "api", "assets", "list-resources-by-asset-folder", "--help", "--json")
	if !ok || !strings.HasPrefix(d, "This operation returns every resource type in the folder, whatever is given") {
		t.Errorf("--resource-type %q (found %v)", d, ok)
	}
}

// The preset is matched by its exact name: a name differing only by case, a longer name it is a
// prefix of, or a shorter one, is not it. A name listed twice with the same text is kept.
func TestPresetMergeListExactName(t *testing.T) {
	t.Parallel()
	read := `{"name":"web-uploads","settings":{"transformation":[{"quality":"auto"}]}}`
	others := []string{`{"name":"Web-Uploads","settings":{"transformation":"w_1"}}`, `{"name":"web-uploads-2","settings":{"transformation":"w_2"}}`,
		`{"name":"web","settings":{"transformation":"w_3"}}`, `{"name":"WEB-UPLOADS","settings":{"transformation":"w_4"}}`}
	got, api := apiRun(nil, listAnswers(read, 200, onePage(others...)), presetArgs("--tags", "x", "--json")...)
	if got.code != 6 || methods(api) != "GET GET" || !strings.Contains(errorOf(t, got.stderr)["message"].(string), "does not show the upload preset web-uploads") {
		t.Errorf("others only: exit %d requests %q stderr %q", got.code, methods(api), got.stderr)
	}
	mine := `{"name":"web-uploads","settings":{"transformation":"f_auto,q_auto"}}`
	page := onePage(append(append([]string{}, others[:2]...), mine, others[2], mine, others[3])...)
	got, api = apiRun(nil, listAnswers(read, 200, page), presetArgs("--tags", "x")...)
	if raw := rawPutBody(api); got.code != 0 || raw != `{"transformation":"f_auto,q_auto","tags":"x"}` {
		t.Errorf("among others: exit %d PUT %s stderr %q", got.code, raw, got.stderr)
	}
}

// Past the cap with a listing that never ends: ten calls, then the refusal, nothing written.
func TestPresetMergeListCapEndless(t *testing.T) {
	t.Parallel()
	read := `{"name":"web-uploads","settings":{"transformation":[{"quality":"auto"}]}}`
	n := 0
	respond := func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/v1_1/demo/upload_presets" {
			n++
			return jsonResponse(req, 200, fmt.Sprintf(`{"presets":[{"name":"p%d","settings":{}}],"next_cursor":"c%d"}`, n, n)), nil
		}
		if req.Method == http.MethodPut {
			t.Error("a PUT was sent")
		}
		return jsonResponse(req, 200, read), nil
	}
	got, api := apiRun(nil, respond, presetArgs("--tags", "x", "--json")...)
	e := errorOf(t, got.stderr)
	if got.code != 6 || methods(api) != "GET"+strings.Repeat(" GET", 10) || e["code"] != "API" ||
		e["message"] != "The upload preset's current transformation cannot be sent back safely: the upload preset web-uploads was not found within the first 5,000 listed "+
			"(10 pages of 500, the most read). Its read does not include f_auto, so the stored text is taken from list-upload-presets instead; nothing was written." ||
		!strings.HasPrefix(e["fix"].(string), "Nothing was written. Pass --transformation with the full value from your own source") {
		t.Errorf("exit %d requests %d error %v", got.code, len(api.requests()), e)
	}
}

// A listed name that differs only by spaces is not the preset; listed text with spaces at
// either end is sent byte for byte.
func TestPresetMergeListSpaces(t *testing.T) {
	t.Parallel()
	read := `{"name":"web-uploads","settings":{"transformation":[{"quality":"auto"}]}}`
	page := onePage(`{"name":"web-uploads ","settings":{"transformation":"w_1"}}`, `{"name":" web-uploads","settings":{"transformation":"w_2"}}`)
	got, api := apiRun(nil, listAnswers(read, 200, page), presetArgs("--tags", "x", "--json")...)
	if got.code != 6 || methods(api) != "GET GET" || !strings.Contains(errorOf(t, got.stderr)["message"].(string), "does not show the upload preset web-uploads") {
		t.Errorf("spaces in the name: exit %d requests %q stderr %q", got.code, methods(api), got.stderr)
	}
	page = onePage(`{"name":"web-uploads","settings":{"transformation":" q_auto,f_auto  "}}`)
	got, api = apiRun(nil, listAnswers(read, 200, page), presetArgs("--tags", "x")...)
	if raw := rawPutBody(api); got.code != 0 || raw != `{"transformation":" q_auto,f_auto  ","tags":"x"}` {
		t.Errorf("spaces in the text: exit %d PUT %q stderr %q", got.code, raw, got.stderr)
	}
}

// When the service rejects a merged update that carried text from the listing, the fix
// says so and names the flags to pass a corrected value (a stored t_name whose named
// transformation was deleted since is the likely case).
func TestPresetMergeListRejected(t *testing.T) {
	t.Parallel()
	read := `{"name":"web-uploads","settings":{"transformation":[{"transformation":["gone"]}],"eager":[[{"width":1}]],"tags":["a"]}}`
	page := onePage(`{"name":"web-uploads","settings":{"transformation":"t_gone","eager":"w_1"}}`)
	respond := func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPut {
			return jsonResponse(req, 400, `{"error":{"message":"Named transformation gone does not exist"}}`), nil
		}
		return listAnswers(read, 200, page)(req)
	}
	got, api := apiRun(nil, respond, presetArgs("--tags", "x", "--json")...)
	e := errorOf(t, got.stderr)
	fix := e["fix"].(string)
	if got.code != 6 || methods(api) != "GET GET PUT" || !strings.Contains(fix, "--dry-run to see them") ||
		!strings.Contains(fix, "The transformation and eager text came from list-upload-presets as stored; if it is no longer valid, pass --transformation and --eager with a corrected value.") {
		t.Errorf("exit %d requests %q error %v", got.code, methods(api), e)
	}
	// Nothing taken from the listing: the fix does not mention it.
	got, _ = apiRun(nil, func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPut {
			return jsonResponse(req, 400, `{"error":{"message":"bad"}}`), nil
		}
		return jsonResponse(req, 200, `{"settings":{"tags":["a"]}}`), nil
	}, presetArgs("--moderation", "manual", "--json")...)
	if fix := errorOf(t, got.stderr)["fix"].(string); strings.Contains(fix, "list-upload-presets") {
		t.Errorf("fix without listed text: %q", fix)
	}
}

// The service's read matches a name whatever its case and a trailing space (observed:
// GET upload_presets/<NAME> and <name >, both returned the preset). A read whose name
// differs from the one given is USAGE before the listing and the write, naming both.
func TestPresetMergeReadNameDiffers(t *testing.T) {
	t.Parallel()
	read := `{"name":"web-uploads","settings":{"transformation":[{"quality":"auto"}],"tags":["a"]}}`
	for _, given := range []string{"WEB-UPLOADS", "web-uploads "} {
		got, api := apiRun(nil, listAnswers(read, 200, onePage()), "api", "upload-presets", "update-upload-preset", "--name", given, "--tags", "x", "--json")
		e := errorOf(t, got.stderr)
		if got.code != 2 || methods(api) != "GET" || e["code"] != "USAGE" ||
			e["message"] != fmt.Sprintf("The service read the upload preset %q for the name %q given; a merge writes only the exact name it read, so nothing was written.", "web-uploads", given) ||
			e["fix"] != `Pass --name "web-uploads", the upload preset's exact name.` {
			t.Errorf("%q: exit %d requests %q error %v", given, got.code, methods(api), e)
		}
	}
	// A read with no name (or the same name) goes ahead.
	got, _ := apiRun(nil, listAnswers(`{"settings":{"tags":["a"]}}`, 200), presetArgs("--tags", "x")...)
	if got.code != 0 {
		t.Errorf("no name: exit %d stderr %q", got.code, got.stderr)
	}
}

// Nits: a listing whose presets is null, or whose next_cursor is not text, is malformed and
// refused as such; the listing refusals say nothing was written (reads were sent).
func TestPresetMergeListMalformed(t *testing.T) {
	t.Parallel()
	read := `{"name":"web-uploads","settings":{"transformation":[{"quality":"auto"}]}}`
	for _, c := range []struct{ page, want string }{
		{`{"presets":null}`, "the listing's presets is not a list"},
		{`{"presets":[],"next_cursor":5}`, "the listing's next_cursor is not text"},
		{`{"presets":[],"next_cursor":{"a":"b"}}`, "the listing's next_cursor is not text"},
	} {
		got, api := apiRun(nil, listAnswers(read, 200, c.page), presetArgs("--tags", "x", "--json")...)
		e := errorOf(t, got.stderr)
		if got.code != 6 || methods(api) != "GET GET" || !strings.Contains(e["message"].(string), c.want) ||
			!strings.HasSuffix(e["message"].(string), "nothing was written.") || !strings.HasPrefix(e["fix"].(string), "Nothing was written.") {
			t.Errorf("%s: exit %d requests %q error %v", c.page, got.code, methods(api), e)
		}
	}
	// next_cursor null is the last page.
	got, _ := apiRun(nil, listAnswers(read, 200, `{"presets":[{"name":"web-uploads","settings":{"transformation":"q_auto"}}],"next_cursor":null}`), presetArgs("--tags", "x")...)
	if got.code != 0 {
		t.Errorf("null cursor: exit %d stderr %q", got.code, got.stderr)
	}
}

// The help says the listing costs one call per 500 presets, up to 10.
func TestPresetHelpListCalls(t *testing.T) {
	t.Parallel()
	help := strings.Join(strings.Fields(runArgs(presetArgs("--help")).stdout), " ")
	if !strings.Contains(help, "one call per 500 presets, at most 10") {
		t.Errorf("help:\n%s", help)
	}
}
