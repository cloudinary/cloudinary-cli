package upload

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// upload is one upload in parts in progress.
type upload struct {
	c        *transport.Client
	opt      Options
	endpoint string // uploadPath, checked when the upload starts
	path     string // as given; opt.Name names it in messages and events
	file     *os.File
	params   []transport.Pair
	userPID  bool // params name a public_id: it is never replaced
	sess     *session
	st       store
	parts    int
	resumed  bool
	restarts int
}

// inParts sends f in parts of opt.PartSize, resuming a matching saved session.
func inParts(ctx context.Context, c *transport.Client, path string, f *os.File, info fs.FileInfo, params Params, opt Options) (Result, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return Result{}, fileError(opt.Name, err)
	}
	size := info.Size()
	endpoint, err := uploadPath(c, opt.ResourceType)
	if err != nil {
		return Result{}, err
	}
	u := &upload{
		endpoint: endpoint,
		c:        c, opt: opt, path: path, file: f,
		params:  withoutFile(params),
		userPID: hasParam(params, "public_id"),
		parts:   int((size + opt.PartSize - 1) / opt.PartSize),
	}
	fresh := &session{
		File:       abs,
		Size:       size,
		ModTime:    info.ModTime(),
		ParamsHash: paramsHash(c.Creds.CloudName, opt.ResourceType, params),
		PartSize:   opt.PartSize,
	}
	if c.DryRun {
		return u.dryRun(ctx, fresh)
	}

	u.st = store{dir: opt.StateDir}
	if saved := u.st.load(abs); saved != nil {
		if saved.matches(fresh) {
			u.sess, u.resumed = saved, true
			opt.emit(EventResumed, "file", opt.Name, "part", partNumber(saved.BytesAccepted, opt.PartSize),
				"bytes_accepted", saved.BytesAccepted)
		} else {
			u.st.remove(abs)
		}
	}
	if u.sess == nil {
		if fresh.UploadID, err = newUploadID(); err != nil {
			return Result{}, err
		}
		u.sess = fresh
	}

	body, err := u.run(ctx)
	if err != nil {
		return Result{}, err
	}
	u.st.remove(abs)
	return Result{Body: body, Parts: u.parts, Resumed: u.resumed}, nil
}

// run sends the parts from the session's BytesAccepted to the end and returns the last part's
// response body.
func (u *upload) run(ctx context.Context) ([]byte, error) {
	size := u.sess.Size
	for {
		start := u.sess.BytesAccepted
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("upload stopped: %w", err)
		}
		end := min(start+u.sess.PartSize, size)
		part := partNumber(start, u.sess.PartSize)
		resp, err := u.sendPart(ctx, start, end, part)
		if err != nil {
			return nil, err
		}
		a := readAnswer(resp.Body)
		last := end == size
		if last {
			if a.Done != nil && !*a.Done {
				// The service holds fewer bytes than were sent: earlier parts are gone.
				if restarted, err := u.restart("the service did not finish the upload from the saved parts"); restarted {
					continue
				} else if err != nil {
					return nil, err
				}
				u.st.remove(u.sess.File)
				e := clierr.New(clierr.API, "The service did not finish the upload of "+u.opt.Name+".")
				e.Fix = "Run the same command again; the upload starts over."
				return nil, e
			}
			u.opt.emit(EventPart, "file", u.opt.Name, "part", part, "parts", u.parts, "bytes_sent", end, "bytes_total", size)
			return resp.Body, nil
		}
		if u.resumed && a.Bytes != nil {
			// bytes is what the service holds for this upload ID; after a resume it must
			// include the parts saved as accepted.
			if held, err := strconv.ParseInt(a.Bytes.String(), 10, 64); err == nil && held != end {
				if restarted, err := u.restart("the service no longer holds the saved parts"); restarted {
					continue
				} else if err != nil {
					return nil, err
				}
			}
		}
		if !u.userPID && u.sess.PublicID == "" && a.PublicID != nil {
			u.sess.PublicID = *a.PublicID
		}
		u.sess.BytesAccepted = end
		if err := u.st.save(u.sess); err != nil {
			u.opt.emit(EventWarning, "file", u.opt.Name, "message", "Could not save the upload state, so this upload cannot be resumed: "+err.Error())
			u.st = store{}
		}
		u.opt.emit(EventPart, "file", u.opt.Name, "part", part, "parts", u.parts, "bytes_sent", end, "bytes_total", size)
	}
}

// restart starts a resumed upload again from byte 0 with a new upload ID, once. It returns
// false when this upload was not resumed or has already restarted.
func (u *upload) restart(reason string) (bool, error) {
	if !u.resumed || u.restarts > 0 {
		return false, nil
	}
	id, err := newUploadID()
	if err != nil {
		return false, err
	}
	u.restarts++
	u.resumed = false
	u.sess.UploadID, u.sess.BytesAccepted, u.sess.PublicID = id, 0, ""
	u.st.remove(u.sess.File)
	u.opt.emit(EventRestart, "file", u.opt.Name, "reason", reason)
	return true, nil
}

// sendPart sends bytes [start, end) and sends it again, with the same range and upload ID, after
// NETWORK, TIMEOUT or a 5xx, up to MaxPartRetries times, while the client's deadline has not
// passed. The retry event is emitted by the send itself (transport.Request.OnSend), after the
// client has checked its deadline on the same reading of the clock, so it is emitted only for a
// send that is made. Each send has a fresh timestamp and signature (transport signs every call).
func (u *upload) sendPart(ctx context.Context, start, end int64, part int) (transport.Response, error) {
	var last *clierr.Error
	for attempt := 0; ; attempt++ {
		req := u.partRequest(start, end)
		if attempt > 0 {
			announced, n, code := false, attempt, string(last.Code)
			req.OnSend = func() {
				if !announced {
					announced = true
					u.opt.emit(EventRetry, "file", u.opt.Name, "part", part, "attempt", n, "code", code)
				}
			}
		}
		resp, err := u.c.Do(ctx, req)
		if err == nil {
			return resp, nil
		}
		if attempt >= u.opt.MaxPartRetries || !retryable(err) || ctx.Err() != nil || u.c.Expired() {
			return transport.Response{}, err
		}
		errors.As(err, &last)
	}
}

// partRequest is the signed request for bytes [start, end), its data read from the file
// through a section reader so the part is streamed, never held in memory.
func (u *upload) partRequest(start, end int64) transport.Request {
	body := u.params
	if !u.userPID && u.sess.PublicID != "" {
		body = append(append(make([]transport.Pair, 0, len(body)+1), body...),
			transport.Pair{Key: "public_id", Value: u.sess.PublicID})
	}
	return transport.Request{
		Method: "POST",
		Path:   u.endpoint,
		Body:   body,
		File: &transport.FilePart{
			Name:   filepath.Base(u.path),
			Reader: io.NewSectionReader(u.file, start, end-start),
			Size:   end - start,
		},
		Encoding: transport.EncodingMultipart,
		Auth:     transport.AuthSigned,
		Headers: []transport.Pair{
			{Key: "X-Unique-Upload-Id", Value: u.sess.UploadID},
			{Key: "Content-Range", Value: fmt.Sprintf("bytes %d-%d/%d", start, end-1, u.sess.Size)},
		},
		Write: true,
	}
}

// dryRun describes the first part's request and adds the number of parts; it reads and writes
// no saved state.
func (u *upload) dryRun(ctx context.Context, fresh *session) (Result, error) {
	id, err := newUploadID()
	if err != nil {
		return Result{}, err
	}
	fresh.UploadID = id
	u.sess = fresh
	resp, err := u.c.Do(ctx, u.partRequest(0, min(fresh.PartSize, fresh.Size)))
	if err != nil {
		return Result{}, err
	}
	body := resp.Body
	if trimmed := bytes.TrimRight(body, " \n"); bytes.HasSuffix(trimmed, []byte("}")) {
		body = append(append(trimmed[:len(trimmed)-1:len(trimmed)-1], `,"parts":`+strconv.Itoa(u.parts)...), '}')
	}
	return Result{Body: body, Parts: u.parts, DryRun: true}, nil
}

// retryable reports whether a part may be sent again after err: NETWORK, TIMEOUT or a 5xx.
func retryable(err error) bool {
	var ce *clierr.Error
	if !errors.As(err, &ce) {
		return false
	}
	switch ce.Code {
	case clierr.Network, clierr.Timeout:
		return true
	case clierr.API:
		return ce.HTTPStatus >= 500 && ce.HTTPStatus <= 599
	}
	return false
}

// partNumber is the 1-based number of the part starting at offset.
func partNumber(offset, partSize int64) int {
	return int(offset/partSize) + 1
}

// newUploadID returns 16 random hex characters, as the SDK's 16-character upload ID.
func newUploadID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", clierr.New(clierr.Internal, "could not make a random upload ID")
	}
	return hex.EncodeToString(b), nil
}
