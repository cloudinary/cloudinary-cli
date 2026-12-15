package upload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
	engine "github.com/cloudinary/cloudinary-cli/v2/internal/core/upload"
)

// A dry run with --preset reads the preset (GET upload_presets/<name>, a read, which a dry run
// sends) so its rows show what the preset would apply. A row shows as fact only what was
// checked against the service; anything else is left as a dry run without the preset shows it,
// with a warning saying which settings are not reflected. transformation and eager are named,
// never read: a read of them does not include f_auto (testdata/recordings/api).
//
// The read is advisory: sent once (never resent, a rate limit never waited out), limited to 15
// seconds or --timeout when shorter, and any failure keeps the rows a dry run without the read
// shows, with a warning. A 404 is the exception: the preset does not exist, which a real upload
// fails on, so each file fails as it would (an upload naming a missing preset is answered HTTP
// 400 "Upload preset not found.", API).
//
// What the service does with a preset and the parameters cld sends, observed
// against a product environment in dynamic folder mode (sent: what the upload sends; the
// result is the stored asset):
//
//	preset                                   sent                    public ID      asset_folder
//	folder=pf                                -                       pf/<name>      pf
//	folder=pf                                folder=uf               uf/<name>      uf
//	folder=pf, public_id_prefix=pre          -                       pre/<name>     pf
//	public_id_prefix=pre                     -                       pre/<name>     ""
//	public_id_prefix=pre                     folder=uf, public_id=x  pre/x          uf
//	asset_folder=presetaf                    -                       <name>         presetaf
//	asset_folder=presetaf                    asset_folder=explicitaf <name>         explicitaf
//	asset_folder=presetaf                    folder=explicitfolder   explicitfolder/<name> presetaf
//	asset_folder=af, use_af_prefix=true      -                       af/<name>      af
//	asset_folder=af, use_af_prefix=true      public_id=my/id         af/my/id       af
//	asset_folder=af, use_af_prefix=true      folder=uf               uf/<name>      af
//	asset_folder=af, use_af_prefix=true      asset_folder=zz         zz/<name>      zz
//	asset_folder=af, use_af_prefix, prefix=pre -                     pre/<name>     af
//	public_id=r3ppresetpid                   -                       r3ppresetpid   ""
//	filename_override=r3pzzz, type=authenticated, display_name=dn
//	                                         -                       r3pzzz (type authenticated, display_name dn)
//	the same                                 type=private            type private
//	overwrite=true, use_filename=false, unique_filename=true, tags=a
//	                                         use_filename=1, unique_filename=0, overwrite=0, tags=b
//	                                                                 <name>, tags [b]; a second upload of
//	                                                                 other bytes answered existing, unchanged
//	access_control=<JSON text>               -                       the preset's access_control
//	the same                                 access_control=<token>  the sent one
//
// (use_af_prefix is use_asset_folder_as_public_id_prefix.) So the values cld sends for
// use_filename, unique_filename and overwrite replace the preset's, a sent tags replaces the
// preset's (not merged), and a sent value replaces the preset's value of the same setting. The
// read gives booleans as JSON true and false. Combinations not in the table (for example
// folder with asset_folder in one preset, public_id_prefix with a sent asset_folder, a preset's
// public_id with anything that names a folder) and any other folder mode are not computed.

// presetInfo is what the dry run learned about the preset.
type presetInfo struct {
	name string
	// settings are the preset's settings; nil when it could not be read.
	settings map[string]any
	// missing is the error each file fails with when the preset does not exist.
	missing *clierr.Error
	// warning is set when the preset could not be read.
	warning string
	// mode is the product environment's folder mode, read only when the preset has a naming
	// setting; "" when unread or unknown.
	mode assets.FolderMode
	// modeWhy says why the mode is unknown, when it was read and failed.
	modeWhy string
}

// presetUnread are the settings named but never read.
var presetUnread = []string{"transformation", "eager"}

// presetNaming are the preset settings that name the asset or its folder.
var presetNaming = []string{"public_id_prefix", "folder", "asset_folder", "use_asset_folder_as_public_id_prefix",
	"public_id", "filename_override"}

// presetUnmodelled are preset settings that can change the public ID or resource type that the
// dry run does not model: a warning names them when the preset has them.
var presetUnmodelled = []string{"resource_type", "format", "discard_original_filename"}

// cldSent are the parameters cld sends on its own (the safe defaults): their values replace
// the preset's.
var cldSent = []string{"use_filename", "unique_filename", "overwrite"}

// readPreset reads the preset named o.Preset for a dry run, each read limited to limit, and,
// when the preset has a setting that names the asset, the folder mode (GET config), the only
// mode the naming was checked in being dynamic.
func (o *Options) readPreset(ctx context.Context, cl *transport.Client, cloud string, limit time.Duration) *presetInfo {
	info := &presetInfo{name: o.Preset}
	settings, why, notFound := ReadPresetSettings(ctx, cl, cloud, o.Preset, limit)
	switch {
	case notFound:
		// What the upload itself is answered: HTTP 400, API. The status is
		// the one a real upload gets, so the item is not taken for a passing failure.
		m := clierr.New(clierr.API, "Upload preset "+o.Preset+" does not exist (its read answered 404), "+
			"so a real upload would be rejected (HTTP 400): Upload preset not found.")
		m.Fix = "Upload preset " + o.Preset + " does not exist: list the presets with cld api upload-presets list-upload-presets, then pass an existing --preset."
		m.HTTPStatus = http.StatusBadRequest
		info.missing = m
		return info
	case settings == nil:
		info.warning = "Upload preset " + o.Preset + " could not be read (" + why +
			"), so these rows do not reflect its settings; a real upload applies them."
		return info
	}
	info.settings = settings
	if slices.ContainsFunc(presetNaming, func(k string) bool { return setting(settings, k) }) {
		info.mode, info.modeWhy = readFolderMode(ctx, cl, cloud, limit)
	}
	return info
}

// ReadPresetSettings reads upload preset name once (GET upload_presets/<name>: sent once, never
// resent, a rate limit never waited out, limited to limit) and returns its settings. When it
// cannot be read, settings is nil and why says why (notFound is set on a 404). cld upload's dry
// run and cld sync (dynamic folder mode) use it.
func ReadPresetSettings(ctx context.Context, cl *transport.Client, cloud, name string, limit time.Duration) (settings map[string]any, why string, notFound bool) {
	pth, err := assets.Path(cloud, "upload_presets", name)
	if err != nil {
		return nil, "its name cannot be part of an address", false
	}
	resp, err := cl.Do(ctx, transport.Request{Method: http.MethodGet, Path: pth, Auth: transport.AuthBasic,
		Once: true, Timeout: limit})
	if err != nil {
		var e *clierr.Error
		if !errors.As(err, &e) || e == nil {
			return nil, err.Error(), false
		}
		if e.Code == clierr.NotFound {
			return nil, "its read answered 404: it does not exist", true
		}
		return nil, string(e.Code) + ": " + strings.TrimSuffix(e.Message, "."), false
	}
	m, err := assets.Decode(resp.Body)
	if err != nil {
		return nil, "API: the answer is not a JSON object", false
	}
	settings, ok := m["settings"].(map[string]any)
	if !ok {
		return nil, "the answer has no settings", false
	}
	return settings, "", false
}

// PresetSetting is setting for other packages: whether the preset's settings set key to a
// value that does something (not null or empty; a boolean setting on).
func PresetSetting(settings map[string]any, key string) bool { return setting(settings, key) }

// readFolderMode reads the folder mode as assets.ResolveFolderMode does, but advisory: sent
// once, limited to limit; "" and why on any failure.
func readFolderMode(ctx context.Context, cl *transport.Client, cloud string, limit time.Duration) (assets.FolderMode, string) {
	pth, err := assets.Path(cloud, "config")
	if err != nil {
		return "", "the cloud name cannot be part of an address"
	}
	resp, err := cl.Do(ctx, transport.Request{Method: http.MethodGet, Path: pth, Auth: transport.AuthBasic,
		Query: []transport.Pair{{Key: "settings", Value: "true"}}, Once: true, Timeout: limit})
	if err != nil {
		var e *clierr.Error
		if errors.As(err, &e) && e != nil {
			return "", "its read failed: " + string(e.Code)
		}
		return "", "its read failed"
	}
	m, err := assets.Decode(resp.Body)
	if err != nil {
		return "", "its read is not a JSON object"
	}
	st, _ := m["settings"].(map[string]any)
	mode, _ := st["folder_mode"].(string)
	switch fm := assets.FolderMode(strings.ToLower(mode)); fm {
	case assets.FolderFixed, assets.FolderDynamic:
		return fm, ""
	}
	return "", "the service did not say"
}

// setting reports whether the preset sets key to a value that does something: not null, "",
// an empty list or object, and for a boolean setting on (see truthy).
func setting(settings map[string]any, key string) bool {
	v, ok := settings[key]
	if !ok {
		return false
	}
	if _, isBool := v.(bool); isBool || slices.Contains(boolSettings, key) {
		return truthy(v)
	}
	return present(v)
}

// boolSettings are the preset settings read as booleans.
var boolSettings = []string{"use_asset_folder_as_public_id_prefix", "discard_original_filename", "overwrite",
	"use_filename", "unique_filename"}

// presetPlan is a dry-run row's values with the preset applied, and what the summary says of
// them.
type presetPlan struct {
	// publicID is the planned public ID; idSet is false when the preset leaves it as without.
	publicID string
	idSet    bool
	// The row's fields the preset sets; nil leaves the field as without the preset.
	assetFolder, typ, accessControl, displayName any
	// shown are the preset settings that set a row value; user and cld the preset settings the
	// command line and cld's own parameters replace.
	shown, user, cld []string
	// warnings say what the rows do not reflect.
	warnings []string
	// unreflected says why the preset's naming settings (naming) are not reflected in this row;
	// "" when they are or there are none. nameless marks a source without a file name.
	unreflected string
	naming      []string
	nameless    bool
	// shownSet are the preset settings this row's values come from, for the tip.
	shownSet map[string]bool
}

// applyPreset plans the row of it from the parameters p the upload sends and the preset's
// settings, following the table at the top of this file: only what was checked is computed.
func (o *Options) applyPreset(it item, p engine.Params, info *presetInfo) presetPlan {
	settings := info.settings
	sent := map[string]any{}
	for _, x := range p {
		sent[x.Key] = x.Value
	}
	str := func(m map[string]any, k string) string { v, _ := m[k].(string); return strings.Trim(v, "/") }
	var plan presetPlan
	shown := map[string]bool{}
	for k := range settings {
		_, isSent := sent[k]
		switch {
		case !isSent:
		case slices.Contains(cldSent, k) && !o.userSet(k):
			plan.cld = append(plan.cld, k)
		default:
			plan.user = append(plan.user, k)
		}
	}

	// The public ID and asset folder.
	var naming []string
	for _, k := range presetNaming {
		if setting(settings, k) {
			naming = append(naming, k)
		}
	}
	if len(naming) > 0 {
		o.applyNaming(it, sent, settings, naming, info, &plan, shown, str)
	}

	if _, isSent := sent["type"]; !isSent && setting(settings, "type") {
		plan.typ, shown["type"] = settings["type"], true
	}
	if _, isSent := sent["access_control"]; !isSent && setting(settings, "access_control") {
		plan.accessControl, shown["access_control"] = jsonValue(settings["access_control"]), true
	}
	if _, isSent := sent["display_name"]; !isSent && setting(settings, "display_name") {
		plan.displayName, shown["display_name"] = settings["display_name"], true
	}
	var unmodelled []string
	for _, k := range presetUnmodelled {
		if setting(settings, k) {
			if _, isSent := sent[k]; !isSent {
				unmodelled = append(unmodelled, k)
			}
		}
	}
	if len(unmodelled) > 0 {
		plan.warnings = append(plan.warnings, "The public IDs shown do not account for upload preset "+info.name+"'s "+
			joinWords(unmodelled)+": "+itsEffect(len(unmodelled))+" was not checked against the service.")
	}
	for _, k := range append(append([]string{}, presetNaming...), "type", "access_control", "display_name") {
		if shown[k] {
			plan.shown = append(plan.shown, k)
		}
	}
	plan.shownSet = shown
	slices.Sort(plan.user)
	slices.Sort(plan.cld)
	return plan
}

// itsEffect is "its effect" or "their effect".
func itsEffect(n int) string {
	if n == 1 {
		return "its effect"
	}
	return "their effect"
}

// namingRule is one row of the probe table at the top of this file: what a combination of the
// preset's naming settings and the naming options the upload sends gives, for an image or a
// video file.
type namingRule struct {
	// id builds the public ID from the context; af is the asset folder the row shows ("" for
	// as without the preset).
	id, af func(c namingCtx) string
	// shown are the preset settings the row's values come from.
	shown []string
}

// namingCtx holds the values a rule reads: the preset's (pf folder, pp public_id_prefix, paf
// asset_folder, ppid public_id, pfo filename_override), the sent ones (sf folder, saf
// asset_folder, spid public_id) and n, the planned name (of the file, or of pfo).
type namingCtx struct{ pf, pp, paf, ppid, pfo, sf, saf, spid, n string }

// namingRules is the allow-list: a key is the preset's naming settings and the sent naming
// options, each set sorted, "preset settings|sent options". Only these combinations compute,
// each exactly as observed (dynamic folder mode, image files); any other,
// even one whose parts each appear here, shows the row as without the preset, with a warning.
var namingRules = map[string]namingRule{
	"folder|":                           {func(c namingCtx) string { return c.pf + "/" + c.n }, func(c namingCtx) string { return c.pf }, []string{"folder"}},
	"folder|folder":                     {func(c namingCtx) string { return c.sf + "/" + c.n }, nil, nil},
	"folder,public_id_prefix|":          {func(c namingCtx) string { return c.pp + "/" + c.n }, func(c namingCtx) string { return c.pf }, []string{"public_id_prefix", "folder"}},
	"public_id_prefix|":                 {func(c namingCtx) string { return c.pp + "/" + c.n }, nil, []string{"public_id_prefix"}},
	"public_id_prefix|folder,public_id": {func(c namingCtx) string { return c.pp + "/" + c.spid }, nil, []string{"public_id_prefix"}},
	"asset_folder|":                     {func(c namingCtx) string { return c.n }, func(c namingCtx) string { return c.paf }, []string{"asset_folder"}},
	"asset_folder|asset_folder":         {func(c namingCtx) string { return c.n }, nil, nil},
	"asset_folder|folder":               {func(c namingCtx) string { return c.sf + "/" + c.n }, func(c namingCtx) string { return c.paf }, []string{"asset_folder"}},
	"asset_folder,use_asset_folder_as_public_id_prefix|": {func(c namingCtx) string { return c.paf + "/" + c.n },
		func(c namingCtx) string { return c.paf }, []string{"asset_folder", "use_asset_folder_as_public_id_prefix"}},
	"asset_folder,use_asset_folder_as_public_id_prefix|public_id": {func(c namingCtx) string { return c.paf + "/" + c.spid },
		func(c namingCtx) string { return c.paf }, []string{"asset_folder", "use_asset_folder_as_public_id_prefix"}},
	"asset_folder,use_asset_folder_as_public_id_prefix|folder": {func(c namingCtx) string { return c.sf + "/" + c.n },
		func(c namingCtx) string { return c.paf }, []string{"asset_folder"}},
	"asset_folder,use_asset_folder_as_public_id_prefix|asset_folder": {func(c namingCtx) string { return c.saf + "/" + c.n },
		nil, []string{"use_asset_folder_as_public_id_prefix"}},
	"asset_folder,public_id_prefix,use_asset_folder_as_public_id_prefix|": {func(c namingCtx) string { return c.pp + "/" + c.n },
		func(c namingCtx) string { return c.paf }, []string{"public_id_prefix", "asset_folder"}},
	"public_id|":         {func(c namingCtx) string { return c.ppid }, nil, []string{"public_id"}},
	"filename_override|": {func(c namingCtx) string { return c.n }, nil, []string{"filename_override"}},
}

// namingKey is the allow-list key of the preset's naming settings and the sent naming options.
func namingKey(preset, sent []string) string {
	p, s := slices.Clone(preset), slices.Clone(sent)
	slices.Sort(p)
	slices.Sort(s)
	return strings.Join(p, ",") + "|" + strings.Join(s, ",")
}

// namingAllowed reports whether the combination is a row of the allow-list.
func namingAllowed(preset, sent []string) bool {
	_, ok := namingRules[namingKey(preset, sent)]
	return ok
}

// sentNaming are the upload options that name the asset or its folder; any of them sent beside
// a preset's naming settings takes part in the allow-list key.
var sentNaming = []string{"folder", "asset_folder", "public_id", "public_id_prefix",
	"use_asset_folder_as_public_id_prefix", "filename_override"}

// sentNamingChanges are --param options that may change the public ID beside a preset's naming
// settings, none of them in a probed row: given with a value other than cld's own, each takes
// part in the allow-list key, so the row is not computed.
var sentNamingChanges = []string{"use_filename", "unique_filename", "format", "discard_original_filename"}

// namingChanges are the sentNamingChanges the command line gives with a value other than cld's
// own (use_filename on, unique_filename off) or the service's default (discard_original_filename
// off, format none): a value the service is not sure to read counts as a change. format and
// discard_original_filename on a file sure to be an image are not: observed to
// leave an image's public ID alone.
func (o *Options) namingChanges(it item, sent map[string]any) []string {
	image := o.sureMedia(it) && assets.PlannedResourceType(sourceName(it), o.resourceType()) == "image"
	var out []string
	for _, k := range sentNamingChanges {
		if !o.userSet(k) || image && (k == "format" || k == "discard_original_filename") {
			continue
		}
		v := sent[k]
		on, read := assets.WireBool(v)
		switch k {
		case "use_filename":
			if read && on {
				continue
			}
		case "unique_filename", "discard_original_filename":
			if read && !on {
				continue
			}
		case "format":
			if s, _ := v.(string); s == "" {
				continue
			}
		}
		out = append(out, k)
	}
	return out
}

// applyNaming sets plan's public ID and asset folder from the preset's naming settings when
// the combination is in namingRules and the file is sure to be an image or a video (the only
// kind the rows were checked with); otherwise plan.unreflected says why, and the row stays as
// without the preset.
func (o *Options) applyNaming(it item, sent, settings map[string]any, naming []string, info *presetInfo,
	plan *presetPlan, shown map[string]bool, str func(map[string]any, string) string) {
	plan.naming = naming
	switch info.mode {
	case assets.FolderDynamic:
	case assets.FolderFixed:
		plan.unreflected = "their effect was checked in dynamic folder mode only, and this product environment uses fixed folders"
		return
	default:
		why := "the folder mode could not be read"
		if info.modeWhy != "" {
			why += " (" + info.modeWhy + ")"
		}
		plan.unreflected = why + ", and their effect was checked in dynamic folder mode only"
		return
	}
	var sentKeys []string
	for _, k := range sentNaming {
		if v, ok := sent[k]; ok && v != nil && v != "" {
			sentKeys = append(sentKeys, k)
		}
	}
	sentKeys = append(sentKeys, o.namingChanges(it, sent)...)
	name := sourceName(it)
	pfo := str(settings, "filename_override")
	rule, ok := namingRules[namingKey(naming, sentKeys)]
	switch {
	case name == "":
		plan.unreflected, plan.nameless = "it has no file name to plan from", true
		return
	case !o.sureMedia(it):
		plan.unreflected = "their effect was checked with image files only, and this file may be stored as a raw file"
		return
	case !ok:
		plan.unreflected = "this combination of preset settings and sent options was not checked against the service"
		return
	case pfo != "" && path.Ext(pfo) != "":
		plan.unreflected = "filename_override was checked only without an extension in it"
		return
	}
	n := name
	if pfo != "" {
		n = pfo
	}
	c := namingCtx{pf: str(settings, "folder"), pp: str(settings, "public_id_prefix"), paf: str(settings, "asset_folder"),
		ppid: str(settings, "public_id"), pfo: pfo, sf: str(sent, "folder"), saf: str(sent, "asset_folder"),
		spid: str(sent, "public_id"), n: o.plannedName(n, sent)}
	if c.n == "" && c.ppid == "" && c.spid == "" {
		plan.unreflected, plan.nameless = "it has no file name to plan from", true
		return
	}
	plan.publicID, plan.idSet = rule.id(c), true
	if rule.af != nil {
		plan.assetFolder = rule.af(c)
	}
	for _, k := range rule.shown {
		shown[k] = true
	}
}

// sureMedia reports whether it is sure to be stored as an image or a video: --resource-type
// image or video, or auto with an extension of the published image and video tables.
func (o *Options) sureMedia(it item) bool {
	switch rt := o.resourceType(); rt {
	case "image", "video":
		return true
	case DefaultResourceType:
		return assets.MediaType(path.Ext(sourceName(it))) != ""
	}
	return false
}

// presetRowFields are the row fields each preset setting the tip names sets: the naming
// settings the public ID (folder and asset_folder the asset folder too), the others their own.
var presetRowFields = map[string][]string{
	"public_id_prefix": {assets.FieldPublicID}, "use_asset_folder_as_public_id_prefix": {assets.FieldPublicID},
	"public_id": {assets.FieldPublicID}, "filename_override": {assets.FieldPublicID},
	"folder": {assets.FieldPublicID, assets.FieldAssetFolder}, "asset_folder": {assets.FieldAssetFolder},
	"type": {assets.FieldType}, "access_control": {FieldAccessControl}, "display_name": {assets.FieldDisplayName},
}

// presetTip is the summary's tip on what the preset read did to the rows. A setting is listed
// as shown when it set a value in every row ("these rows show"), or in some ("some rows show");
// as replaced only when it is replaced in every row and set no value in any. The tip says the
// rows show those settings only when the run's output does (output.FieldTip): the default
// columns do not include them, so there it names them and says how to see them.
func presetTip(info *presetInfo, plans []presetPlan, sentFolder bool) output.FieldTip {
	every := func(get func(presetPlan) []string) []string {
		if len(plans) == 0 {
			return nil
		}
		var out []string
		for _, k := range get(plans[0]) {
			if !slices.ContainsFunc(plans[1:], func(pl presetPlan) bool { return !slices.Contains(get(pl), k) }) {
				out = append(out, k)
			}
		}
		return out
	}
	some := func(get func(presetPlan) []string) []string {
		var out []string
		for _, pl := range plans {
			for _, k := range get(pl) {
				if !slices.Contains(out, k) {
					out = append(out, k)
				}
			}
		}
		return out
	}
	shownSome := some(func(p presetPlan) []string { return p.shown })
	shownEvery := every(func(p presetPlan) []string { return p.shown })
	var user, cld []string
	for _, k := range every(func(p presetPlan) []string { return p.user }) {
		if !slices.Contains(shownSome, k) {
			user = append(user, k)
		}
	}
	for _, k := range every(func(p presetPlan) []string { return p.cld }) {
		if !slices.Contains(shownSome, k) {
			cld = append(cld, k)
		}
	}
	slices.Sort(user)
	slices.Sort(cld)
	order := append(append([]string{}, presetNaming...), "type", "access_control", "display_name")
	var shown, partly []string
	for _, k := range order {
		switch {
		case slices.Contains(shownEvery, k):
			shown = append(shown, k)
		case slices.Contains(shownSome, k):
			partly = append(partly, k)
		}
	}
	// replacedSomewhere are settings some row replaced: not named among the others.
	replacedSomewhere := append(some(func(p presetPlan) []string { return p.user }), some(func(p presetPlan) []string { return p.cld })...)
	var others, unread []string
	for k := range info.settings {
		switch {
		case slices.Contains(user, k), slices.Contains(cld, k), slices.Contains(shownSome, k), slices.Contains(replacedSomewhere, k):
		case slices.Contains(presetUnread, k):
			if present(info.settings[k]) {
				unread = append(unread, k)
			}
		case slices.Contains(presetNaming, k), slices.Contains(presetUnmodelled, k):
			// Named in the rows or in a warning.
		case setting(info.settings, k) || present(info.settings[k]) && !isFalse(info.settings[k]):
			others = append(others, k)
		}
	}
	slices.Sort(others)
	slices.SortFunc(unread, func(a, b string) int { return slices.Index(presetUnread, a) - slices.Index(presetUnread, b) })

	head := "Read upload preset " + info.name + ": "
	tip := head
	var sets string // what it sets, for the wording when the output does not show it
	switch {
	case len(shown) == 0 && len(partly) == 0:
		tip += "none of its settings change these rows."
	case len(shown) == 0:
		tip += "some rows show its " + joinWords(partly) + "."
		sets = "it sets " + joinWords(partly) + " on some of these rows"
	case len(partly) == 0:
		tip += "these rows show its " + joinWords(shown) + "."
		sets = "it sets " + joinWords(shown) + " on these rows"
	default:
		tip += "these rows show its " + joinWords(shown) + ", and some rows its " + joinWords(partly) + "."
		sets = "it sets " + joinWords(shown) + " on these rows, and " + joinWords(partly) + " on some"
	}
	var rest string
	if len(cld) > 0 {
		rest += " The values cld sends for " + joinWords(cld) + " replace the preset's (checked against the service)."
	}
	if len(user) > 0 {
		rest += " The command line replaces its " + joinWords(user)
		if slices.Contains(user, "tags") {
			rest += " (tags are replaced, not merged)"
		}
		rest += "."
	}
	if !sentFolder && !setting(info.settings, "asset_folder") && !setting(info.settings, "folder") {
		rest += " It sets no asset_folder or folder."
	}
	if len(others) > 0 {
		rest += " Not shown in the rows: its " + joinWords(others) + "."
	}
	if len(unread) == 1 {
		rest += " It has " + unread[0] + ", applied on upload; this dry run does not read it."
	} else if len(unread) > 1 {
		rest += " It has " + joinWords(unread) + ", applied on upload; this dry run does not read them."
	}
	var fields []string
	for _, k := range append(append([]string{}, shown...), partly...) {
		for _, f := range presetRowFields[k] {
			if !slices.Contains(fields, f) {
				fields = append(fields, f)
			}
		}
	}
	ft := output.FieldTip{Fields: fields, Keep: []string{assets.FieldPublicID}, Shown: tip + rest, Rest: rest}
	if len(fields) > 0 {
		ft.Lead = head + sets + ";"
	}
	return ft
}

// isFalse reports whether v is a boolean false as the read gives it.
func isFalse(v any) bool {
	b, ok := v.(bool)
	return ok && !b
}

// present reports whether v is a setting worth naming: not null, "", an empty list or object.
func present(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	return true
}

// truthy reads a boolean setting: true, "true", 1 or "1" (the read gives JSON true and false,
// observed; the other forms are what a write takes).
func truthy(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x == "true" || x == "1"
	case json.Number:
		return x.String() == "1"
	case float64:
		return x == 1
	}
	return false
}

// jsonValue is v, or, when v is text holding JSON (a preset's access_control is JSON text),
// the JSON it holds, numbers kept exact, so the row shows what the upload's answer would.
func jsonValue(v any) any {
	s, ok := v.(string)
	if !ok {
		return v
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(s)))
	dec.UseNumber()
	var out any
	if err := dec.Decode(&out); err != nil || dec.More() {
		return v
	}
	return out
}

// joinWords is "a", "a and b" or "a, b and c".
func joinWords(words []string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// rawExtensionUnseen reports whether a dry run's explicit public ID of it may be missing the
// extension the service appends to a raw file and cannot be planned here: a remote source (the
// service names a raw file from what it fetches: an address's path, such as get.php?f=a.csv, is
// no guide) that is raw, or auto without an image or video extension.
func (o *Options) rawExtensionUnseen(it item) bool {
	if o.PublicID == "" || !it.remote {
		return false
	}
	switch o.resourceType() {
	case "raw":
		return true
	case DefaultResourceType:
		return assets.MediaType(path.Ext(sourceName(it))) == ""
	}
	return false
}

// userSet reports whether the command line set the upload parameter key: --overwrite for
// overwrite, or a --param.
func (o *Options) userSet(key string) bool {
	if key == "overwrite" && o.Overwrite {
		return true
	}
	return slices.ContainsFunc(o.Params, func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return strings.TrimSpace(k) == key
	})
}

// presetWarnings are the run's warnings on what the rows do not reflect of the preset's naming:
// one per reason, naming the rows when only some are concerned; and, with several files, the
// warning that a preset public_id or filename_override names every file the same.
func (o *Options) presetWarnings(info *presetInfo, outcomes []outcome) []string {
	var out []string
	type group struct {
		naming []string
		files  []string
	}
	groups := map[string]*group{}
	var whys []string
	total := 0
	for _, oc := range outcomes {
		if oc.preset == nil {
			continue
		}
		total++
		why := oc.preset.unreflected
		if why == "" {
			continue
		}
		g := groups[why]
		if g == nil {
			g = &group{naming: oc.preset.naming}
			groups[why] = g
			whys = append(whys, why)
		}
		src := oc.item.source
		if strings.HasPrefix(strings.ToLower(src), "data:") {
			src = "a data: source"
		}
		g.files = append(g.files, src)
	}
	for _, why := range whys {
		g := groups[why]
		if len(g.files) == total {
			out = append(out, "The public IDs and asset folders shown do not reflect upload preset "+info.name+"'s "+
				joinWords(g.naming)+": "+why+"; they are shown as without the preset.")
			continue
		}
		files := g.files
		more := ""
		if len(files) > 3 {
			more = fmt.Sprintf(" and %d more", len(files)-3)
			files = files[:3]
		}
		subject, verb := "The public ID and asset folder of ", " do not reflect "
		out = append(out, subject+joinWords(files)+more+verb+"upload preset "+info.name+"'s "+
			joinWords(g.naming)+": "+why+"; those rows are shown as without the preset.")
	}
	if len(outcomes) > 1 {
		var named []string
		for _, k := range []string{"public_id", "filename_override"} {
			if setting(info.settings, k) {
				named = append(named, k)
			}
		}
		if len(named) > 0 {
			then := "a real run stores the first and reports the rest as existing (overwrite is off)"
			if o.Overwrite {
				then = "a real run stores each over the one before, keeping the last"
			}
			out = append(out, "Upload preset "+info.name+" sets "+joinWords(named)+
				", so every file would get the same public ID (within one folder): "+then+".")
		}
	}
	return out
}
