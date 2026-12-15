// Package upload sends one local file, or one remote URL, to Cloudinary's upload endpoint through
// transport.Client, as the Python SDK and the old CLI do.
//
// A file up to Options.Threshold bytes goes in one signed multipart request. A larger file goes
// in parts: each part is its own signed request to the same endpoint, carrying the same
// X-Unique-Upload-Id and its own Content-Range. A part that fails with NETWORK, TIMEOUT or a 5xx
// is sent again with the same range and ID; after each accepted part a session is saved under
// Options.StateDir, so running the same upload again continues from the first part not yet
// accepted. The session is removed when the upload finishes.
//
// What the service does with parts, observed against a product environment (resource_type raw,
// 14,000,000-byte files in parts of 6,000,000 bytes):
//
//   - Every part but the last must be at least 5 MiB: a 5,000,000-byte part is rejected with 400
//     "All parts except EOF-chunk must be larger than 5mb"; a part of exactly 5,242,880 bytes is
//     accepted. Hence minPartSize.
//   - A part that is not the last answers 200 with {"bytes","done","kind","public_id",
//     "resource_type"}: done is false and bytes is the total the service holds for that upload
//     ID so far (6,000,000 then 12,000,000), not the part's own size.
//   - The last part answers with the normal upload result plus "done": true; bytes was the whole
//     file (14,000,000).
//   - Continuing later works: parts 1 and 2, a 20-second pause, then part 3 from a new client
//     with the same upload ID finished the upload with the right size. Resume needs no restart.
//   - Sending a part again is safe: part 1 twice (same range and ID), then parts 2 and 3, gave
//     bytes 6,000,000 after both copies of part 1 and the right final size. Part retry is safe.
//   - A last part sent while earlier parts are missing answers done false, so done false on the
//     last part means the upload did not finish.
//   - The repeated part's answer named the public ID with the file's extension added (raw
//     resources keep it), unlike the other non-final answers. So a public ID learned from a
//     response is taken from the first accepted part only and never replaced afterwards.
//   - The first part's file name is checked against the environment's allowed formats; later
//     parts were not.
//
// The package uses only the standard library and other internal/core packages, and writes to
// no stream: progress goes to Options.Progress.
package upload

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Defaults applied to a zero Options field.
const (
	// DefaultResourceType lets the service decide image, video or raw.
	DefaultResourceType = "auto"
	// DefaultPartSize is the old CLI's part size.
	DefaultPartSize int64 = 20_000_000
	// DefaultThreshold is the size above which a file goes in parts, as in the old CLI.
	DefaultThreshold int64 = 20_000_000
	// DefaultMaxPartRetries is how many times a failed part is sent again.
	DefaultMaxPartRetries = 3
	// MinPartSize is the smallest part the service accepts for any part but the last (5 MiB,
	// observed: 5,000,000 bytes is rejected, 5,242,880 accepted).
	MinPartSize int64 = 5 << 20
)

// Progress event names.
const (
	// EventPart follows each accepted part (and the single request): file, part, parts,
	// bytes_sent, bytes_total.
	EventPart = "upload.part"
	// EventRetry precedes sending a failed part again: file, part, attempt, code.
	EventRetry = "upload.retry"
	// EventResumed says a saved session is continued: file, part (the next one), bytes_accepted.
	EventResumed = "upload.resumed"
	// EventRestart says a resumed upload starts again from byte 0 with a new upload ID because
	// the service no longer held the earlier parts: file, reason.
	EventRestart = "upload.restart"
	// EventWarning reports a problem that does not stop the upload (the session could not be
	// saved): file, message.
	EventWarning = "upload.warning"
)

// Params are upload parameters in wire form, in order, for example {"public_id", "x"},
// {"tags", "a,b"}, {"overwrite", false}. Timestamp, signature and api_key are added when sending.
type Params []transport.Pair

// Options control one upload. Zero values take the defaults above.
type Options struct {
	// ResourceType is image, video, raw or auto (the default).
	ResourceType string
	// PartSize is the size of each part but the last; at least MinPartSize.
	PartSize int64
	// Threshold: a file strictly larger goes in parts.
	Threshold int64
	// StateDir is where sessions are saved; "" saves none, so nothing can be resumed.
	StateDir string
	// MaxPartRetries is how many times a failed part is sent again; 0 is the default (3) and a
	// negative value sends each part once.
	MaxPartRetries int
	// Progress, when set, receives the events named Event* with key and value pairs.
	Progress func(event string, kv ...any)
	// SecretURL, for Remote, marks the address secret: it is sent unchanged, but a dry run
	// describes it as ****, its text goes to the client's DeclareSecret, and progress events
	// name it as ****. For an address that carries a signature or token (`cld clone`).
	SecretURL bool
	// Name is how File's progress events and messages name the file; "" names it by the path as
	// given. A caller that opens a file by a path the user did not type (cld sync: the absolute
	// path under the synced folder) names it as its own rows do.
	Name string

	// minPartSize replaces MinPartSize when positive; tests use it to work with small files.
	minPartSize int64
}

// Result is the outcome of an upload.
type Result struct {
	// Body is the final response body, unchanged; in a dry run, the description of the request
	// (the first part's, with a "parts" count, for an upload in parts).
	Body []byte
	// Parts is how many parts the file is sent in: 1 for a single request.
	Parts int
	// Resumed is true when a saved session was continued.
	Resumed bool
	// DryRun is true when nothing was sent.
	DryRun bool
}

// File uploads the file at path with params. A file larger than opt.Threshold is sent in parts
// and can be resumed (see the package comment). A missing or unreadable file is IO; a directory
// or an empty file is USAGE. A cancelled ctx stops before the next part, keeps the session and
// returns an error wrapping ctx.Err().
func File(ctx context.Context, c *transport.Client, path string, params Params, opt Options) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	opt, err := opt.withDefaults()
	if err != nil {
		return Result{}, err
	}
	if opt.Name == "" {
		opt.Name = path
	}
	info, err := os.Stat(path)
	if err != nil {
		return Result{}, fileError(opt.Name, err)
	}
	if info.IsDir() {
		e := clierr.New(clierr.Usage, opt.Name+" is a folder, not a file.")
		e.Fix = "Name a file to upload; to upload a folder's files, name each file."
		return Result{}, e
	}
	if info.Size() == 0 {
		return Result{}, EmptyFileError(opt.Name)
	}
	f, err := os.Open(path) //nolint:gosec // the caller names the file to upload
	if err != nil {
		return Result{}, fileError(opt.Name, err)
	}
	defer func() { _ = f.Close() }()

	if info.Size() <= opt.Threshold {
		return single(ctx, c, path, f, info.Size(), params, opt)
	}
	return inParts(ctx, c, path, f, info, params, opt)
}

// EmptyFileError is the USAGE error for the empty file at path: the service does not accept one.
// A caller that finds an empty file before calling File reports it with this error, so both read
// the same.
func EmptyFileError(path string) *clierr.Error {
	e := clierr.New(clierr.Usage, path+" is empty.")
	e.Fix = "Choose a file with content; the service does not accept an empty file."
	return e
}

// Remote asks the service to fetch url and store it, in one signed request. It is never sent in
// parts and saves no session.
func Remote(ctx context.Context, c *transport.Client, url string, params Params, opt Options) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	opt, err := opt.withDefaults()
	if err != nil {
		return Result{}, err
	}
	if strings.TrimSpace(url) == "" {
		e := clierr.New(clierr.Usage, "No address to upload from.")
		e.Fix = "Give the address of the file to upload, starting with https://."
		return Result{}, e
	}
	body := append(withoutFile(params), transport.Pair{Key: "file", Value: url, Secret: opt.SecretURL})
	upath, err := uploadPath(c, opt.ResourceType)
	if err != nil {
		return Result{}, err
	}
	resp, err := c.Do(ctx, transport.Request{
		Method:   "POST",
		Path:     upath,
		Body:     body,
		Encoding: transport.EncodingMultipart,
		Auth:     transport.AuthSigned,
		Write:    true,
	})
	if err != nil {
		return Result{}, err
	}
	if !resp.DryRun {
		shown := url
		if opt.SecretURL {
			shown = "****"
		}
		opt.emit(EventPart, "file", shown, "part", 1, "parts", 1, "bytes_sent", int64(0), "bytes_total", int64(0))
	}
	return Result{Body: resp.Body, Parts: 1, DryRun: resp.DryRun}, nil
}

// single sends the whole file in one request. It is never sent again automatically.
func single(ctx context.Context, c *transport.Client, path string, f *os.File, size int64, params Params, opt Options) (Result, error) {
	upath, err := uploadPath(c, opt.ResourceType)
	if err != nil {
		return Result{}, err
	}
	resp, err := c.Do(ctx, transport.Request{
		Method:   "POST",
		Path:     upath,
		Body:     withoutFile(params),
		File:     &transport.FilePart{Name: filepath.Base(path), Reader: f, Size: size},
		Encoding: transport.EncodingMultipart,
		Auth:     transport.AuthSigned,
		Write:    true,
	})
	if err != nil {
		return Result{}, err
	}
	if !resp.DryRun {
		opt.emit(EventPart, "file", opt.Name, "part", 1, "parts", 1, "bytes_sent", size, "bytes_total", size)
	}
	return Result{Body: resp.Body, Parts: 1, DryRun: resp.DryRun}, nil
}

// withDefaults fills zero fields and checks the part size.
func (o Options) withDefaults() (Options, error) {
	if o.ResourceType == "" {
		o.ResourceType = DefaultResourceType
	}
	if o.PartSize == 0 {
		o.PartSize = DefaultPartSize
	}
	if o.Threshold == 0 {
		o.Threshold = DefaultThreshold
	}
	if o.MaxPartRetries == 0 {
		o.MaxPartRetries = DefaultMaxPartRetries
	} else if o.MaxPartRetries < 0 {
		o.MaxPartRetries = 0
	}
	minimum := MinPartSize
	if o.minPartSize > 0 {
		minimum = o.minPartSize
	}
	if o.PartSize < minimum {
		e := clierr.New(clierr.Usage, "The part size is below the service's minimum of 5 MiB.")
		e.Fix = "Use a part size of at least 5242880 bytes."
		return o, e
	}
	if o.Threshold < 0 {
		e := clierr.New(clierr.Usage, "The size above which a file goes in parts cannot be negative.")
		e.Fix = "Use a threshold of 0 for the default, or a positive number of bytes."
		return o, e
	}
	return o, nil
}

func (o Options) emit(event string, kv ...any) {
	if o.Progress != nil {
		o.Progress(event, kv...)
	}
}

// uploadPath is the upload endpoint for the client's cloud and resourceType; a cloud or
// resource type with a "." or ".." part is USAGE (transport.PathSegment).
func uploadPath(c *transport.Client, resourceType string) (string, error) {
	cloud, err := transport.PathSegment(c.Creds.CloudName, false)
	if err != nil {
		return "", err
	}
	rt, err := transport.PathSegment(resourceType, false)
	if err != nil {
		return "", err
	}
	return "/v1_1/" + cloud + "/" + rt + "/upload", nil
}

// withoutFile returns params without any "file" entry: the file is the request's file part.
func withoutFile(params Params) []transport.Pair {
	out := make([]transport.Pair, 0, len(params)+1)
	for _, p := range params {
		if p.Key != "file" {
			out = append(out, p)
		}
	}
	return out
}

// fileError maps a failure to stat or open path.
func fileError(path string, err error) error {
	e := clierr.New(clierr.IO, "Could not read "+path+".")
	switch {
	case errors.Is(err, fs.ErrNotExist):
		e.Message = path + " does not exist."
		e.Fix = "Check the path " + path + ", then run the same command."
	case errors.Is(err, fs.ErrPermission):
		e.Message = "No permission to read " + path + "."
		e.Fix = "Allow reading " + path + ", or upload a copy you can read."
	default:
		e.Fix = "Check that " + path + " is a readable file, then run the same command."
	}
	return e
}

// partAnswer is what a part's response says about the upload; every field is optional.
type partAnswer struct {
	Done     *bool        `json:"done"`
	Bytes    *json.Number `json:"bytes"`
	PublicID *string      `json:"public_id"`
}

// readAnswer reads the fields cld uses from a part's response. A body that is not a JSON object
// gives an empty answer: the response is never rejected for its shape.
func readAnswer(body []byte) partAnswer {
	var a partAnswer
	_ = json.Unmarshal(body, &a)
	return a
}
