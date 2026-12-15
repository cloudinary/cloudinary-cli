package upload

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/private"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// session is the saved state of an upload in parts. It holds
// no credential, timestamp or signature.
type session struct {
	File          string    `json:"file"`
	Size          int64     `json:"size"`
	ModTime       time.Time `json:"mod_time"`
	ParamsHash    string    `json:"params_hash"`
	UploadID      string    `json:"upload_id"`
	PartSize      int64     `json:"part_size"`
	BytesAccepted int64     `json:"bytes_accepted"`
	// PublicID is the public ID learned from the first accepted part, when params named none.
	PublicID string `json:"public_id,omitempty"`
}

// store saves and loads sessions in one directory; a zero dir disables it.
type store struct {
	dir string
}

// path is the session file for the file at abs.
func (s store) path(abs string) string {
	sum := sha256.Sum256([]byte(abs))
	return filepath.Join(s.dir, hex.EncodeToString(sum[:])+".json")
}

// load returns the saved session for abs, or nil when there is none or it cannot be read.
func (s store) load(abs string) *session {
	if s.dir == "" {
		return nil
	}
	data, err := os.ReadFile(s.path(abs))
	if err != nil {
		return nil
	}
	var sess session
	if json.Unmarshal(data, &sess) != nil {
		s.remove(abs)
		return nil
	}
	return &sess
}

// save writes sess atomically (a temporary file in the same directory, then a rename), mode
// 0600, creating the directory with mode 0700.
func (s store) save(sess *session) error {
	if s.dir == "" {
		return nil
	}
	if err := private.MkdirAll(s.dir); err != nil {
		return err
	}
	data, err := json.Marshal(sess)
	if err != nil {
		return err
	}
	tmp, err := private.CreateTemp(s.dir, ".session-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = tmp.Close()
			_ = os.Remove(name)
		}
	}()
	if err := private.Restrict(tmp); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, s.path(sess.File)); err != nil {
		return err
	}
	ok = true
	return nil
}

// remove deletes the session for abs, if any.
func (s store) remove(abs string) {
	if s.dir != "" {
		_ = os.Remove(s.path(abs))
	}
}

// matches reports whether sess continues an upload of the same file, with the same parameters
// and part size, at a part boundary short of the end.
func (sess *session) matches(want *session) bool {
	return sess.File == want.File && sess.Size == want.Size && sess.ModTime.Equal(want.ModTime) &&
		sess.ParamsHash == want.ParamsHash && sess.PartSize == want.PartSize &&
		sess.UploadID != "" && sess.BytesAccepted > 0 && sess.BytesAccepted < sess.Size &&
		sess.BytesAccepted%sess.PartSize == 0
}

// paramsHash identifies an upload's parameters: the cloud, the resource type and every
// parameter but timestamp, signature and api_key, in order. Its hex digest is all that is saved.
func paramsHash(cloud, resourceType string, params Params) string {
	h := sha256.New()
	enc := json.NewEncoder(h)
	_ = enc.Encode([]string{cloud, resourceType})
	for _, p := range params {
		switch p.Key {
		case "timestamp", "signature", "api_key", "file":
			continue
		}
		if err := enc.Encode([]any{p.Key, p.Value}); err != nil {
			_ = enc.Encode([]any{p.Key, "?"})
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// hasParam reports whether params name key with a non-empty value.
func hasParam(params []transport.Pair, key string) bool {
	for _, p := range params {
		if p.Key == key && p.Value != nil && p.Value != "" {
			return true
		}
	}
	return false
}
