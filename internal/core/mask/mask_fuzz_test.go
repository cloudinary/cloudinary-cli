package mask

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
)

// FuzzMaskNeverLeaks checks the masking Writer: for any secret of 8 or more bytes,
// any text around it and any way of splitting that text into writes,
//
//   - the output is exactly Registry.Mask of the whole text computed in one piece, so how the
//     text is split into writes never changes the result;
//   - the secret does not appear in the output;
//   - when the text around the secret holds no other occurrence of it (overlapping ones
//     included) and no cloudinary:// scheme as the cloudinary:// rule reads it (in any case,
//     or escaped as cloudinary:\/\/), the output is exactly before + "****" + after, so
//     every other byte is kept, in order.
//
// splits gives the length of each write, one byte per write; what is left is written last.
func FuzzMaskNeverLeaks(f *testing.F) {
	f.Add("PLANTEDsecretVALUE0001", "key=", "\n", []byte{3, 7, 1})
	f.Add("PLANTEDsecretVALUE0001", "line one\nkey=", " tail\nmore", []byte{0, 0, 40, 2})
	f.Add("aaaaaaaa", "a", "aa", []byte{1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1})
	f.Add("abaabaab", "abaab", "aab!", []byte{5, 5})
	f.Add("SECRETxx", "SECRETxxSECRETxx", "SECRET", []byte{9})
	f.Add("12345678", "cloudinary://123:", "@democloud\n", []byte{13, 4, 4})
	f.Add("abc:defg", "cloudinary://key:", "@cloud and cloudinary://democloud", []byte{})
	f.Add("p@ssWORD", "CLOUDINARY:\\/\\/key:", "@cloud x@y", []byte{4})
	f.Add("\xff\xfe\x00binary", "\x00", "\xff", []byte{2, 2, 2})
	f.Add("**secret", "", "secret", []byte{1})
	f.Add("short", "a", "b", []byte{1})
	f.Add("<api_secret>", "cloudinary://<api_key>:", "@<cloud_name>", []byte{14, 9})
	f.Add("realSECRET01", "cloudinary://<api_key>:<api_secret>@x ", " cloudinary://<api_key>:<api_secret>@y", []byte{})
	f.Add("        ", "x", "y", []byte{1})

	f.Fuzz(func(t *testing.T, secret, before, after string, splits []byte) {
		// Shorter secrets are out of scope; whitespace-only secrets are ignored by Add, and
		// secrets holding a newline are documented as not guaranteed.
		if len(secret) < 8 || strings.TrimSpace(secret) == "" || strings.Contains(secret, "\n") {
			return
		}
		whole := before + secret + after

		reg := NewRegistry()
		reg.Add(secret)
		var out bytes.Buffer
		w := NewWriter(&out, reg)
		rest := []byte(whole)
		for _, s := range splits {
			n := min(int(s), len(rest))
			if got, err := w.Write(rest[:n]); err != nil || got != n {
				t.Fatalf("Write(%q) = %d, %v; want %d, nil", rest[:n], got, err, n)
			}
			rest = rest[n:]
		}
		if got, err := w.Write(rest); err != nil || got != len(rest) {
			t.Fatalf("Write(%q) = %d, %v; want %d, nil", rest, got, err, len(rest))
		}
		if err := w.Flush(); err != nil {
			t.Fatalf("Flush: %v", err)
		}
		got := out.String()

		if want := reg.Mask(whole); got != want {
			t.Fatalf("split writes of %q gave %q; masking it in one piece gives %q", whole, got, want)
		}
		// The output is original bytes with some runs replaced by "****". A secret without '*'
		// can only reappear inside one run of original bytes, which would be a real leak. A
		// secret holding '*' can be formed by the replacement itself plus original bytes
		// (secret "**secret", input "**secret"+"secret" gives "****secret"), which is not.
		if !strings.Contains(secret, "*") && strings.Contains(got, secret) {
			t.Fatalf("secret %q leaked: input %q, output %q", secret, whole, got)
		}
		if occurrences(whole, secret) == 1 && !hasScheme(whole) {
			if want := before + Replacement + after; got != want {
				t.Fatalf("input %q gave %q; want %q", whole, got, want)
			}
		}
	})
}

// occurrences counts the occurrences of sub in s, overlapping ones included.
func occurrences(s, sub string) int {
	n := 0
	for off := 0; ; off++ {
		i := strings.Index(s[off:], sub)
		if i < 0 {
			return n
		}
		n++
		off += i
	}
}

// schemePattern is the scheme as the cloudinary:// rule matches it (the package doc): any
// case, with any number of backslashes before each "/".
var schemePattern = regexp.MustCompile(`(?i)cloudinary:(?:\\*/){2}`)

// hasScheme reports whether s holds the cloudinary:// scheme as the cloudinary:// rule matches
// it, so the rule may mask more than the secret.
func hasScheme(s string) bool {
	return schemePattern.MatchString(s)
}
