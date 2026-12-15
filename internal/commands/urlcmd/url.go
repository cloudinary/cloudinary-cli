// Package urlcmd is the `cld url <public_id> [transformation]` command: it builds an asset's
// delivery URL with the CLI's own code (internal/core/cldurl), with no network call.
//
// The command exists in the old Python CLI, so its arguments and flags keep their old meanings:
// -rt/--resource_type (image, video or raw; default image), -t/--type (the delivery type; default
// upload), -o/--open and -s/--sign. As there: the URL is HTTPS unless the credentials set secure to
// false, type authenticated forces signing, and type list appends ".json" to the public ID. New
// here: --format and --asset-version (not --version, which is the global flag).
//
// pflag cannot declare the two-letter short flag -rt. The integration layer rewrites -rt to
// --resource_type before parsing (OldShortFlags). Help shows --resource-type, as its schema
// allows only "-" in flag names; --resource_type is accepted as well.
//
// Arguments: the public ID and an optional transformation (min 1, max 2).
package urlcmd

import (
	"fmt"
	"strings"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/cldurl"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/interact"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
)

// Use is the command's usage line.
const Use = "url <public_id> [transformation]"

// Short is the command's one-line summary.
const Short = "Build an asset's delivery URL with no network call (the asset need not exist)."

// Long is the command's help text.
const Long = "Build an asset's delivery URL with an optional transformation, such as c_fill,h_200,w_300.\n\n" +
	"No request is made: the URL is printed even when the asset does not exist, so check it by\n" +
	"fetching it. The URL is HTTPS unless the credentials set secure=false. --sign signs it;\n" +
	"--type authenticated always signs it; --type list adds .json to the public ID.\n" +
	"-rt and --resource_type are accepted as the old forms of --resource-type."

// MinArgs and MaxArgs bound the positional arguments.
const (
	MinArgs = 1
	MaxArgs = 2
)

// Defaults, as in the old CLI.
const (
	DefaultResourceType = "image"
	DefaultType         = "upload"
)

// ResourceTypes and Types are the values the old CLI accepted.
var (
	ResourceTypes = []string{"image", "video", "raw"}
	Types         = []string{
		"upload", "private", "public", "authenticated", "fetch", "list", "url2png",
		"sprite", "text", "multi", "facebook", "twitter", "twitter_name", "gravatar",
		"youtube", "hulu", "vimeo", "animoto", "worldstarhiphop", "dailymotion",
	}
)

// Examples returns example command lines for help, as a new slice.
func Examples() []string {
	return []string{
		"cld url sample",
		"cld url sample c_fill,h_200,w_300",
		"cld url sample c_fill,g_auto,h_200,w_300/f_auto/q_auto",
		"cld url sample c_scale,w_300 --sign",
		"cld url intro --resource-type video --format mp4",
		"cld url sample --json",
	}
}

// OldShortFlags maps the old CLI's multi-letter short flags, which pflag cannot declare, to the
// long flags the integration layer rewrites them to before parsing.
func OldShortFlags() map[string]string {
	return map[string]string{"-rt": "--resource_type"}
}

// The object's field names. url is the ID, so -q prints the URL.
const (
	fieldPublicID = "public_id"
	fieldURL      = "url"
)

// Fields returns the object's field names in order, as a new slice.
func Fields() []string { return []string{fieldPublicID, fieldURL} }

// NonInteractiveOpenWarning is the warning for --open in a run that cannot open a browser.
const NonInteractiveOpenWarning = "--open does nothing in a non-interactive run."

// Options are the command's own flags.
type Options struct {
	// ResourceType is -rt, --resource_type (also --resource-type): image, video or raw.
	ResourceType string
	// Type is -t, --type: the delivery type.
	Type string
	// Open is -o, --open: open the URL in a browser (interactive runs only).
	Open bool
	// Sign is -s, --sign: sign the URL.
	Sign bool
	// Format is --format: the file extension to deliver, such as webp.
	Format string
	// Version is --asset-version: the asset version to put in the URL. (Not --version, which is
	// the global flag.)
	Version string
}

// BindFlags adds the command's flags to fs, bound to o.
func BindFlags(fs *pflag.FlagSet, o *Options) {
	fs.StringVar(&o.ResourceType, "resource-type", DefaultResourceType, "The asset `type`: image, video or raw (old forms -rt, --resource_type)")
	fs.StringVar(&o.ResourceType, "resource_type", DefaultResourceType, "Same as --resource-type")
	_ = fs.MarkHidden("resource_type")
	fs.StringVarP(&o.Type, "type", "t", DefaultType, "The delivery `type`: upload, private, authenticated, list...")
	fs.BoolVarP(&o.Open, "open", "o", false, "Open the URL in a browser")
	fs.BoolVarP(&o.Sign, "sign", "s", false, "Sign the URL")
	fs.StringVar(&o.Format, "format", "", "Deliver in this `format`, such as webp or mp4")
	fs.StringVar(&o.Version, "asset-version", "", "Put this asset `version` in the URL")
}

// Run builds the URL and returns one object: public_id and url (the ID). It makes no request.
// It needs the cloud name, and the API secret when signing; with no credentials it is
// AUTH_MISSING. It never writes to a stream; --open launches a browser only in an interactive
// run.
func (o *Options) Run(rc *runctx.Context, args []string) (output.Result, error) {
	if len(args) < MinArgs || len(args) > MaxArgs || args[0] == "" {
		return output.Result{}, assets.UsageError("cld url needs a public ID and at most one transformation.",
			"Pass the public ID, then optionally one transformation, for example: cld url sample c_fill,h_200,w_300")
	}
	publicID, transformation := args[0], ""
	if len(args) == 2 {
		transformation = args[1]
	}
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
	if err := assets.CheckChoice("--type", typ, Types...); err != nil {
		return output.Result{}, err
	}
	version := strings.TrimPrefix(o.Version, "v")
	if o.Version != "" && (version == "" || strings.Trim(version, "0123456789") != "") {
		return output.Result{}, assets.UsageError(fmt.Sprintf("--asset-version %q is not a version number.", o.Version),
			"Pass the number from the asset's version field, for example --asset-version 1700000000.")
	}

	sign := o.Sign
	source := publicID
	switch typ {
	case "authenticated":
		sign = true
	case "list":
		source += ".json"
	}

	creds, err := rc.Credentials()
	if err != nil {
		return output.Result{}, err
	}
	if sign && creds.SignIn != "" {
		return output.Result{}, config.NeedsSecret(creds, "Signing a URL", "drop --sign")
	}
	if sign && creds.APISecret == "" {
		e := clierr.New(clierr.AuthMissing, "Signing a URL needs the API secret, and the credentials have none.")
		e.Fix = "Set CLOUDINARY_URL to cloudinary://<key>:<secret>@<cloud>, or drop --sign."
		return output.Result{}, e
	}
	url, err := cldurl.BuildSimple(assets.DeliveryConfig(creds), source, cldurl.Simple{
		ResourceType:      rt,
		Type:              typ,
		Format:            o.Format,
		Version:           version,
		RawTransformation: transformation,
		Sign:              sign,
	})
	if err != nil {
		return output.Result{}, err
	}

	res := output.Object(output.NewRecord(fieldURL,
		output.Field{Name: fieldPublicID, Value: publicID},
		output.Field{Name: fieldURL, Value: url},
	))
	res.Outcome = "Built the URL for " + publicID + "; no request was made, so the asset was not checked."
	if w := assets.UnclaimedWarning(rc, creds); w != "" {
		res.Warnings = append(res.Warnings, w)
	}
	if o.Open {
		if !interact.Interactive(rc) {
			res.Warnings = append(res.Warnings, NonInteractiveOpenWarning)
		} else if rc.OpenURL != nil {
			// The browser is opened only through rc.OpenURL, which main sets; with none (every
			// test) nothing is opened.
			if err := rc.OpenURL(url); err != nil {
				res.Warnings = append(res.Warnings, "Could not open a browser: "+err.Error())
			}
		}
	}
	return res, nil
}
