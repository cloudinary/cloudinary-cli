package synccmd

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/compat"
	uploadcmd "github.com/cloudinary/cloudinary-cli/v2/internal/commands/upload"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/syncplan"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
	engine "github.com/cloudinary/cloudinary-cli/v2/internal/core/upload"
)

// Dynamic folder mode: how sync plans the public IDs of uploads named after their files.
//
// An upload normally gets a random public ID. With use_filename on and unique_filename off (from
// -o, -O or the upload preset), or with a public_id, it is named, and two uploads, or an upload
// and an asset that stays, can get one public ID: the later replaces the earlier. Sync plans
// those IDs as observed against a product environment in dynamic folder mode
// (sent: use_filename=1, unique_filename=0, use_filename_as_display_name=1 and asset_folder, as
// sync sends them; images):
//
//	sent                                                     public ID
//	asset_folder=T                                           <name>
//	asset_folder=T, folder=F                                 F/<name>
//	public_id=P, folder=F                                    F/P
//	asset_folder=r4p, use_asset_folder_as_public_id_prefix   r4p/<name>
//	asset_folder=r4p/sub, the same                           r4p/sub/<name>
//	asset_folder=r4p or r4p/sub, public_id_prefix=r4site      r4site/<name>
//	both prefix options                                      r4site/<name> (the prefix wins)
//	upload_preset with use_filename on, unique_filename off  <name> (none sent; random without them)
//	public_id=<existing>, overwrite=1, asset_folder          replaced in place (same asset_id)
//	public_id=r4qr.txt, format=txt, raw r4qr.csv             r4qr.txt (in place)
//	overwrite=0, an asset in another asset folder has <name> existing: true; asset unchanged,
//	                                                         left in its asset folder
//	overwrite=0, the same request again with other bytes     existing: true; the answer is the
//	                                                         stored asset (its asset_folder,
//	                                                         display_name, etag, version, bytes)
//	asset_folder="r4z dir", the asset folder as prefix       "r4z dir/r4zb" (a prefix is kept as
//	public_id_prefix="r4 site"                               given: "r4 site/r4zc"; not cleaned)
//
// format leaves an image's ID alone and replaces a raw file's extension; filename_override and
// use_filename leave an explicit public_id alone. Anything else (a prefix with a folder option,
// a prefix on a raw file, the asset folder as prefix with no asset folder, filename_override
// naming every file, a preset's folder, public_id_prefix, public_id, filename_override, format
// or resource_type) is not planned: the run is refused before anything is written.

// dynPreset is what a dynamic-folder-mode run read of -o upload_preset.
type dynPreset struct {
	name string
	// settings are the preset's settings; nil when it could not be read.
	settings map[string]any
}

// replaces reports whether the upload of it replaces, in dynamic folder mode, the asset the plan
// matched to its file (sent with that asset's public ID).
func replaces(it syncplan.Item) bool {
	return it.Replace != nil && it.Replace.PublicID != ""
}

// sentUpload reports whether it is an upload that is sent: a local file with content.
func sentUpload(it syncplan.Item) bool {
	return it.Action == syncplan.Upload && it.Local != nil && !emptyUpload(it)
}

// readPreset reads -o upload_preset once, in dynamic folder mode, when anything is to be
// uploaded (GET upload_presets/<name>, sent once, limited to 15 seconds or --timeout when
// shorter; a dry run sends it too). A preset that cannot be read is warned about: sync cannot
// check public-ID collisions for it. The account's default preset is not read.
func (r *run) readPreset(plan syncplan.Plan) {
	if r.mode != syncplan.ModeDynamic || !r.userSets("upload_preset") {
		return
	}
	any := false
	for _, it := range plan.Items {
		any = any || sentUpload(it)
	}
	if !any {
		return
	}
	params, _, err := compat.OldUploadOptions(nil, r.o.Optional, r.o.OptionalParsed)
	if err != nil {
		return
	}
	v := pairValue(params, "upload_preset")
	name, ok := v.(string)
	r.preset = &dynPreset{name: fmt.Sprint(v)}
	why := "its name is not one text value"
	if ok && name != "" {
		limit := uploadcmd.AdvisoryTimeout
		if o := r.rc.Options; o.TimeoutSet && o.Timeout > 0 && o.Timeout < limit {
			limit = o.Timeout
		}
		r.preset.settings, why, _ = uploadcmd.ReadPresetSettings(r.ctx, r.cl, r.creds.CloudName, name, limit)
	}
	if r.preset.settings == nil {
		r.warnings = append(r.warnings, "Upload preset "+r.preset.name+" could not be read ("+why+"), so sync cannot "+
			"check public-ID collisions for it: if it names uploads after their files, one upload can replace another.")
	}
}

// presetHas reports whether the read preset sets key to a value that does something.
func (r *run) presetHas(key string) bool {
	return r.preset != nil && r.preset.settings != nil && uploadcmd.PresetSetting(r.preset.settings, key)
}

// presetUnread reports whether -o upload_preset was given and could not be read.
func (r *run) presetUnread() bool {
	return r.preset != nil && r.preset.settings == nil
}

// isNamed reports whether an upload sending params gets a public ID that is not random: a
// public_id (sent, or the preset's), or use_filename on and unique_filename off, each sent or,
// when not sent, the preset's (live: a sent value replaces the preset's; the preset's apply
// when none is sent). A value cld cannot read counts the way that keeps a check.
func (r *run) isNamed(params []transport.Pair) bool {
	if v := pairValue(params, "public_id"); v != nil && v != "" || r.presetHas("public_id") {
		return true
	}
	useFilename, uniqueFilename := false, true
	if r.preset != nil && r.preset.settings != nil {
		if _, ok := r.preset.settings["use_filename"]; ok {
			useFilename = r.presetHas("use_filename")
		}
		if _, ok := r.preset.settings["unique_filename"]; ok {
			uniqueFilename = r.presetHas("unique_filename")
		}
	}
	if v := pairValue(params, "use_filename"); v != nil {
		on, ok := assets.WireBool(v)
		useFilename = on || !ok
	}
	if v := pairValue(params, "unique_filename"); v != nil {
		on, ok := assets.WireBool(v)
		uniqueFilename = on && ok
	}
	return useFilename && !uniqueFilename
}

// namedBy says what names uploads after their files, for a message: each of use_filename and
// unique_filename as given ("-o use_filename true"), or the preset's ("upload preset p's
// use_filename on"); an option left at the service's default is not named.
func (r *run) namedBy(params []transport.Pair) string {
	var parts []string
	for _, k := range []string{"use_filename", "unique_filename"} {
		if v := pairValue(params, k); v != nil {
			parts = append(parts, fmt.Sprintf("%s %s %v", r.flagFor(k), k, v))
			continue
		}
		if r.preset != nil && r.preset.settings != nil {
			if _, ok := r.preset.settings[k]; ok {
				state := "off"
				if r.presetHas(k) {
					state = "on"
				}
				parts = append(parts, "upload preset "+r.preset.name+"'s "+k+" "+state)
			}
		}
	}
	return strings.Join(parts, " and ")
}

// dynResult is the plan of one new upload in dynamic folder mode.
type dynResult struct {
	// named is set when the public ID is not random.
	named bool
	// upload is where it lands; PublicID "" when that is not planned.
	upload assets.PlannedUpload
	// why is the option that keeps a named ID from being planned (the run is refused); preset
	// is set when it is the preset's setting. byPublicID is set when a public_id names it.
	why        string
	preset     bool
	byPublicID bool
	// candidates are the public IDs an explicit public_id may get when its extension is not
	// sure (with auto, an extension outside the image and video tables).
	candidates []string
}

// dynPlan plans the new upload of it in dynamic folder mode (see the table at the top of this
// file). A random public ID is not planned; a named one is, or why says which option keeps it
// from being planned.
func (r *run) dynPlan(it syncplan.Item) dynResult {
	params, rt, err := r.baseParams(it)
	if err != nil || !r.isNamed(params) {
		return dynResult{}
	}
	res := dynResult{named: true}
	if r.presetUnread() {
		return res // warned: the preset may prefix it
	}
	name := filepath.Base(it.Local.Abs)
	res.upload = assets.PlannedUpload{File: it.Local.Rel, ResourceType: assets.PlannedResourceType(name, rt), DeliveryType: "upload"}
	refuse := func(key string, preset bool) dynResult {
		res.why, res.preset, res.upload.PublicID = key, preset, ""
		return res
	}
	// Values that are not one text: a list (-o folder x -o folder y) cannot be planned.
	text := map[string]string{}
	for _, k := range []string{"folder", "type", "public_id", "public_id_prefix", "asset_folder", "format", "filename_override"} {
		v := pairValue(params, k)
		if v == nil {
			continue
		}
		s, ok := v.(string)
		if !ok {
			return refuse(k, false)
		}
		text[k] = s
	}
	// The preset's naming settings that were not checked beside what sync sends. Its format
	// is planned as a sent one on an image (live: format leaves an image's ID alone), and its
	// resource_type when it is the one sync sends.
	for _, k := range []string{"folder", "public_id_prefix", "public_id", "filename_override", "format", "resource_type"} {
		if !r.presetHas(k) || pairValue(params, k) != nil {
			continue
		}
		switch v := r.preset.settings[k]; {
		case k == "format" && res.upload.ResourceType == "image":
		case k == "resource_type" && v == rt:
		default:
			return refuse(k, true)
		}
	}
	pid, prefix, folder := text["public_id"], text["public_id_prefix"], strings.Trim(text["folder"], "/")
	afPrefix, afPrefixKnown := false, true
	if v := pairValue(params, "use_asset_folder_as_public_id_prefix"); v != nil {
		on, ok := assets.WireBool(v)
		afPrefix, afPrefixKnown = on, ok
	} else {
		afPrefix = r.presetHas("use_asset_folder_as_public_id_prefix")
	}
	if !afPrefixKnown {
		return refuse("use_asset_folder_as_public_id_prefix", false)
	}
	if t := text["type"]; t != "" {
		res.upload.DeliveryType = t
	} else if r.presetHas("type") {
		t, ok := r.preset.settings["type"].(string)
		if !ok {
			return refuse("type", true)
		}
		res.upload.DeliveryType = t
	}
	afPrefixKey := "use_asset_folder_as_public_id_prefix"
	afFromPreset := pairValue(params, afPrefixKey) == nil
	format := text["format"]
	if pid != "" {
		res.byPublicID = true
		switch {
		case prefix != "":
			return refuse("public_id_prefix", false)
		case afPrefix:
			return refuse(afPrefixKey, afFromPreset)
		}
		planned, sure := assets.PlannedExplicitID(pid, name, rt, format)
		if folder != "" {
			planned = folder + "/" + planned
		}
		if !sure {
			res.candidates = []string{planned, planned + assets.RawExtension(name, format)}
			return res
		}
		res.upload.PublicID = planned
		return res
	}
	if text["filename_override"] != "" {
		return refuse("filename_override", false)
	}
	n := name
	if res.upload.ResourceType == "raw" && format != "" {
		n = assets.PlannedRawName(name, format)
	}
	n = assets.PlannedPublicID("", n, rt)
	switch {
	case prefix != "" || afPrefix:
		key, fromPreset := "public_id_prefix", false
		if prefix == "" {
			key, fromPreset = afPrefixKey, afFromPreset
		}
		media := res.upload.ResourceType == "image" || res.upload.ResourceType == "video"
		if rt == "auto" {
			media = assets.MediaType(path.Ext(name)) != ""
		}
		switch {
		case folder != "", !media: // not checked with a folder option, or a raw file
			return refuse(key, fromPreset)
		case prefix != "":
			if strings.Trim(prefix, "/") != prefix {
				return refuse(key, false) // a prefix with a slash at either end: not checked
			}
			res.upload.PublicID = prefix + "/" + n
		default:
			af := strings.Trim(text["asset_folder"], "/")
			if af == "" {
				return refuse(key, fromPreset) // no asset folder to prefix: not checked
			}
			res.upload.PublicID = af + "/" + n
		}
	case folder != "":
		res.upload.PublicID = folder + "/" + n
	default:
		res.upload.PublicID = n
	}
	return res
}

// dynamicNamingRefusal is USAGE, in dynamic folder mode, before anything is written (dry run
// included), when sync would have to guess where an upload lands:
//
//   - a new named upload whose public ID cannot be planned (dynPlan: an option or a preset
//     setting not checked beside what sync sends, or a value that is a list);
//   - a changed file's replacement, sent with its asset's public ID, that would land on another
//     asset whatever sync leaves off the request: another delivery type or resource type than
//     the asset's, a format that changes a raw asset's extension (rawReplaceFormat keeps or
//     drops it when either is safe), or a preset's folder, public_id_prefix,
//     use_asset_folder_as_public_id_prefix, format (raw) or resource_type, which sync cannot
//     leave off.
//
// A replacement through a preset that could not be read is warned about, not refused.
func (r *run) dynamicNamingRefusal(plan syncplan.Plan) *clierr.Error {
	if r.mode != syncplan.ModeDynamic {
		return nil
	}
	presetWarned := false
	for _, it := range plan.Items {
		if !sentUpload(it) {
			continue
		}
		if !replaces(it) {
			p := r.dynPlan(it)
			if p.why == "" {
				continue
			}
			who := r.flagFor(p.why) + " " + p.why
			if p.preset {
				who = "Upload preset " + r.preset.name + "'s " + p.why
			}
			if p.preset && p.why == "public_id" {
				msg := fmt.Sprintf("Upload preset %s sets public_id, so every upload would get that one public ID and "+
					"replace the one before (from %q on): sync cannot plan it in dynamic folder mode.", r.preset.name, it.Local.Rel)
				if newUploads(plan) == 1 {
					msg = fmt.Sprintf("Upload preset %s sets public_id, so the upload of %q would get that public ID: sync "+
						"cannot plan it in dynamic folder mode.", r.preset.name, it.Local.Rel)
				}
				return assets.UsageError(msg,
					"Push without -o upload_preset "+r.preset.name+", or remove its public_id, then run the same command.")
			}
			if p.byPublicID {
				pidFlag := r.flagFor("public_id")
				return assets.UsageError(fmt.Sprintf("%s: sync cannot check public-ID collisions with it in dynamic folder mode: "+
					"%s public_id names the upload of %q, and how %s changes that public ID is not known.", who, pidFlag, it.Local.Rel, p.why),
					fmt.Sprintf("Drop %s or %s public_id, then run the same command.", lowerFirst(who), pidFlag))
			}
			params, _, _ := r.baseParams(it)
			by := r.namedBy(params)
			fix := fmt.Sprintf("Drop %s, or let each upload get a random public ID (drop %s), then run the same command.",
				lowerFirst(who), by)
			if p.preset {
				fix = fmt.Sprintf("Push without -o upload_preset %s, remove its %s, or let each upload get a random public ID "+
					"(drop %s), then run the same command.", r.preset.name, p.why, by)
			}
			return assets.UsageError(fmt.Sprintf("%s: sync cannot check public-ID collisions with it in dynamic folder mode. "+
				"Uploads are named after their files here (%s), so one upload could replace another, and how %s changes "+
				"that name (for %q) is not known.", who, by, p.why, it.Local.Rel), fix)
		}
		params, rt, err := r.uploadParams(it)
		if err != nil {
			continue // the upload fails on its own
		}
		if key, preset := r.redirect(it, params, rt); key != "" {
			who := r.flagFor(key) + " " + key
			fix := fmt.Sprintf("Drop %s, then run the same command.", who)
			if preset {
				who = "Upload preset " + r.preset.name + "'s " + key
				fix = "Push without -o upload_preset " + r.preset.name + ", or remove its " + key + ", then run the same command."
			}
			return assets.UsageError(fmt.Sprintf("%s would upload the changed file %q as another asset instead of "+
				"replacing %s: in dynamic folder mode sync replaces a changed file's asset by its public ID, and %s changes "+
				"where that upload lands.", who, it.Local.Rel, it.Replace.PublicID, key), fix)
		}
		if f, ok := pairValue(r.userParams(), "format").(string); ok && f != "" && it.Replace.ResourceType == "raw" &&
			pairValue(params, "format") == nil {
			r.warnings = append(r.warnings, fmt.Sprintf("%s format %s is left off the replacement of %q: %s keeps the file's "+
				"extension, and with format=%s the service would store it under another public ID, as a new asset.",
				r.flagFor("format"), f, it.Local.Rel, it.Replace.PublicID, f))
		}
		if !presetWarned && r.presetUnread() {
			presetWarned = true
			r.warnings = append(r.warnings, "Changed files are sent with their assets' public IDs through upload preset "+
				r.preset.name+", which could not be read: if it sets folder, public_id_prefix or "+
				"use_asset_folder_as_public_id_prefix, they are uploaded as new assets and the old ones stay.")
		}
	}
	return nil
}

// newUploads counts the uploads of plan that are sent as new assets (not replacements).
func newUploads(plan syncplan.Plan) int {
	n := 0
	for _, it := range plan.Items {
		if sentUpload(it) && !replaces(it) {
			n++
		}
	}
	return n
}

// redirect is the option that would still send the upload of it, which replaces the asset
// it.Replace by its public ID, to another asset once sync has left off what it can; "" when
// none does. preset is set when it is the preset's setting.
func (r *run) redirect(it syncplan.Item, params []transport.Pair, rt string) (key string, preset bool) {
	a := it.Replace
	for _, k := range []string{"folder", "public_id_prefix", "use_asset_folder_as_public_id_prefix"} {
		if r.presetHas(k) {
			return k, true
		}
	}
	delivery, fromPreset := "upload", false
	if v := pairValue(params, "type"); v != nil {
		s, ok := v.(string)
		if !ok {
			return "type", false
		}
		delivery = s
	} else if r.presetHas("type") {
		delivery, fromPreset = fmt.Sprint(r.preset.settings["type"]), true
	}
	want := a.Type
	if want == "" {
		want = "upload"
	}
	if delivery != want {
		return "type", fromPreset
	}
	if rt != "auto" && a.ResourceType != "" && rt != a.ResourceType {
		return "resource_type", false
	}
	if r.presetHas("resource_type") && fmt.Sprint(r.preset.settings["resource_type"]) != a.ResourceType {
		return "resource_type", true
	}
	if a.ResourceType == "raw" {
		if r.presetHas("format") && pairValue(params, "format") == nil {
			return "format", true
		}
		if f, ok := pairValue(params, "format").(string); ok && f != "" {
			if planned, sure := assets.PlannedExplicitID(a.PublicID, filepath.Base(it.Local.Abs), "raw", f); !sure || planned != a.PublicID {
				return "format", false
			}
		} else if pairValue(params, "format") != nil {
			return "format", false
		}
	}
	return "", false
}

// rawReplaceFormat keeps a format option on the replacement of a raw asset when the asset's
// public ID already ends with the format's extension (r4qr.txt with
// format=txt stayed r4qr.txt), and leaves it off when the ID ends with the file's own extension
// instead (sending it would append the format's: a/e.txt with b.csv became a/e.txt.csv). Any
// other case is left as it is, and redirect refuses it.
func rawReplaceFormat(ps []transport.Pair, it syncplan.Item) []transport.Pair {
	a := it.Replace
	f, ok := pairValue(ps, "format").(string)
	if a == nil || a.ResourceType != "raw" || !ok || f == "" || it.Local == nil {
		return ps
	}
	name := filepath.Base(it.Local.Abs)
	if planned, sure := assets.PlannedExplicitID(a.PublicID, name, "raw", f); sure && planned == a.PublicID {
		return ps
	}
	if planned, sure := assets.PlannedExplicitID(a.PublicID, name, "raw", ""); sure && planned == a.PublicID {
		return dropPairs(ps, "format")
	}
	return ps
}

// dynamicCollisions is publicIDCollisions in dynamic folder mode. Nothing is checked unless a
// new upload is named (dynPlan); then those uploads, the assets changed files replace (under
// their public IDs) and every listed asset that stays are checked as in fixed folder mode: in
// sync, left alone as a conflict, kept (keep), skipped as hidden, matched to an empty file
// (never sent), or matched to a file uploaded as a new asset. An explicit public_id whose
// extension is not sure is USAGE when any of the public IDs it may get is taken.
func (r *run) dynamicCollisions(plan syncplan.Plan, keep bool) *clierr.Error {
	if r.mode != syncplan.ModeDynamic {
		return nil
	}
	named := false
	type unsure struct {
		it         syncplan.Item
		candidates []string
	}
	var planned []assets.PlannedUpload
	var unsures []unsure
	for _, it := range plan.Items {
		switch {
		case sentUpload(it) && replaces(it):
			planned = append(planned, assets.PlannedUpload{File: it.Local.Rel, ResourceType: it.Replace.ResourceType,
				DeliveryType: it.Replace.Type, PublicID: it.Replace.PublicID})
		case sentUpload(it):
			p := r.dynPlan(it)
			named = named || p.upload.PublicID != "" || len(p.candidates) > 0
			if p.upload.PublicID != "" {
				planned = append(planned, p.upload)
			}
			if len(p.candidates) > 0 {
				unsures = append(unsures, unsure{it, p.candidates})
			}
			if it.Remote != nil {
				planned = append(planned, existing(it.Remote, fmt.Sprintf("matched to %q, which is uploaded as a new asset", it.Local.Rel)))
			}
		case it.Remote == nil:
		case it.Action == syncplan.Upload && it.Local != nil:
			planned = append(planned, existing(it.Remote, fmt.Sprintf("matched to the empty file %q, which is not sent", it.Local.Rel)))
		case it.Action == syncplan.Skip:
			planned = append(planned, existing(it.Remote, "skipped: its local path would be hidden"))
		case it.Action == syncplan.InSync && it.Local != nil:
			planned = append(planned, existing(it.Remote, fmt.Sprintf("in sync with %q", it.Local.Rel)))
		case it.Action == syncplan.Conflict:
			planned = append(planned, existing(it.Remote, "left alone as a conflict"))
		case it.Action == syncplan.DeleteRemote && keep:
			planned = append(planned, existing(it.Remote, "only in Cloudinary; this run keeps it"))
		}
	}
	if !named {
		return nil
	}
	for _, u := range unsures {
		for _, c := range u.candidates {
			for _, p := range planned {
				if p.PublicID != c || p.File == u.it.Local.Rel {
					continue
				}
				what := "the upload of " + fmt.Sprintf("%q", p.File)
				if p.Existing {
					what = "the existing asset " + p.PublicID
				}
				flag := r.flagFor("public_id")
				return assets.UsageError(fmt.Sprintf("%s public_id: sync cannot check public-ID collisions for %q in dynamic folder "+
					"mode: whether the service adds the file's extension to the public ID is not known, and %s has one "+
					"of the public IDs it may get (%s).", flag, u.it.Local.Rel, what, strings.Join(u.candidates, " or ")),
					"Pass -o resource_type image, video or raw, or drop "+flag+" public_id, then run the same command.")
			}
		}
	}
	return assets.PublicIDCollisions(planned)
}

// namedNew reports whether any upload of rest is a new upload named after its file (or by a
// public_id) in dynamic folder mode: such uploads are sent with overwrite off.
func (r *run) namedNew(rest []syncplan.Item) bool {
	if r.mode != syncplan.ModeDynamic {
		return false
	}
	for _, it := range rest {
		if !sentUpload(it) || replaces(it) {
			continue
		}
		if params, _, err := r.baseParams(it); err == nil && r.guarded(it, params) {
			return true
		}
	}
	return false
}

// existingAnswer handles a new upload, sent with overwrite off, that the service answered
// existing: it kept the asset that already had the public ID and stored nothing. The answer
// describes that stored asset (its asset_folder, display_name, etag, version
// and bytes, not the sent file's).
//
//   - When it is where this file maps to (its asset folder and display name give this file's
//     key), it is sync's own asset that the listing has not caught up with (index lag, no sync
//     record): with the file's MD5 as its etag it is in sync, nothing uploaded; otherwise it is
//     replaced in place by a second request, as a changed file is (public_id, overwrite,
//     invalidate).
//   - When it is elsewhere (another asset folder, or another name in this one, such as another
//     upload of this run), the file fails with CONFLICT.
//   - When the answer does not say where, CONFLICT worded for both: running again once the
//     index has caught up settles it.
func (r *run) existingAnswer(ctx context.Context, it syncplan.Item, a syncplan.RemoteAsset, m map[string]any, eopt engine.Options) (transferResult, error) {
	_, hasFolder := m["asset_folder"]
	switch {
	case !hasFolder || !a.HasDisplayName:
		e := clierr.New(clierr.Conflict, fmt.Sprintf("%s was not uploaded: an asset with the public ID %s already exists, and "+
			"with overwrite off the service kept it. Its answer does not say where that asset is: it may be one this sync "+
			"uploaded that the search index does not list yet (running the same command again in a minute settles that), or "+
			"an asset outside %s.", it.Local.Rel, a.PublicID, r.remoteName()))
		e.Fix = "Run the same command again in a minute. If it fails the same way, look at the asset with " +
			assets.GetHint(r.rc.GOOSName(), a.PublicID) + ", then rename the local file, give the uploads their own public IDs with -o " +
			"public_id_prefix or -o use_asset_folder_as_public_id_prefix true, or pass -o overwrite true to replace it knowingly."
		return transferResult{}, e
	case syncplan.RemoteKey(a, r.remote, r.mode) != r.mappedName(it.Key):
		af, _ := m["asset_folder"].(string)
		where := "outside " + r.remoteName() + " (in the asset folder " + af + ")"
		if af == "" {
			where = "outside " + r.remoteName() + " (in no asset folder)"
		}
		if af == it.Target {
			where = "in " + r.remoteName() + " under another name (" + a.DisplayName + ", perhaps another upload of this run)"
			stored := syncplan.RemoteKey(a, r.remote, r.mode)
			if root, ext := splitName(stored); root == trimExt(r.mappedName(it.Key)) && ext != "" {
				where = "in " + r.remoteName() + " under the same name in another format (" + path.Base(stored) + ")"
			}
		}
		e := clierr.New(clierr.Conflict, fmt.Sprintf("%s was not uploaded: an asset with the public ID %s already exists %s, "+
			"and with overwrite off the service kept it.", it.Local.Rel, a.PublicID, where))
		e.Fix = "Look at it with " + assets.GetHint(r.rc.GOOSName(), a.PublicID) + ". Then rename the local file, give the uploads " +
			"their own public IDs with -o public_id_prefix or -o use_asset_folder_as_public_id_prefix true, or pass -o " +
			"overwrite true to replace it knowingly, and run the same command."
		return transferResult{}, e
	case a.ETag != "" && a.ETag == it.Local.MD5:
		res := r.uploaded(it, a)
		res.inSync = true
		return res, nil
	}
	// Changed: replace it in place, as a changed file is.
	re := it
	stored := a
	re.Replace = &stored
	params, rt, err := r.uploadParams(re)
	if err != nil {
		return transferResult{}, err
	}
	eopt.ResourceType = rt
	resp, err := engine.File(ctx, r.cl, it.Local.Abs, params, eopt)
	if err != nil {
		return transferResult{}, err
	}
	list, _, err := syncplan.ParseSearchPage(append(append([]byte(`{"resources":[`), resp.Body...), "]}"...))
	if err != nil || len(list) != 1 || list[0].PublicID == "" {
		e := clierr.New(clierr.API, "The service's answer to the upload has no public_id.")
		e.Fix = "Check the folder with: cld ls, then run the same command again."
		return transferResult{}, e
	}
	res := r.uploaded(re, list[0])
	res.invalidated = truthy(pairValue(params, "invalidate"))
	return res, nil
}

// mappedName is the remote name the file with local key k is stored under: the name map's (as
// the plan used it, else as .cld-sync has it: under index lag the plan drops an entry whose
// asset is not listed), else k itself.
func (r *run) mappedName(k string) string {
	if v, ok := r.names[k]; ok {
		return v
	}
	for lk, v := range r.loadedNames {
		if syncplan.Key(lk) == k {
			return syncplan.Key(v)
		}
	}
	return k
}

// splitName is name without its extension, and the extension ("" when none).
func splitName(name string) (root, ext string) {
	ext = path.Ext(name)
	if ext == name || strings.HasSuffix(strings.TrimSuffix(name, ext), "/") {
		return name, ""
	}
	return strings.TrimSuffix(name, ext), ext
}

// trimExt is name without its extension.
func trimExt(name string) string {
	root, _ := splitName(name)
	return root
}

// userParams are the upload parameters -o and -O give, merged as the old CLI merges them.
func (r *run) userParams() []transport.Pair {
	ps, _, err := compat.OldUploadOptions(nil, r.o.Optional, r.o.OptionalParsed)
	if err != nil {
		return nil
	}
	return ps
}

// guarded reports whether the new upload of it, sending params, goes with overwrite off: in
// dynamic folder mode, named after its file (or by a public_id), or through a preset that could
// not be read (which may name it); unless -o, -O or the preset set overwrite.
func (r *run) guarded(it syncplan.Item, params []transport.Pair) bool {
	return r.mode == syncplan.ModeDynamic && !replaces(it) && (r.isNamed(params) || r.presetUnread()) &&
		!r.userSets("overwrite") && !r.presetHas("overwrite")
}

// pairValue is the value ps sends for key, nil when none.
func pairValue(ps []transport.Pair, key string) any {
	for _, p := range ps {
		if p.Key == key {
			return p.Value
		}
	}
	return nil
}

// flagFor is "-o" or "-O", whichever set key ("-o" when neither did: the old CLI's spelling).
func (r *run) flagFor(key string) string {
	if f := assets.OptionFlag(r.o.Optional, r.o.OptionalParsed, key); f != "" {
		return f
	}
	return "-o"
}

// lowerFirst is s with its first letter in lower case ("Upload preset p's x" → "upload ...").
func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}
