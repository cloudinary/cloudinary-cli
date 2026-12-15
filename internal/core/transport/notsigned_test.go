package transport

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"io"
	"mime"
	"mime/multipart"
	"strings"
	"testing"
)

// multipartFields returns a recorded multipart body's field names and values, in order.
func multipartFields(t *testing.T, r recorded) [][2]string {
	t.Helper()
	_, params, err := mime.ParseMediaType(r.header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	mr := multipart.NewReader(bytes.NewReader(r.body), params["boundary"])
	var out [][2]string
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		v, _ := io.ReadAll(p)
		out = append(out, [2]string{p.FormName(), string(v)})
	}
}

// A signed request leaves the NotSigned keys out of the signature but still sends them, and a
// "file" field is sent after api_key, as the Python SDK does.
func TestSignedNotSignedAndFileLast(t *testing.T) {
	t.Parallel()
	d := &fakeDoer{t: t, replies: []reply{ok(`{}`)}}
	c, _ := newTestClient(d)
	_, err := c.Do(context.Background(), Request{
		Method: "POST", Path: "/v1_1/democloud/image/tags", Encoding: EncodingMultipart, Auth: AuthSigned, Write: true,
		NotSigned: []string{"notification_url", "batch_id"},
		Body: []Pair{
			{Key: "timestamp", Value: "1700000000"}, {Key: "file", Value: "https://example.com/a.jpg"}, {Key: "tag", Value: "t1"},
			{Key: "command", Value: "add"}, {Key: "notification_url", Value: "https://example.com/n"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	fields := multipartFields(t, d.calls[0])
	var names []string
	for _, f := range fields {
		names = append(names, f[0])
	}
	if got, want := strings.Join(names, ","), "timestamp,tag,command,notification_url,signature,api_key,file"; got != want {
		t.Errorf("fields %s, want %s", got, want)
	}
	sum := sha1.Sum([]byte("command=add&tag=t1&timestamp=1700000000" + testSecret))
	for _, f := range fields {
		if f[0] == "signature" && f[1] != hex.EncodeToString(sum[:]) {
			t.Errorf("signature %s covers a NotSigned key", f[1])
		}
	}
	assertNoSecret(t, string(d.calls[0].body))
}
