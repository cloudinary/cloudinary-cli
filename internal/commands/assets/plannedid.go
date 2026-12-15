package assets

import (
	"fmt"
	"path"
	"sort"
	"strings"
	"unicode"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// PlannedPublicID is the public ID a fixed-folder upload with use_filename and
// unique_filename=false gets: the file's name under dest, each character but letters, digits,
// "_", "-" and "." turned into "_", without the extension for an image or video (resource type
// auto guesses from the extension, see MediaType). It follows cld upload's plan (observed
// there); the service decides. "" when the name leaves nothing.
func PlannedPublicID(dest, name, resourceType string) string {
	ext := path.Ext(name)
	if t := PlannedResourceType(name, resourceType); t == "image" || t == "video" {
		name = strings.TrimSuffix(name, ext)
	}
	name = strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.' {
			return r
		}
		return '_'
	}, name)
	if name == "" {
		return ""
	}
	if dest != "" {
		return dest + "/" + name
	}
	return name
}

// PlannedExplicitID is the public ID an upload of the file named name with public_id id gets
// as resourceType, with format the upload's format parameter ("" for none). sure is false when
// the service's choice cannot be known here; id is then returned as given.
//
// Observed against the service, raw files: the file's last extension is
// appended (a/b with b.csv became a/b.csv; a/b. became a/b..csv; x.tar.gz gave a/t.gz; .env
// gave a/e.env); an ID that already ends with it in any letter case gets it in place as the
// file has it (a/c.csv with b.csv stayed a/c.csv; a/b.csv with B.CSV became a/b.CSV; a/e.txt
// with b.csv became a/e.txt.csv); a format parameter's extension stands for the file's (a/f
// with b2.csv and format=txt became a/f.txt). An ID already ending with the format's extension
// keeps it as given (r4qr.txt with format=txt stayed r4qr.txt); in another
// letter case it was not checked: not sure. An image or video keeps the ID as given.
// Resource type auto decides from the content (a JPEG named c.jfif was stored as an image and
// kept a/j), so only an extension of the published image and video tables is sure; any other
// is not, and the ID is kept as given, as before this rule. A name ending in a dot was not
// checked either.
func PlannedExplicitID(id, name, resourceType, format string) (planned string, sure bool) {
	if id == "" {
		return id, true
	}
	switch resourceType {
	case "image", "video":
		return id, true
	case "raw":
	default: // auto: an extensionless name has nothing to append either way
		ext := path.Ext(name)
		return id, ext == "" || MediaType(ext) != ""
	}
	ext := RawExtension(name, format)
	switch ext {
	case "":
		return id, true
	case ".": // a name ending in a dot: not checked
		return id, false
	}
	if len(id) >= len(ext) && strings.EqualFold(id[len(id)-len(ext):], ext) {
		if format != "" {
			// Observed: r4qr.txt with r4qr.csv and format=txt stayed r4qr.txt. Another
			// letter case was not checked.
			return id, id[len(id)-len(ext):] == ext
		}
		return id[:len(id)-len(ext)] + ext, true
	}
	return id + ext, true
}

// RawExtension is the extension the service gives a raw file's public ID: "."+format when a
// format parameter is sent, else the file name's last extension (".gz" of x.tar.gz, ".env" of
// .env); "" when there is none.
func RawExtension(name, format string) string {
	if format != "" {
		return "." + strings.TrimPrefix(format, ".")
	}
	return path.Ext(name)
}

// PlannedRawName is the name a raw file named name is stored under with use_filename and a
// format parameter (b3.csv with format=txt became b3.txt): its extension
// replaced by the format's. Without a format, name.
func PlannedRawName(name, format string) string {
	if format == "" {
		return name
	}
	return strings.TrimSuffix(name, path.Ext(name)) + "." + strings.TrimPrefix(format, ".")
}

// PlannedResourceType is the resource type an upload of the file named name gets: resourceType
// itself unless it is "auto", which stores the extensions MediaType knows as image or video and
// anything else as raw. Like PlannedPublicID it is a plan; the service decides.
func PlannedResourceType(name, resourceType string) string {
	if resourceType != "auto" {
		return resourceType
	}
	if t := MediaType(path.Ext(name)); t != "" {
		return t
	}
	return "raw"
}

// MediaType is the resource type resource type auto stores a file with extension ext as ("jpg"
// or ".JPG"): "image", "video", or "" for anything else (raw).
func MediaType(ext string) string {
	return mediaExtensions[strings.ToLower(strings.TrimPrefix(ext, "."))]
}

// mediaExtensions are the extensions resource type auto stores as an image or a video, with the
// resource type each gets. Taken from Cloudinary's published tables of formats
// supported for upload:
//   - images: https://cloudinary.com/documentation/image_format_support (linked from
//     image_transformations), every row supported for upload, 3D formats included;
//   - video: https://cloudinary.com/documentation/video_transcoding#supported_video_formats
//     (linked from video_manipulation_and_delivery), except m3u8 and mpd, which upload as raw
//     files only;
//   - audio, stored as video: https://cloudinary.com/documentation/audio_transformations.
//
// m4v is not in those tables; it was in cld's list before (an MP4 variant) and stays. mpg, aif
// and jfif are not in them either (the rows list only mpeg, aiff
// and jpg, jpe, jpeg), so they are planned as raw.
var mediaExtensions = map[string]string{
	// images
	"3ds": "image", "ai": "image", "avif": "image", "gif": "image", "png": "image", "webp": "image",
	"bmp": "image", "bw": "image", "djvu": "image", "dng": "image", "ps": "image", "ept": "image",
	"eps": "image", "eps3": "image", "fbx": "image", "flif": "image", "glb": "image", "gltf": "image",
	"heif": "image", "heic": "image", "ico": "image", "indd": "image", "jpg": "image", "jpe": "image",
	"jpeg": "image", "jp2": "image", "wdp": "image", "jxr": "image", "hdp": "image", "jxl": "image",
	"obj": "image", "pdf": "image", "ply": "image", "psd": "image", "arw": "image", "cr2": "image",
	"cr3": "image", "svg": "image", "tga": "image", "tif": "image", "tiff": "image", "u3ma": "image",
	"usdz": "image",
	// video
	"3g2": "video", "3gp": "video", "avi": "video", "flv": "video", "ts": "video", "m2ts": "video",
	"mts": "video", "mov": "video", "mkv": "video", "mp4": "video", "mpeg": "video", "mxf": "video",
	"ogv": "video", "webm": "video", "wmv": "video", "m4v": "video",
	// audio
	"aac": "video", "aiff": "video", "amr": "video", "flac": "video", "m4a": "video", "mp3": "video",
	"ogg": "video", "opus": "video", "wav": "video",
}

// PlanFromParams is the public ID, resource type and delivery type a fixed-folder upload of the
// file named name gets, read from the parameters the upload sends (params, after -o and -O are
// merged) and the resource type it goes to (rt). The folder is the folder parameter. id is ""
// when the parameters make the ID unknowable locally: a public_id, public_id_prefix,
// upload_preset or filename_override; use_asset_folder_as_public_id_prefix on; use_filename off
// or missing; unique_filename on or missing (the service's defaults). A boolean value cld cannot
// read ("yes", "TRUE", " false "; see wireBool) never switches the check off: it counts as on for
// use_filename and as off for unique_filename and use_asset_folder_as_public_id_prefix, the
// readings that keep the ID known, so a possible collision is still reported. Other options
// (format, asset_folder, an explicit use_filename=true, ...) leave the ID known. The delivery type
// is the type parameter, "upload" by default: IDs only collide within one resource type and
// delivery type.
func PlanFromParams(name, rt string, params []transport.Pair) (id, resourceType, deliveryType string) {
	resourceType = PlannedResourceType(name, rt)
	deliveryType = "upload"
	folder := ""
	useFilename, uniqueFilename := false, true
	for _, p := range params {
		switch p.Key {
		case "public_id", "public_id_prefix", "upload_preset", "filename_override":
			return "", resourceType, deliveryType
		case "use_asset_folder_as_public_id_prefix":
			if on, ok := wireBool(p.Value); ok && on {
				return "", resourceType, deliveryType
			}
		case "use_filename":
			on, ok := wireBool(p.Value)
			useFilename = on || !ok
		case "unique_filename":
			on, ok := wireBool(p.Value)
			uniqueFilename = on && ok
		case "folder":
			s, ok := p.Value.(string)
			if !ok {
				return "", resourceType, deliveryType
			}
			folder = strings.Trim(s, "/")
		case "type":
			s, ok := p.Value.(string)
			if !ok || s == "" {
				return "", resourceType, deliveryType
			}
			deliveryType = s
		}
	}
	if !useFilename || uniqueFilename {
		return "", resourceType, deliveryType
	}
	return PlannedPublicID(folder, name, rt), resourceType, deliveryType
}

// PlanNamed is PlanFromParams with a format parameter applied to a file planned as raw: its
// extension is replaced by the format's (b3.csv with format=txt became b3.txt).
// An image's or video's planned ID does not change with format (dynamic folder
// mode: r4nc.png with format=jpg stayed r4nc). PlanFromParams itself is left as it is, for the
// fixed-folder checks that use it.
func PlanNamed(name, rt string, params []transport.Pair) (id, resourceType, deliveryType string) {
	id, resourceType, deliveryType = PlanFromParams(name, rt, params)
	if id == "" || resourceType != "raw" {
		return id, resourceType, deliveryType
	}
	for _, p := range params {
		if f, ok := p.Value.(string); ok && p.Key == "format" && f != "" {
			id, _, _ = PlanFromParams(PlannedRawName(name, f), "raw", params)
		}
	}
	return id, resourceType, deliveryType
}

// NamedAfterFile reports whether an upload sending params gets a public ID that is not random:
// a public_id, or use_filename on with unique_filename off, read as PlanFromParams reads them (a
// boolean cld cannot read counts as on for use_filename and off for unique_filename, the reading
// that keeps a check). An upload_preset is not counted: cld cannot read it. A nil value is not
// sent.
func NamedAfterFile(params []transport.Pair) bool {
	useFilename, uniqueFilename := false, true
	for _, p := range params {
		if p.Value == nil {
			continue
		}
		switch p.Key {
		case "public_id":
			if s, ok := p.Value.(string); !ok || s != "" {
				return true
			}
		case "use_filename":
			on, ok := wireBool(p.Value)
			useFilename = on || !ok
		case "unique_filename":
			on, ok := wireBool(p.Value)
			uniqueFilename = on && ok
		}
	}
	return useFilename && !uniqueFilename
}

// WireBool is wireBool for other packages: a boolean as an upload parameter sends it, ok false
// when the service is not sure to read it.
func WireBool(v any) (on, ok bool) { return wireBool(v) }

// MayReplace reports whether an upload sending params can replace an asset that already has its
// public ID, read the way PlanFromParams reads them. It cannot when overwrite is off (the
// service's default is on), or when the public ID is made unique: no public_id or upload_preset,
// and use_filename off or missing, or unique_filename on or missing (the service's defaults give
// a random ID, and a prefix or asset folder does not change that). A public_id names the asset
// and a preset may (cld cannot read it), so both can replace. A nil value is not sent. A boolean
// cld cannot read ("yes", "FALSE", " false "; see wireBool) counts the way that can replace: on for
// overwrite and use_filename, off for unique_filename.
func MayReplace(params []transport.Pair) bool {
	named, useFilename, uniqueFilename := false, false, true
	for _, p := range params {
		if p.Value == nil {
			continue
		}
		switch p.Key {
		case "overwrite":
			if on, ok := wireBool(p.Value); ok && !on {
				return false
			}
		case "public_id", "upload_preset":
			named = true
		case "use_filename":
			on, ok := wireBool(p.Value)
			useFilename = on || !ok
		case "unique_filename":
			on, ok := wireBool(p.Value)
			uniqueFilename = on && ok
		}
	}
	return named || (useFilename && !uniqueFilename)
}

// wireBool reads a boolean as an upload parameter sends it: a bool before encoding, or exactly
// "1", "0", "true" or "false", the values the service certainly reads. The wire carries a string
// verbatim, so any other spelling ("FALSE", " false ", "", "yes") is not read: ok is false, and
// the caller counts it the way that keeps a check or a question.
func wireBool(v any) (on, ok bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case string:
		switch x {
		case "1", "true":
			return true, true
		case "0", "false":
			return false, true
		}
	}
	return false, false
}

// PlannedUpload is one entry of a public ID collision check: a local file to upload, or an asset
// that already has the public ID and stays (Existing).
type PlannedUpload struct {
	// File is the local file, named the way the command's outcomes name it ("/" separators).
	// Unused for an existing asset.
	File string
	// Existing is an asset already stored under PublicID that the run does not delete; Note says
	// why it stays ("this run keeps it", "in sync with \"a.jpg\"").
	Existing bool
	Note     string
	// ResourceType and DeliveryType ("" is "upload") with PublicID say where the file goes or
	// the asset is. PublicID "" cannot be known locally and is never part of a collision.
	ResourceType, DeliveryType string
	PublicID                   string
}

// Collision caps: how many local files of one public ID, and how many public IDs, the message
// names.
const (
	collisionFilesShown = 5
	collisionIDsShown   = 3
)

// PublicIDCollisions returns a CONFLICT error when an upload would get the same (resource type,
// delivery type, public ID) as another upload or as an asset that stays: each upload replaces
// whatever has its public ID, so the run must stop before anything is written. It names each
// public ID with its local files (capped) and existing asset, and nil when there is no such ID.
func PublicIDCollisions(ups []PlannedUpload) *clierr.Error {
	return PublicIDCollisionsWith(ups, CollisionWording{})
}

// CollisionWording replaces parts of PublicIDCollisions' text for a command where the default
// is not true (cld upload, whose overwrite is off by default and whose sources may be remote).
// An empty part keeps the default, so the zero value gives PublicIDCollisions' text exactly.
type CollisionWording struct {
	// Lead starts the message, before the first public ID (default: "An upload replaces
	// whatever has its public ID, and these public IDs would each be used more than once: ").
	Lead string
	// One and Many name the files of one public ID before their list (default: "the local
	// file " and "the local files ").
	One, Many string
	// Fix is the error's fix.
	Fix string
}

// Default collision wording.
const (
	collisionLead = "An upload replaces whatever has its public ID, and these public IDs would each be used more than once: "
	collisionOne  = "the local file "
	collisionMany = "the local files "
	collisionFix  = "Rename or move the local files so each gets a public ID nothing else uses, then run the same command."
)

// PublicIDCollisionsWith is PublicIDCollisions with w's wording.
func PublicIDCollisionsWith(ups []PlannedUpload, w CollisionWording) *clierr.Error {
	pick := func(v, def string) string {
		if v == "" {
			return def
		}
		return v
	}
	lead, one, many, fix := pick(w.Lead, collisionLead), pick(w.One, collisionOne), pick(w.Many, collisionMany), pick(w.Fix, collisionFix)
	type key struct{ rt, typ, id string }
	type group struct {
		files    []string
		existing []PlannedUpload
	}
	groups := map[key]*group{}
	for _, u := range ups {
		if u.PublicID == "" {
			continue
		}
		typ := u.DeliveryType
		if typ == "" {
			typ = "upload"
		}
		k := key{u.ResourceType, typ, u.PublicID}
		g := groups[k]
		if g == nil {
			g = &group{}
			groups[k] = g
		}
		if u.Existing {
			g.existing = append(g.existing, u)
		} else {
			g.files = append(g.files, u.File)
		}
	}
	var keys []key
	for k, g := range groups {
		if len(g.files) > 0 && len(g.files)+len(g.existing) > 1 {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if a.id != b.id {
			return a.id < b.id
		}
		if a.rt != b.rt {
			return a.rt < b.rt
		}
		return a.typ < b.typ
	})
	var parts []string
	for _, k := range keys[:min(len(keys), collisionIDsShown)] {
		g := groups[k]
		files := append([]string(nil), g.files...)
		sort.Strings(files)
		quoted := make([]string, 0, collisionFilesShown)
		for _, f := range files[:min(len(files), collisionFilesShown)] {
			quoted = append(quoted, fmt.Sprintf("%q", f))
		}
		list := strings.Join(quoted, ", ")
		if more := len(files) - len(quoted); more > 0 {
			list += fmt.Sprintf(" and %d more", more)
		}
		what := one + list
		if len(files) > 1 {
			what = many + list
		}
		for _, e := range g.existing {
			what += " and the existing asset " + e.PublicID
			if e.Note != "" {
				what += " (" + e.Note + ")"
			}
		}
		where := k.rt
		if k.typ != "upload" {
			where += ", " + k.typ
		}
		parts = append(parts, fmt.Sprintf("%s (%s): %s", k.id, where, what))
	}
	msg := lead + strings.Join(parts, "; ")
	if more := len(keys) - collisionIDsShown; more > 0 {
		msg += fmt.Sprintf("; and %s", Plural(more, "more public ID", "more public IDs"))
	}
	e := clierr.New(clierr.Conflict, msg+". Nothing was uploaded.")
	e.Fix = fix
	return e
}
