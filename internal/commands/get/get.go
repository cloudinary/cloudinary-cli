// Package get is the `cld get <public_id>` command: one asset's details, from
// GET /v1_1/<cloud>/resources/<resource_type>/<type>/<public_id>.
//
// Arguments: exactly one, the public ID (min 1, max 1).
package get

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Use is the command's usage line.
const Use = "get <public_id>"

// Short is the command's one-line summary.
const Short = "Show one asset's details."

// MinArgs and MaxArgs bound the positional arguments: exactly one public ID.
const (
	MinArgs = 1
	MaxArgs = 1
)

// Defaults.
const (
	DefaultResourceType = "image"
	DefaultType         = "upload"
)

// Examples returns example command lines for help, as a new slice.
func Examples() []string {
	return []string{
		"cld get sample",
		"cld get products/shoe --fields public_id,bytes,secure_url",
		"cld get intro --resource-type video",
	}
}

// The fields get adds to the asset record: what an asset's details carry that people check
// after a write (tags, context, structured metadata), its access settings and moderation, and
// what shows that an edit went live: the version, the etag and the derived versions (the list
// the resource read returns by default, its first 10, each as the service gives it:
// transformation, format, bytes, id, url, secure_url...).
const (
	FieldTags          = "tags"
	FieldContext       = "context"
	FieldMetadata      = "metadata"
	FieldAccessMode    = "access_mode"
	FieldAccessControl = "access_control"
	FieldModeration    = "moderation"
	FieldVersion       = "version"
	FieldEtag          = "etag"
	FieldDerived       = "derived"
)

// extraFields are the fields get adds, in order.
func extraFields() []string {
	return []string{FieldTags, FieldContext, FieldMetadata, FieldAccessMode, FieldAccessControl, FieldModeration,
		FieldVersion, FieldEtag, FieldDerived}
}

// Fields returns the record's field names, in order: the asset record's, then tags, context,
// metadata, access_mode, access_control, moderation, version, etag and derived.
func Fields() []string { return append(assets.Fields(), extraFields()...) }

// Record is the asset record of m with get's fields added; a field m lacks is nil.
func Record(m map[string]any) output.Record {
	rec := assets.Record(m)
	for _, n := range extraFields() {
		rec.Fields = append(rec.Fields, output.Field{Name: n, Value: m[n]})
	}
	return rec
}

// DefaultFields returns the fields the default view of rec shows, in order: the asset record's
// first ten (public_id to secure_url), then display_name, tags, context and metadata when rec
// has a value for them (not null, not an empty list or object). asset_id, access_mode,
// access_control, moderation, version, etag and derived show with --fields or --fields all, and
// every field is in --json.
func DefaultFields(rec output.Record) []string {
	out := []string{assets.FieldPublicID, assets.FieldResourceType, assets.FieldType, assets.FieldFormat,
		assets.FieldBytes, assets.FieldWidth, assets.FieldHeight, assets.FieldCreatedAt, assets.FieldAssetFolder,
		assets.FieldSecureURL}
	for _, n := range []string{assets.FieldDisplayName, FieldTags, FieldContext, FieldMetadata} {
		if v, _ := rec.Get(n); present(v) {
			out = append(out, n)
		}
	}
	return out
}

// present reports whether v is a value worth a line: not nil, not "", not an empty list or
// object.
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

// Options are the command's own flags.
type Options struct {
	// ResourceType is --resource-type: image (the default), video or raw.
	ResourceType string
	// ResourceTypeSet reports whether --resource-type was given.
	ResourceTypeSet bool
	// Type is --type: the delivery type, upload by default.
	Type string
	// TypeSet reports whether --type was given. When it was not, an asset not found is looked
	// up under the other delivery types too.
	TypeSet bool
}

// BindFlags adds the command's flags to fs, bound to o.
func BindFlags(fs *pflag.FlagSet, o *Options) {
	fs.StringVar(&o.ResourceType, "resource-type", DefaultResourceType, "The asset's `type`: image, video or raw")
	fs.StringVar(&o.Type, "type", DefaultType, "The delivery `type`: upload, private, authenticated...")
	assets.NoteGiven(fs, "type", &o.TypeSet)
	assets.NoteGiven(fs, "resource-type", &o.ResourceTypeSet)
}

// Run fetches the asset named by args[0] and returns it as one asset record. An unknown asset is
// NOT_FOUND with the server's message kept and a fix that suggests cld ls. It only reads: with
// --dry-run it sends nothing (runctx.ReadOnlyDryRun). It never writes to a stream.
func (o *Options) Run(rc *runctx.Context, args []string) (output.Result, error) {
	if len(args) != 1 || args[0] == "" {
		return output.Result{}, assets.UsageError("cld get needs exactly one public ID.",
			"Pass one public ID, for example: cld get sample")
	}
	id := args[0]
	rt, typ := o.ResourceType, o.Type
	if rt == "" {
		rt = DefaultResourceType
	}
	if typ == "" {
		typ = DefaultType
	}
	if err := assets.CheckChoice("--resource-type", rt, ResourceTypes...); err != nil {
		return output.Result{}, err
	}
	if err := assets.CheckType("--type", typ); err != nil {
		return output.Result{}, err // it goes into the address
	}
	if res, ok := rc.ReadOnlyDryRun(); ok {
		return res, nil
	}
	creds, err := rc.Credentials()
	if err != nil {
		return output.Result{}, err
	}
	cl, err := rc.Client()
	if err != nil {
		return output.Result{}, err
	}
	path, err := assets.ResourcePath(creds.CloudName, rt, typ, id)
	if err != nil {
		return output.Result{}, err
	}
	resp, err := cl.Do(rc.Context(), transport.Request{
		Method:     http.MethodGet,
		Path:       path,
		Auth:       transport.AuthBasic,
		Idempotent: true,
	})
	var e *clierr.Error
	if errors.As(err, &e) && e.Code == clierr.NotFound {
		e.Message = fmt.Sprintf("No %s asset %s with delivery type %s.", rt, id, typ)
		if o.ResourceTypeSet {
			e.Fix = "Check the public ID, resource type and delivery type; list what exists with: cld ls"
		} else {
			e.Fix = "Check the public ID, resource type and delivery type (try --resource-type video or raw); list what exists with: cld ls"
		}
		if !o.ResourceTypeSet || !o.TypeSet {
			// Look it up as the other types, and name where it is rather than switch to it.
			var flags []string
			loc := assets.Locator{Client: cl, Cloud: creds.CloudName, At: assets.Place{ResourceType: rt, Type: typ},
				ResourceTypeSet: o.ResourceTypeSet, TypeSet: o.TypeSet, GOOS: rc.GOOSName()}
			return output.Result{}, loc.One(rc.Context(), rc.Warn, id, e, []string{"cld", "get"}, flags, []string{id})
		}
		return output.Result{}, e
	}
	if err != nil {
		return output.Result{}, err
	}
	m, err := assets.Decode(resp.Body)
	if err != nil {
		return output.Result{}, err
	}
	res := output.Object(Record(m))
	shownID := id
	if s, ok := m[assets.FieldPublicID].(string); ok && s != "" {
		shownID = s
	}
	res.Outcome = fmt.Sprintf("Found %s (%s, %s).", shownID, rt, typ)
	urlCmd := []string{"cld", "url", shownID}
	if rt != DefaultResourceType {
		urlCmd = append(urlCmd, "--resource-type", rt)
	}
	if typ != DefaultType {
		urlCmd = append(urlCmd, "--type", typ)
	}
	// No next action when the public ID cannot be written safely in a command (shellword).
	if line, ok := shellword.Line(rc.GOOSName(), urlCmd...); ok {
		res.NextActions = []output.NextAction{{
			Command: line, Kind: output.ActionRun,
			Description: "Build the asset's delivery URL.",
		}}
	}
	// The read lists the first derived versions only (max_results, 10 by default); say so when
	// there are more, rather than let derived look complete.
	if c, _ := m["derived_next_cursor"].(string); c != "" {
		all, ok := shellword.Line(rc.GOOSName(), "cld", "api", "assets", "get-resource-by-public-id",
			"--resource-type", rt, "--type", typ, "--public-id", shownID, "--max-results", "500")
		if !ok {
			all = "cld api assets get-resource-by-public-id with --max-results 500 and this asset's resource type, type and " +
				"public ID (" + shellword.NotShown + ")"
		}
		res.Tips = append(res.Tips, "derived lists only the first derived versions the service returned; there are more. "+
			"List them all with: "+all)
	}
	if w := assets.UnclaimedWarning(rc, creds); w != "" {
		res.Warnings = append(res.Warnings, w)
	}
	return res, nil
}

// ResourceTypes are the values --resource-type takes.
var ResourceTypes = []string{"image", "video", "raw"}
