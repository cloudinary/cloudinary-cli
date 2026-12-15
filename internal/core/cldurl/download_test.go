package cldurl

import (
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/sign"
)

// The expected values were computed with the Python SDK (cloudinary 1.47.0) and dummy
// credentials, CLOUDINARY_URL=cloudinary://key:secret@demo, with utils.now patched to return
// "1700000000":
//
//	utils.private_download_url("folder/a b&c", "jpg", resource_type="image", type="private", expires_at=1700003600)
//	utils.private_download_url("doc.pdf", None, resource_type="raw", type="authenticated", expires_at=1700000100)
//	utils.private_download_url("v", "mp4", resource_type="video", type="upload", expires_at=1700003600, upload_prefix="http://127.0.0.1:9999")
//	(signature_algorithm="sha256") utils.private_download_url("x", "png", resource_type="image", type="upload", expires_at=1700003600)
func TestPrivateDownloadURLMatchesTheSDK(t *testing.T) {
	base := Download{CloudName: "demo", APIKey: "key", APISecret: "secret", Timestamp: 1700000000}
	cases := []struct {
		name string
		edit func(d *Download)
		want string
	}{
		{"private in a folder", func(d *Download) {
			d.PublicID, d.Format, d.ResourceType, d.Type, d.ExpiresAt = "folder/a b&c", "jpg", "image", "private", 1700003600
		}, "https://api.cloudinary.com/v1_1/demo/image/download?timestamp=1700000000&public_id=folder%2Fa+b%26c&format=jpg&type=private&expires_at=1700003600&signature=0b1f19a7d7a4b82c1797b8c9498850871e6cf6a7&api_key=key"},
		{"raw with no format", func(d *Download) {
			d.PublicID, d.ResourceType, d.Type, d.ExpiresAt = "doc.pdf", "raw", "authenticated", 1700000100
		}, "https://api.cloudinary.com/v1_1/demo/raw/download?timestamp=1700000000&public_id=doc.pdf&type=authenticated&expires_at=1700000100&signature=c080d0803e0115b04a53d6db5ae7e3f3c4914e3f&api_key=key"},
		{"upload prefix", func(d *Download) {
			d.APIHost = "http://127.0.0.1:9999/"
			d.PublicID, d.Format, d.ResourceType, d.Type, d.ExpiresAt = "v", "mp4", "video", "upload", 1700003600
		}, "http://127.0.0.1:9999/v1_1/demo/video/download?timestamp=1700000000&public_id=v&format=mp4&type=upload&expires_at=1700003600&signature=1610c22df60cb64dca359ca64816b6656b054247&api_key=key"},
		{"sha256", func(d *Download) {
			d.Algorithm = sign.SHA256
			d.PublicID, d.Format, d.Type, d.ExpiresAt = "x", "png", "upload", 1700003600
		}, "https://api.cloudinary.com/v1_1/demo/image/download?timestamp=1700000000&public_id=x&format=png&type=upload&expires_at=1700003600&signature=2c1528f23fc32b7396266a282193b975ac52aa1415be83b0158992399f5698d6&api_key=key"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := base
			c.edit(&d)
			if got := PrivateDownloadURL(d); got != c.want {
				t.Errorf("got  %s\nwant %s", got, c.want)
			}
		})
	}
}

// The token URL clone builds for a token-restricted asset: what the old CLI meant to build with
// cloudinary_url(..., auth_token={"duration": 3600}, secure=True, sign_url=True), with the auth
// token key "00112233445566778899aabbccddeeff" configured and time.time patched to 1700000000.
// An expiration of now + duration gives the same token as the duration with no start time.
func TestTokenURLMatchesTheSDK(t *testing.T) {
	secure := true
	cfg := Config{CloudName: "demo", APISecret: "secret", Secure: &secure,
		AuthToken: map[string]any{"key": "00112233445566778899aabbccddeeff"}}
	got, err := Build(cfg, "folder/tok.jpg", Options{
		"type": "authenticated", "resource_type": "image", "secure": true, "sign_url": true,
		"auth_token": map[string]any{"expiration": int64(1700003600)},
	})
	want := "https://res.cloudinary.com/demo/image/authenticated/v1/folder/tok.jpg?__cld_token__=exp=1700003600~hmac=8015e9afc0c20262b3042d3f06091ff6ee475279acaa9c7135c2ecabc57fbef6"
	if err != nil || got != want {
		t.Errorf("got %s (%v)\nwant %s", got, err, want)
	}
}

// The cases of the sync branch, also checked against the SDK, with another dummy key pair.
// The wanted addresses were produced by the Python SDK 1.47.0 (utils.private_download_url,
// with utils.now fixed at 1700000000) for CLOUDINARY_URL=cloudinary://123456789012345:
// abcdefghijklmnopqrstuvwxyz1@demo, a dummy key pair.
func TestPrivateDownloadURLMatchesSDK(t *testing.T) {
	base := Download{CloudName: "demo", APIKey: "123456789012345", APISecret: "abcdefghijklmnopqrstuvwxyz1", Timestamp: 1700000000}
	with := func(f func(*Download)) Download { d := base; f(&d); return d }
	cases := []struct {
		name string
		d    Download
		want string
	}{
		{"image, no type", with(func(d *Download) { d.PublicID, d.Format = "products/shoe", "jpg" }),
			"https://api.cloudinary.com/v1_1/demo/image/download?timestamp=1700000000&public_id=products%2Fshoe&format=jpg&signature=5ec62dc224f32a825cbb6a1389e4f9f3a7698f02&api_key=123456789012345"},
		{"raw, no format", with(func(d *Download) { d.PublicID, d.ResourceType, d.Type = "notes.txt", "raw", "upload" }),
			"https://api.cloudinary.com/v1_1/demo/raw/download?timestamp=1700000000&public_id=notes.txt&type=upload&signature=ba00f0f9bb2b827122a09ae827522c59cc123efa&api_key=123456789012345"},
		{"escaping and ampersand", with(func(d *Download) {
			d.PublicID, d.Format, d.Type, d.ResourceType = "a b/c&d=e+f~g", "png", "authenticated", "image"
		}),
			"https://api.cloudinary.com/v1_1/demo/image/download?timestamp=1700000000&public_id=a+b%2Fc%26d%3De%2Bf~g&format=png&type=authenticated&signature=cb9d91033d58698189245c4492fb8c6575158ac3&api_key=123456789012345"},
		{"attachment and expiry", with(func(d *Download) {
			d.PublicID, d.Format, d.ResourceType, d.Type, d.Attachment, d.ExpiresAt = "café/x", "mp4", "video", "private", true, 1700003600
		}),
			"https://api.cloudinary.com/v1_1/demo/video/download?timestamp=1700000000&public_id=caf%C3%A9%2Fx&format=mp4&type=private&attachment=1&expires_at=1700003600&signature=24c40539a676e1b9e0b2844152fd24ded7b566e9&api_key=123456789012345"},
		{"sha256 and another host", with(func(d *Download) {
			d.PublicID, d.Format, d.Algorithm, d.APIHost = "s", "gif", sign.SHA256, "https://api-eu.cloudinary.com/"
		}),
			"https://api-eu.cloudinary.com/v1_1/demo/image/download?timestamp=1700000000&public_id=s&format=gif&signature=be0007f272973607b23ecee69135e90b4b862bed7fd709049bcd1fafda72fd36&api_key=123456789012345"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := PrivateDownloadURL(c.d)
			if got != c.want {
				t.Errorf("got  %s\nwant %s", got, c.want)
			}
			if strings.Contains(got, c.d.APISecret) {
				t.Error("the address holds the API secret")
			}
		})
	}
}
