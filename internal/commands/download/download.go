// Package download is the `cld download <public_id>` command: it saves an asset's stored
// original, byte for byte, to a local file.
//
// Steps:
//
//  1. GET /v1_1/<cloud>/resources/<resource_type>/<type>/<public_id> (one Admin API call) for
//     the asset's format, size and etag; an unknown asset is NOT_FOUND with the fix `cld get`
//     gives.
//  2. Build the signed Admin download address of the stored original with the CLI's own URL
//     code (cldurl.PrivateDownloadURL, the SDK's private_download_url): every delivery type,
//     private included. The address carries a signature, so it is declared secret before it is
//     used: it never appears in a dry run, a progress line, an error or a next action.
//  3. GET that address (transport.Client.Fetch: no credentials in headers; the signature
//     authenticates it) and stream the body to a temporary file next to the destination,
//     computing its MD5. When the metadata gave an etag, the MD5 must equal it; a mismatch is a
//     failed download (API) and the temporary file is removed. Otherwise it is renamed into
//     place. A failure or an interruption removes the temporary file, so no partial file is ever
//     left under the final name.
//
// The destination is --to: a file path, or an existing directory to save into; by default the
// current directory. The file name is the last segment of the public ID plus "." and the format,
// unless it already ends so (raw files keep their extension in the public ID). Replacing an
// existing file asks first; --yes supplies the answer, and off a terminal it is required.
//
// --dry-run makes the read-only metadata request, writes nothing and reports the path it would
// write.
//
// Observed: the delivery address of an original (no transformation) served a
// re-encoded copy (a 779-byte JPEG as 384 bytes), while the download endpoint returned the stored
// bytes, whose MD5 is the etag. So the command uses the download endpoint.
//
// Arguments: exactly one public ID (min 1, max 1).
package download

import (
	"crypto/md5" //nolint:gosec // MD5 is the service's etag, not a security use
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	neturl "net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/cldurl"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/config"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/fsname"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/interact"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/sign"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Use is the command's usage line.
const Use = "download <public_id>"

// Short is the command's one-line summary.
const Short = "Save an asset's original to a local file; asks before replacing one."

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

// The object's field names; path is the ID.
const (
	FieldPublicID = "public_id"
	FieldPath     = "path"
	FieldBytes    = "bytes"
)

// Examples returns example command lines for help, as a new slice.
func Examples() []string {
	return []string{
		"cld download sample",
		"cld download products/shoe --to ./images/",
		"cld download intro --resource-type video --to intro.mp4 --yes",
	}
}

// Fields returns the object's field names in order: public_id, path, bytes.
func Fields() []string { return []string{FieldPublicID, FieldPath, FieldBytes} }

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
	// To is --to: the file, or an existing directory to save into; "" is the current directory.
	To string
}

// BindFlags adds the command's flags to fs, bound to o.
func BindFlags(fs *pflag.FlagSet, o *Options) {
	fs.StringVar(&o.ResourceType, "resource-type", DefaultResourceType, "The asset's `type`: image, video or raw")
	assets.NoteGiven(fs, "resource-type", &o.ResourceTypeSet)
	fs.StringVar(&o.Type, "type", DefaultType, "The delivery `type`: upload, private or authenticated")
	assets.NoteGiven(fs, "type", &o.TypeSet)
	fs.StringVar(&o.To, "to", "", "Save to this file `path`, or into this existing directory (default: the current directory)")
}

// Run downloads the asset named by args[0] and returns one object: public_id, path and bytes.
// It never writes to a stream.
func (o *Options) Run(rc *runctx.Context, args []string) (output.Result, error) {
	if len(args) != 1 || args[0] == "" {
		return output.Result{}, assets.UsageError("cld download needs exactly one public ID.",
			"Pass one public ID, for example: cld download sample")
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
	dest, isDir, err := o.destination()
	if err != nil {
		return output.Result{}, err
	}

	creds, err := rc.Credentials()
	if err != nil {
		return output.Result{}, err
	}
	if creds.SignIn != "" {
		// The original is fetched through a private download address signed with the secret.
		return output.Result{}, config.NeedsSecret(creds, "Downloading an original", "")
	}
	cl, err := rc.Client()
	if err != nil {
		return output.Result{}, err
	}
	meta, err := o.metadata(rc, cl, creds.CloudName, rt, typ, id)
	if err != nil {
		return output.Result{}, err
	}
	if !isDir && dest != "" {
		// A --to that names a file: an identical file is left as it is, anything else is asked
		// about. The question waits for the metadata, which says what the asset's bytes are.
		dest = onDisk(rc, dest)
		if res, done, err := o.existing(rc, id, dest, meta); done || err != nil {
			return res, err
		}
	}
	// The format becomes a file extension and part of the URL: only a plain one is used.
	var warnings []string
	if meta.format != "" && !plainFormat(meta.format) {
		warnings = append(warnings, fmt.Sprintf(
			"The asset's format %q is not a plain file extension, so the file name and the URL leave it out.", meta.format))
		meta.format = ""
	}
	if isDir || dest == "" {
		name, err := fileName(id, meta.format)
		if err != nil {
			return output.Result{}, err
		}
		if err := writable(rc.GOOSName(), name); err != nil {
			return output.Result{}, err
		}
		if dest, err = inside(dest, name); err != nil {
			return output.Result{}, err
		}
		dest = onDisk(rc, dest)
		if res, done, err := o.existing(rc, id, dest, meta); done || err != nil {
			return res, err
		}
	}

	if rc.Options.DryRun {
		res := object(id, dest, meta.bytes)
		res.Warnings = warnings
		res.DryRun = true
		res.Outcome = fmt.Sprintf("Would save %s to %s (%s bytes).", id, dest, sizeText(meta.bytes))
		return res, nil
	}

	url := o.downloadURL(rc, creds, rt, typ, id, meta.format)
	if !rc.Options.TimeoutSet {
		cl.DefaultTimeout = 0 // a download can take as long as it needs
	}
	// A file there now was asked about (or is the asset's bytes already); with none, the save
	// must not replace one that appears meanwhile.
	_, statErr := os.Lstat(dest)
	n, err := save(rc, cl, url, dest, meta.etag, statErr == nil)
	if err != nil {
		var e *clierr.Error
		if errors.As(err, &e) && e.HTTPStatus != 0 {
			e.Message = fmt.Sprintf("The download of %s answered HTTP %d.", id, e.HTTPStatus)
			e.Fix = "Check the asset with: " + assets.GetHint(rc.GOOSName(), id) + ", then run the same command."
		}
		return output.Result{}, err
	}
	res := object(id, dest, n)
	res.Warnings = warnings
	res.Outcome = fmt.Sprintf("Saved %s to %s (%d bytes).", id, dest, n)
	return res, nil
}

// downloadURL is the signed Admin download address of the stored original, declared secret
// (the whole address and its signature) before anything can print it. A raw file keeps its
// extension in the public ID, so it is sent with no format, as sync does.
func (o *Options) downloadURL(rc *runctx.Context, creds config.Credentials, rt, typ, id, format string) string {
	if rt == "raw" {
		format = ""
	} else {
		format = formatFor(id, format)
	}
	now := time.Now
	if rc.Now != nil {
		now = rc.Now
	}
	alg, _ := sign.ParseAlgorithm(creds.Options["signature_algorithm"]) // anything else is SHA-1
	u := cldurl.PrivateDownloadURL(cldurl.Download{
		APIHost: creds.APIHost, CloudName: creds.CloudName, APIKey: creds.APIKey, APISecret: creds.APISecret,
		Algorithm: alg, PublicID: id, Format: format, ResourceType: rt, Type: typ, Timestamp: now().Unix(),
	})
	rc.DeclareSecret(u)
	if parsed, err := neturl.Parse(u); err == nil {
		rc.DeclareSecret(parsed.Query().Get("signature"))
	}
	return u
}

// destination returns where --to points: "" for the current directory, else the path, and
// whether it is an existing directory.
func (o *Options) destination() (string, bool, error) {
	if o.To == "" {
		return "", false, nil
	}
	info, err := os.Stat(o.To)
	switch {
	case err == nil && info.IsDir():
		return o.To, true, nil
	case err == nil && !info.Mode().IsRegular():
		return "", false, assets.UsageError(o.To+" is not a regular file or a directory.",
			"Pass --to with a file path or an existing directory.")
	case err == nil, errors.Is(err, fs.ErrNotExist):
		dir := filepath.Dir(o.To)
		if st, derr := os.Stat(dir); derr != nil || !st.IsDir() {
			e := clierr.New(clierr.IO, "The directory "+dir+" does not exist.")
			e.Fix = "Create " + dir + " first, or pass --to with an existing directory."
			return "", false, e
		}
		return o.To, false, nil
	}
	e := clierr.New(clierr.IO, "Could not check "+o.To+".")
	e.Fix = "Check the path and its permissions, then run the same command."
	return "", false, e
}

// onDisk is dest spelt as the file already there, when the file system keeps another spelling
// of its name as the same file (letter case on macOS and Windows, Unicode normalisation on
// macOS): the question, the identical-file check, the write and the result then name the file
// that is really there, so a download never replaces a file the user was not told about.
// Otherwise dest as given.
func onDisk(rc *runctx.Context, dest string) string {
	name := rc.FileNames().OnDisk(dest)
	if name == "" || name == filepath.Base(dest) {
		return dest
	}
	return filepath.Join(filepath.Dir(dest), name)
}

// existing decides what to do about a file already at dest: none, or one to replace after the
// question (done false); one whose MD5 equals the asset's etag, which is the asset's bytes
// already (done, a result saying so, nothing asked or written, in a dry run too); or one the
// user does not want replaced (done, declined). The MD5 is the one sync compares.
func (o *Options) existing(rc *runctx.Context, id, dest string, md meta) (output.Result, bool, error) {
	if md.etag != "" {
		if sum, err := fileMD5(dest); err == nil && sum == md.etag {
			res := object(id, dest, md.bytes)
			res.DryRun = rc.Options.DryRun
			res.Outcome = fmt.Sprintf("%s already holds %s (same MD5); nothing to do.", dest, id)
			return res, true, nil
		}
	}
	ok, err := confirmReplace(rc, dest)
	if err != nil {
		return output.Result{}, true, err
	}
	if !ok {
		return declined(id, dest), true, nil
	}
	return output.Result{}, false, nil
}

// fileMD5 returns the lower-case hex MD5 of the regular file at p.
func fileMD5(p string) (string, error) {
	info, err := os.Stat(p)
	if err != nil || !info.Mode().IsRegular() {
		return "", fs.ErrNotExist
	}
	f, err := os.Open(p) //nolint:gosec // the destination the user named
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := md5.New() //nolint:gosec // the service's etag, not a security use
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// confirmReplace asks before replacing an existing file at p; true when p does not exist.
func confirmReplace(rc *runctx.Context, p string) (bool, error) {
	info, err := os.Stat(p)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err == nil && info.IsDir() {
		return false, assets.UsageError(p+" is a directory.", "Pass --to with another file name.")
	}
	return interact.Confirm(rc, "Replace "+p+"?")
}

// declined is the result when the user does not want p replaced.
func declined(id, p string) output.Result {
	res := object(id, p, nil)
	res.Outcome = "Nothing saved; " + p + " was left as it was."
	return res
}

func object(id, p string, bytes any) output.Result {
	return output.Object(output.NewRecord(FieldPath,
		output.Field{Name: FieldPublicID, Value: id},
		output.Field{Name: FieldPath, Value: p},
		output.Field{Name: FieldBytes, Value: bytes},
	))
}

// sizeText is the metadata's byte count as text, "unknown" when it has none.
func sizeText(v any) string {
	if v == nil {
		return "unknown"
	}
	return fmt.Sprint(v)
}

// meta is what the metadata request tells.
type meta struct {
	format string
	etag   string // the MD5 of the stored original, lower-case hex; "" when absent
	bytes  any    // json.Number, or nil
}

// metadata fetches the asset's details.
func (o *Options) metadata(rc *runctx.Context, cl *transport.Client, cloud, rt, typ, id string) (meta, error) {
	path, err := assets.ResourcePath(cloud, rt, typ, id)
	if err != nil {
		return meta{}, err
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
			if o.To != "" {
				flags = append(flags, "--to", o.To)
			}
			loc := assets.Locator{Client: cl, Cloud: cloud, At: assets.Place{ResourceType: rt, Type: typ},
				ResourceTypeSet: o.ResourceTypeSet, TypeSet: o.TypeSet, GOOS: rc.GOOSName()}
			return meta{}, loc.One(rc.Context(), rc.Warn, id, e, []string{"cld", "download"}, flags, []string{id})
		}
		return meta{}, e
	}
	if err != nil {
		return meta{}, err
	}
	m, err := assets.Decode(resp.Body)
	if err != nil {
		return meta{}, err
	}
	var md meta
	md.format, _ = m[assets.FieldFormat].(string)
	md.bytes = m[assets.FieldBytes]
	if etag, _ := m["etag"].(string); etag != "" {
		md.etag = strings.ToLower(strings.Trim(etag, `"`))
	}
	return md, nil
}

// fileName is the last segment of id plus "." and format, unless it already ends so.
func fileName(id, format string) (string, error) {
	base := path.Base(id)
	if base == "." || base == ".." || base == "/" || base == "" {
		return "", assets.UsageError(fmt.Sprintf("The public ID %q gives no file name.", id),
			"Pass --to with a file name, for example --to asset.jpg.")
	}
	if f := formatFor(id, format); f != "" {
		base += "." + f
	}
	return base, nil
}

// writable refuses a file name taken from the public ID that the system goos would not keep as
// a file under that name: on Windows a device name (nul.jpg, CON: the bytes would go to the
// device and no file would appear) or a name ending with a dot or a space (Windows drops it, so
// another file could be written). USAGE, naming --to, before anything is written.
func writable(goos, name string) error {
	if goos != "windows" {
		return nil
	}
	why := ""
	switch {
	case fsname.ReservedOnWindows(name):
		why = "is a device name on Windows, where the file would never be written"
	case strings.HasSuffix(name, ".") || strings.HasSuffix(name, " "):
		why = "ends with a dot or a space, which Windows drops"
	case strings.ContainsAny(name, `<>:"|?*`):
		why = "has a character Windows does not allow in a file name"
	}
	if why == "" {
		return nil
	}
	return assets.UsageError(fmt.Sprintf("The file name %q %s.", name, why),
		"Pass --to with another file name, for example --to asset.jpg.")
}

// plainFormat reports whether format can be a file extension: 1 to 10 ASCII letters and digits,
// so it cannot hold a path separator or "..".
func plainFormat(format string) bool {
	if len(format) < 1 || len(format) > 10 {
		return false
	}
	for _, c := range format {
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		default:
			return false
		}
	}
	return true
}

// inside joins dir ("" for the current directory) and name, and returns the path only when it
// is a file directly in dir, comparing cleaned absolute paths; anything else, such as a public
// ID whose last segment climbs out of dir, is IO.
func inside(dir, name string) (string, error) {
	p := filepath.Join(dir, name)
	absDir, err1 := filepath.Abs(filepath.Join(dir, "."))
	absP, err2 := filepath.Abs(p)
	if err1 != nil || err2 != nil || filepath.Dir(absP) != absDir || filepath.Base(absP) != name {
		where := dir
		if where == "" {
			where = "the current directory"
		}
		e := clierr.New(clierr.IO, fmt.Sprintf("The file name %q would not be inside %s.", name, where))
		e.Fix = "Pass --to with a file path, for example --to asset.jpg."
		return "", e
	}
	return p, nil
}

// formatFor is the extension to add to id: format, unless id already ends with it (a raw file
// keeps its extension in the public ID).
func formatFor(id, format string) string {
	if format == "" || path.Ext(id) == "."+format {
		return ""
	}
	return format
}

// save fetches url into a temporary file in dest's directory and renames it to dest. When etag
// is not empty the MD5 of the bytes must equal it, else the download fails with API. On any
// failure, including cancellation, the temporary file is removed and dest is untouched.
//
// With replace false (nothing was at dest when the run looked), the file is placed with a hard
// link, which fails in one step when anything answers to dest by then (another program's file,
// or one the disk keeps as the same name): nothing is replaced, CONFLICT. On a file system with
// no hard links (FAT, exFAT, some network shares) it falls back to a rename, which would
// replace a file created in that moment.
func save(rc *runctx.Context, cl *transport.Client, url, dest, etag string, replace bool) (n int64, err error) {
	dir := filepath.Dir(dest)
	tmp, err := os.CreateTemp(dir, ".cld-download-*")
	if err != nil {
		e := clierr.New(clierr.IO, "Could not create a file in "+dir+".")
		e.Fix = "Check that " + dir + " exists and is writable, then run the same command."
		return 0, e
	}
	tmpName := tmp.Name()
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	h := md5.New() //nolint:gosec // the service's etag, not a security use
	got, err := cl.Fetch(rc.Context(), url, io.MultiWriter(tmp, h))
	if err != nil {
		return 0, err
	}
	if sum := hex.EncodeToString(h.Sum(nil)); etag != "" && sum != etag {
		e := clierr.New(clierr.API, fmt.Sprintf("The downloaded bytes do not match the asset's etag (MD5 %s, etag %s).", sum, etag))
		e.Fix = clierr.RetryThenReport("Nothing was saved. Run the same command again")
		err = e
		return 0, e
	}
	if err = tmp.Sync(); err == nil {
		err = tmp.Close()
	}
	if err == nil {
		err = os.Chmod(tmpName, 0o644)
	}
	if err == nil && !replace {
		switch lerr := os.Link(tmpName, dest); {
		case lerr == nil:
			_ = os.Remove(tmpName)
			return got.Bytes, nil
		case errors.Is(lerr, fs.ErrExist):
			e := clierr.New(clierr.Conflict, dest+" appeared while the download ran; it was not replaced.")
			e.Fix = "Check " + dest + ", then run the same command (with --yes to replace it)."
			err = e
			return 0, e
		}
	}
	if err == nil {
		err = os.Rename(tmpName, dest)
	}
	if err != nil {
		e := clierr.New(clierr.IO, "Could not write "+dest+".")
		e.Fix = "Check the free space and the permissions of " + dir + ", then run the same command."
		return 0, e
	}
	return got.Bytes, nil
}

// ResourceTypes are the values --resource-type takes.
var ResourceTypes = []string{"image", "video", "raw"}
