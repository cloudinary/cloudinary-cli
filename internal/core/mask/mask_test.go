package mask

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
)

const (
	secret1 = "PLANTEDsecretVALUE0001"
	secret2 = "PLANTEDsecretVALUE0002"
	fakeURL = "cloudinary://123456789012345:" + secret1 + "@democloud"
)

func TestRegistryMask(t *testing.T) {
	tests := []struct {
		name    string
		secrets []string
		in      string
		want    string
	}{
		{"no secrets, plain text", nil, "hello world\n", "hello world\n"},
		{"secret alone", []string{secret1}, secret1, "****"},
		{"inside a longer string", []string{secret1}, "key=" + secret1 + "xyz", "key=****xyz"},
		{"several occurrences", []string{secret1}, secret1 + " and " + secret1, "**** and ****"},
		{"back to back occurrences", []string{secret1}, secret1 + secret1, "********"},
		{"several secrets", []string{secret1, secret2}, "a " + secret2 + " b " + secret1, "a **** b ****"},
		{"prefix of another, short added first", []string{"PLANTEDsecret", secret1}, "x" + secret1 + "y PLANTEDsecret", "x****y ****"},
		{"prefix of another, long added first", []string{secret1, "PLANTEDsecret"}, "x" + secret1 + "y", "x****y"},
		{"substring of another", []string{"secretVALUE", secret1}, secret1 + " secretVALUE", "**** ****"},
		{"overlapping, neither contains the other", []string{"PLANTEDsecretVAL", "secretVALUE0001"}, "<" + secret1 + ">", "<****>"},
		{"self-overlapping occurrences", []string{"abaaba"}, "abaabaaba!", "****!"},
		{"empty secret ignored", []string{""}, "abc", "abc"},
		{"whitespace secret ignored", []string{"  \t\n"}, "a  \t\n b", "a  \t\n b"},
		{"duplicate secret", []string{secret1, secret1}, secret1, "****"},
		{"url plain", nil, fakeURL, "cloudinary://****@democloud"},
		{"url in json", nil, `{"url":"` + fakeURL + `","n":1}`, `{"url":"cloudinary://****@democloud","n":1}`},
		{"url with no credentials", nil, "cloudinary://democloud", "cloudinary://democloud"},
		// An "@" later in the same token is read as the end of the credential part: masking a
		// path is accepted rather than risking a leak.
		{"url with no credentials then @ later", nil, "cloudinary://democloud/x@y", "cloudinary://****@y"},
		{"url secret with a slash", nil, "cloudinary://123:sec/retLONGvalue@cloud", "cloudinary://****@cloud"},
		{"url secret with an @", nil, "cloudinary://123:p@ssWORDxyz@cloud", "cloudinary://****@cloud"},
		{"url secret with @ and /", nil, "x cloudinary://1:a/b@c/d@e@cloud/path y", "x cloudinary://****@cloud/path y"},
		{"url upper-case scheme", nil, "CLOUDINARY://123:secretVALUE@cloud", "CLOUDINARY://****@cloud"},
		// The documentation placeholder, exactly, is not a credential and is kept; anything
		// else in its place is masked.
		{"url placeholder kept", nil, "Set CLOUDINARY_URL=cloudinary://<api_key>:<api_secret>@<cloud_name>.",
			"Set CLOUDINARY_URL=cloudinary://<api_key>:<api_secret>@<cloud_name>."},
		{"url placeholder in JSON kept", nil, `{"fix":"cloudinary:\/\/<api_key>:<api_secret>@<cloud_name>"}`,
			`{"fix":"cloudinary:\/\/<api_key>:<api_secret>@<cloud_name>"}`},
		{"url placeholder key with a real secret", nil, "cloudinary://<api_key>:realsecret@cloud", "cloudinary://****@cloud"},
		{"url placeholder with a suffix", nil, "cloudinary://<api_key>:<api_secret>x@cloud", "cloudinary://****@cloud"},
		{"url placeholder with a prefix", nil, "cloudinary://x<api_key>:<api_secret>@cloud", "cloudinary://****@cloud"},
		{"url placeholder in another case", nil, "cloudinary://<API_KEY>:<API_SECRET>@cloud", "cloudinary://****@cloud"},
		{"url placeholder then a second @", nil, "cloudinary://<api_key>:<api_secret>@x@cloud", "cloudinary://****@cloud"},
		{"url placeholder with a real secret in the key", nil, "cloudinary://1:s@<api_key>:<api_secret>@cloud", "cloudinary://****@cloud"},
		{"registered secret equal to a placeholder word", []string{"<api_secret>"},
			"cloudinary://<api_key>:<api_secret>@<cloud_name>", "cloudinary://<api_key>:****@<cloud_name>"},
		{"registered secret equal to the placeholder", []string{"<api_key>:<api_secret>"},
			"cloudinary://<api_key>:<api_secret>@<cloud_name>", "cloudinary://****@<cloud_name>"},
		{"url mixed-case scheme", nil, "Cloudinary://123:secretVALUE@cloud", "Cloudinary://****@cloud"},
		{"url JSON-escaped slashes", nil, `{"u":"cloudinary:\/\/123:sec\/ret@cloud"}`, `{"u":"cloudinary:\/\/****@cloud"}`},
		{"url escaped twice", nil, `"m":"cloudinary:\\/\\/1:sec\\/retVAL@cloud"`, `"m":"cloudinary:\\/\\/****@cloud"`},
		{"url upper-case and escaped", nil, `CLOUDINARY:\/\/123:p@ss@cloud`, `CLOUDINARY:\/\/****@cloud`},
		{"url token ends at a quote", nil, `"cloudinary://democloud" and 'me@example'`, `"cloudinary://democloud" and 'me@example'`},
		{"url token ends at a single quote", nil, `'cloudinary://k:secretVAL@cloud' x@y`, `'cloudinary://****@cloud' x@y`},
		{"url token ends at a backquote", nil, "`cloudinary://democloud` me@example", "`cloudinary://democloud` me@example"},
		{"url credential stops at a tab", nil, "cloudinary://democloud\tme@example", "cloudinary://democloud\tme@example"},
		{"url with no @ untouched", nil, "CLOUDINARY://democloud/path", "CLOUDINARY://democloud/path"},
		{"url credential stops at whitespace", nil, "cloudinary://democloud and me@example", "cloudinary://democloud and me@example"},
		{"url whose secret is registered", []string{secret1}, fakeURL, "cloudinary://****@democloud"},
		{"url whose key is registered", []string{"123456789012345"}, fakeURL + " 123456789012345", "cloudinary://****@democloud ****"},
		{"two urls", nil, fakeURL + " " + fakeURL, "cloudinary://****@democloud cloudinary://****@democloud"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewRegistry()
			for _, s := range tt.secrets {
				r.Add(s)
			}
			if got := r.Mask(tt.in); got != tt.want {
				t.Errorf("Mask(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestNilRegistry(t *testing.T) {
	var r *Registry
	r.Add(secret1) // must not panic
	if got := r.Mask("x " + fakeURL); got != "x cloudinary://****@democloud" {
		t.Errorf("nil registry Mask = %q", got)
	}
	var out bytes.Buffer
	w := NewWriter(&out, nil)
	mustWrite(t, w, "a "+secret1+" "+fakeURL+"\n")
	if got, want := out.String(), "a "+secret1+" cloudinary://****@democloud\n"; got != want {
		t.Errorf("nil registry writer = %q, want %q", got, want)
	}
}

func TestZeroRegistry(t *testing.T) {
	var r Registry
	r.Add(secret1)
	if got := r.Mask(secret1); got != "****" {
		t.Errorf("zero Registry Mask = %q", got)
	}
}

func mustWrite(t *testing.T, w *Writer, s string) {
	t.Helper()
	n, err := w.Write([]byte(s))
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if n != len(s) {
		t.Fatalf("Write returned %d, want %d", n, len(s))
	}
}

// writeSplit writes text through a fresh Writer in the given chunk sizes, flushes, and
// returns the output.
func writeSplit(t *testing.T, r *Registry, text string, cuts []int) string {
	t.Helper()
	var out bytes.Buffer
	w := NewWriter(&out, r)
	prev := 0
	for _, c := range cuts {
		mustWrite(t, w, text[prev:c])
		prev = c
	}
	mustWrite(t, w, text[prev:])
	if err := w.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	return out.String()
}

func TestSplitWrites(t *testing.T) {
	r := NewRegistry()
	r.Add(secret1)
	texts := map[string]string{
		"secret":      "line one\ntoken=" + secret1 + " tail\nlast " + secret1,
		"url":         "config: " + fakeURL + "\nnext line\n",
		"url in json": `{"u":"cloudinary://1:` + secret2 + `@c"}` + "\n",
	}
	for name, text := range texts {
		want := r.Mask(text)
		t.Run(name+"/two writes", func(t *testing.T) {
			for cut := 1; cut < len(text); cut++ {
				got := writeSplit(t, r, text, []int{cut})
				if got != want {
					t.Fatalf("cut at %d: got %q, want %q", cut, got, want)
				}
			}
		})
		t.Run(name+"/byte by byte", func(t *testing.T) {
			cuts := make([]int, 0, len(text))
			for i := 1; i < len(text); i++ {
				cuts = append(cuts, i)
			}
			got := writeSplit(t, r, text, cuts)
			if got != want {
				t.Fatalf("got %q, want %q", got, want)
			}
			for _, leak := range []string{secret1, secret2} {
				if strings.Contains(got, leak) {
					t.Fatalf("secret leaked: %q", got)
				}
			}
		})
	}
}

func TestBufferingAndFlush(t *testing.T) {
	var out bytes.Buffer
	r := NewRegistry()
	r.Add(secret1)
	w := NewWriter(&out, r)

	if err := w.Flush(); err != nil || out.Len() != 0 {
		t.Fatalf("Flush on empty buffer: err=%v, out=%q", err, out.String())
	}
	mustWrite(t, w, "partial "+secret1[:5])
	if out.Len() != 0 {
		t.Fatalf("emitted before newline: %q", out.String())
	}
	mustWrite(t, w, secret1[5:]+" done\nnext")
	if got, want := out.String(), "partial **** done\n"; got != want {
		t.Fatalf("after newline: got %q, want %q", got, want)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), "partial **** done\nnext"; got != want {
		t.Fatalf("after Flush: got %q, want %q", got, want)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), "partial **** done\nnext"; got != want {
		t.Fatalf("after double Flush: got %q, want %q", got, want)
	}
	mustWrite(t, w, "more "+secret1+"\n")
	if got, want := out.String(), "partial **** done\nnextmore ****\n"; got != want {
		t.Fatalf("write after Flush: got %q, want %q", got, want)
	}
}

func TestNULSeparatedOutputComesOutAtFlush(t *testing.T) {
	var out bytes.Buffer
	w := NewWriter(&out, nil)
	mustWrite(t, w, "id1\x00id2\x00")
	if out.Len() != 0 {
		t.Fatalf("emitted before Flush: %q", out.String())
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "id1\x00id2\x00" {
		t.Fatalf("got %q", got)
	}
}

func TestSecretAddedAfterWriterCreated(t *testing.T) {
	var out bytes.Buffer
	r := NewRegistry()
	w := NewWriter(&out, r)
	mustWrite(t, w, "before "+secret1[:4])
	r.Add(secret1)
	mustWrite(t, w, secret1[4:]+"\n")
	if got, want := out.String(), "before ****\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestBinarySafe(t *testing.T) {
	r := NewRegistry()
	r.Add(secret1)
	in := []byte{0x00, 0xff, 0xfe, 'a', 0x00, 0xc3, 0x28, '\n', 0x80}
	in = append(in, []byte(secret1)...)
	in = append(in, 0x00, 0xed, 0xa0, 0x80, '\n', 0x00)
	want := []byte{0x00, 0xff, 0xfe, 'a', 0x00, 0xc3, 0x28, '\n', 0x80}
	want = append(want, Replacement...)
	want = append(want, 0x00, 0xed, 0xa0, 0x80, '\n', 0x00)

	var out bytes.Buffer
	w := NewWriter(&out, r)
	n, err := w.Write(in)
	if err != nil || n != len(in) {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Bytes(), want) {
		t.Fatalf("got %q, want %q", out.Bytes(), want)
	}
}

type failWriter struct{ err error }

func (f failWriter) Write([]byte) (int, error) { return 0, f.err }

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return len(p) / 2, nil }

func TestUnderlyingErrors(t *testing.T) {
	boom := errors.New("boom")
	w := NewWriter(failWriter{boom}, nil)
	if n, err := w.Write([]byte("no newline")); err != nil || n != 10 {
		t.Fatalf("buffered Write = %d, %v", n, err)
	}
	if _, err := w.Write([]byte("x\n")); !errors.Is(err, boom) {
		t.Fatalf("Write error = %v, want %v", err, boom)
	}
	if _, err := w.Write([]byte("tail")); err != nil {
		t.Fatal(err)
	}
	if err := w.Flush(); !errors.Is(err, boom) {
		t.Fatalf("Flush error = %v, want %v", err, boom)
	}

	sw := NewWriter(shortWriter{}, nil)
	if _, err := sw.Write([]byte("abcd\n")); err == nil {
		t.Fatal("short write: want an error")
	}
}

func TestConcurrentWrites(t *testing.T) {
	var out bytes.Buffer
	r := NewRegistry()
	r.Add(secret1)
	r.Add(secret2)
	w := NewWriter(&out, r)

	const goroutines, lines = 8, 200
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range lines {
				s := secret1
				if i%2 == 1 {
					s = secret2
				}
				line := fmt.Sprintf("g%d-l%d %s %s\n", g, i, s, fakeURL)
				if _, err := w.Write([]byte(line)); err != nil {
					t.Error(err)
					return
				}
				if i%50 == 0 {
					if err := w.Flush(); err != nil {
						t.Error(err)
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}

	got := out.String()
	for _, leak := range []string{secret1, secret2} {
		if strings.Contains(got, leak) {
			t.Fatalf("secret leaked in concurrent output")
		}
	}
	seen := make(map[string]bool)
	for _, l := range strings.Split(strings.TrimSuffix(got, "\n"), "\n") {
		seen[l] = true
	}
	for g := range goroutines {
		for i := range lines {
			want := fmt.Sprintf("g%d-l%d **** cloudinary://****@democloud", g, i)
			if !seen[want] {
				t.Fatalf("missing line %q", want)
			}
		}
	}
	if len(seen) != goroutines*lines {
		t.Fatalf("got %d distinct lines, want %d", len(seen), goroutines*lines)
	}
}

func TestURLSecret(t *testing.T) {
	cases := []struct {
		in, want string
		ok       bool
	}{
		{"cloudinary://123456789012345:fakeSECRETvalue@democloud", "fakeSECRETvalue", true},
		{"cloudinary://key:sec:ret@cloud", "sec:ret", true},
		{"cloudinary://key:secret@cloud?x=1", "secret", true},
		{"cloudinary://key:@cloud", "", false},
		{"cloudinary://keyonly@cloud", "", false},
		{"cloudinary://democloud", "", false},
		{"cloudinary://key:secret", "", false},
		{"CLOUDINARY://key:secretVALUE@cloud", "secretVALUE", true},
		{"cloudinary://123:p@ssWORDxyz@cloud", "p@ssWORDxyz", true},
		{"cloudinary://123:sec/retLONGvalue@cloud", "sec/retLONGvalue", true},
		{"cloudinary://key:secret@cloud other@x", "secret", true},
		{"cloudinary://democloud other@x", "", false},
		{"https://key:secret@cloud", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		got, ok := URLSecret(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("URLSecret(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}
