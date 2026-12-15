// Package mask hides secrets in everything the CLI writes.
//
// The CLI wraps stdout and stderr in a [Writer]. Both writers share one [Registry] of secret
// values (API secrets, tokens, values of flags or variables declared secret). Every occurrence
// of a registered value is replaced with [Replacement], and so is the credential part of any
// cloudinary://key:secret@cloud string, registered or not.
//
// # The cloudinary:// rule
//
// The credential part is matched by the pattern
//
//	(?i)cloudinary:(?:\\*/){2}([^\s"'`]+)@
//
// The scheme is matched in any case (CLOUDINARY://, Cloudinary://) and also escaped, with
// any number of backslashes before each "/": the JSON-escaped form cloudinary:\/\/, and
// that form quoted again (cloudinary:\\/\\/, by JSON or Go quoting). The credential part is
// everything after "://" up to the LAST "@" in the same token, where a token ends at whitespace or
// a quote character (", ' or
// `). So a secret that itself holds "/" or "@" is masked whole:
// cloudinary://123456789012345:abc@democloud becomes cloudinary://****@democloud, and
// cloudinary://123:p@ssword@cloud becomes cloudinary://****@cloud. Masking a little too
// much is accepted rather than risking a leak: in cloudinary://democloud/x@y, "democloud/x"
// is masked too. Text with no "@" after the scheme in the same token, such as
// cloudinary://democloud, is left alone.
//
// One credential part is left alone: exactly [Placeholder], the documentation form
// <api_key>:<api_secret> that fixes print (cloudinary://<api_key>:<api_secret>@<cloud_name>).
// The match is case-sensitive and covers the whole credential part, so anything else in it
// (<api_key>:realsecret, <api_key>:<api_secret>x, a second "@") is masked as usual. A
// registered secret is masked wherever it appears, placeholder or not.
//
// # How masking is applied
//
// Masking works on the original text: every byte covered by an occurrence of a registered
// secret or by a URL credential part is marked, and each run of overlapping marked ranges is
// replaced by a single [Replacement]. So when one secret is a prefix, suffix or substring of
// another, or two occurrences overlap, no part of either leaks. Ranges that merely touch
// (a secret written twice back to back) give one [Replacement] each. All other bytes pass
// through unchanged and in order; the text need not be valid UTF-8.
//
// # Line buffering
//
// A [Writer] emits only complete lines, through the last newline seen, and holds the rest
// until more input arrives or [Writer.Flush] is called. A secret split across several writes
// is therefore still masked, as long as it lies within one line.
//
// Known limit: a registered secret that itself contains a newline can be split across two
// emitted chunks and is not guaranteed to be masked.
package mask

import (
	"bytes"
	"io"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Replacement is the text that replaces each masked value.
const Replacement = "****"

// Placeholder is the credential part of the documented address form, which the
// cloudinary:// rule leaves alone (see the package doc). It holds no credential.
const Placeholder = "<api_key>:<api_secret>"

// urlCredential matches a cloudinary:// URL with a credential part; group 1 is that part,
// up to the last "@" in the token (see the package doc).
var urlCredential = regexp.MustCompile(`(?i)cloudinary:(?:\\*/){2}([^\s"'` + "`" + `]+)@`)

// Registry holds the secret values to mask. One registry is shared by the stdout and stderr
// writers. It is safe for concurrent use, and a nil *Registry behaves as an empty one.
type Registry struct {
	mu      sync.RWMutex
	seen    map[string]struct{}
	secrets []string // longest first; replaced (never mutated) on Add
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{seen: make(map[string]struct{})}
}

// Add registers a secret value. Empty or whitespace-only values are ignored, and adding a
// value twice has no further effect. The value is stored as given, not trimmed.
func (r *Registry) Add(secret string) {
	if r == nil || strings.TrimSpace(secret) == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen == nil {
		r.seen = make(map[string]struct{})
	}
	if _, ok := r.seen[secret]; ok {
		return
	}
	r.seen[secret] = struct{}{}
	next := make([]string, len(r.secrets), len(r.secrets)+1)
	copy(next, r.secrets)
	next = append(next, secret)
	slices.SortStableFunc(next, func(a, b string) int { return len(b) - len(a) })
	r.secrets = next
}

// URLSecret returns the secret part of a cloudinary://key:secret@cloud URL: the text between
// the first ":" and the last "@" after the scheme, within the first token (up to whitespace
// or a quote character), as the cloudinary:// rule reads it. The scheme is matched in any
// case. ok is false when s does not start with "cloudinary://", has no "@" after it, or has
// no ":" or an empty secret before that "@".
func URLSecret(s string) (secret string, ok bool) {
	const scheme = "cloudinary://"
	if len(s) < len(scheme) || !strings.EqualFold(s[:len(scheme)], scheme) {
		return "", false
	}
	rest := s[len(scheme):]
	if end := strings.IndexAny(rest, " \t\n\f\r\"'`"); end >= 0 {
		rest = rest[:end]
	}
	at := strings.LastIndex(rest, "@")
	if at < 0 {
		return "", false
	}
	_, secret, ok = strings.Cut(rest[:at], ":")
	if !ok || secret == "" {
		return "", false
	}
	return secret, true
}

// Mask returns s with every registered secret and the credential part of every
// cloudinary:// URL replaced with [Replacement].
func (r *Registry) Mask(s string) string {
	return string(r.mask([]byte(s)))
}

// snapshot returns the current secrets, longest first. The slice must not be modified.
func (r *Registry) snapshot() []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.secrets
}

// span is a half-open byte range [start, end) to replace.
type span struct{ start, end int }

// mask returns b with all secret ranges replaced. It returns b itself when nothing matches.
func (r *Registry) mask(b []byte) []byte {
	var spans []span
	for _, s := range r.snapshot() {
		sb := []byte(s)
		for off := 0; off < len(b); {
			i := bytes.Index(b[off:], sb)
			if i < 0 {
				break
			}
			spans = append(spans, span{off + i, off + i + len(sb)})
			off += i + 1 // find overlapping occurrences too
		}
	}
	for _, m := range urlCredential.FindAllSubmatchIndex(b, -1) {
		if string(b[m[2]:m[3]]) == Placeholder {
			continue // the documentation form, not a credential
		}
		spans = append(spans, span{m[2], m[3]})
	}
	if len(spans) == 0 {
		return b
	}
	slices.SortFunc(spans, func(a, c span) int {
		if a.start != c.start {
			return a.start - c.start
		}
		return c.end - a.end
	})
	out := make([]byte, 0, len(b))
	pos := 0
	for i := 0; i < len(spans); {
		start, end := spans[i].start, spans[i].end
		for i++; i < len(spans) && spans[i].start < end; i++ {
			end = max(end, spans[i].end)
		}
		out = append(out, b[pos:start]...)
		out = append(out, Replacement...)
		pos = end
	}
	return append(out, b[pos:]...)
}

// Writer masks everything written through it before it reaches the underlying writer. It
// emits complete lines only and holds the unterminated tail until more input or [Writer.Flush].
// It is safe for concurrent use.
type Writer struct {
	mu  sync.Mutex
	w   io.Writer
	r   *Registry
	buf []byte
}

// NewWriter returns a Writer that masks with r and writes to w. The registry is read at
// masking time, so secrets added later are masked in later output. A nil r behaves as an
// empty registry; the cloudinary:// rule still applies.
func NewWriter(w io.Writer, r *Registry) *Writer {
	return &Writer{w: w, r: r}
}

// Write buffers p and writes, masked, every complete line held so far. It returns len(p)
// and nil on success, or the underlying writer's error. On an error the lines it tried to
// write are dropped from the buffer, so they are not written twice.
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	i := bytes.LastIndexByte(w.buf, '\n')
	if i < 0 {
		return len(p), nil
	}
	err := w.emit(i + 1)
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

// Flush masks and writes everything held, including a tail with no newline. On an empty
// buffer it writes nothing and returns nil. Writing after Flush keeps working.
func (w *Writer) Flush() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) == 0 {
		return nil
	}
	return w.emit(len(w.buf))
}

// emit masks and writes the first n bytes of the buffer and keeps the rest. The caller
// holds w.mu.
func (w *Writer) emit(n int) error {
	// out may alias w.buf when nothing was masked, so the buffer is compacted only after the
	// write (io.Writer implementations must not retain p).
	out := w.r.mask(w.buf[:n])
	written, err := w.w.Write(out)
	rest := copy(w.buf, w.buf[n:])
	w.buf = w.buf[:rest]
	if err != nil {
		return err
	}
	if written < len(out) {
		return io.ErrShortWrite
	}
	return nil
}
