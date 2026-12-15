package cldurl

import (
	"net/url"
	"strconv"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/sign"
)

// DefaultAPIHost is the API address a download URL uses when Download.APIHost is empty.
const DefaultAPIHost = "https://api.cloudinary.com"

// Download names one stored original for PrivateDownloadURL and the credentials that sign it.
type Download struct {
	// APIHost is the API base address (upload_prefix); a trailing slash is dropped; "" is
	// DefaultAPIHost.
	APIHost string
	// CloudName, APIKey and APISecret are the credentials of the cloud holding the asset.
	CloudName, APIKey, APISecret string
	// Algorithm signs the URL; "" is SHA-1. Read a signature_algorithm option with
	// sign.ParseAlgorithm.
	Algorithm sign.Algorithm
	// PublicID names the asset. Format is the extension it is served with; "" sends none (a raw
	// file keeps its extension in the public ID).
	PublicID, Format string
	// ResourceType is image, video or raw; "" is image.
	ResourceType string
	// Type is the delivery type; "" sends none (the service's default, upload).
	Type string
	// ExpiresAt is when the URL stops working, in Unix seconds; 0 sends none.
	ExpiresAt int64
	// Timestamp is the signing time, in Unix seconds.
	Timestamp int64
	// Attachment asks for a Content-Disposition attachment; false sends none.
	Attachment bool
}

// PrivateDownloadURL is the Python SDK's utils.private_download_url (cloudinary 1.47.0): the
// signed Admin API address <host>/v1_1/<cloud>/<resource_type>/download, which serves an asset's
// stored original byte for byte, whatever its delivery type. The query is timestamp, public_id,
// format, type, attachment and expires_at (each left out when empty), signed with the API secret
// as sign_request does (signature version 2), then signature and api_key, each value escaped as
// urlencode does (spaces as +). The secret is never part of the address, but the signature
// authenticates it: callers treat the whole URL as a secret.
func PrivateDownloadURL(d Download) string {
	host := strings.TrimRight(d.APIHost, "/")
	if host == "" {
		host = DefaultAPIHost
	}
	rt := d.ResourceType
	if rt == "" {
		rt = "image"
	}
	params := make([]sign.Param, 0, 8)
	add := func(k, v string) {
		if v != "" {
			params = append(params, sign.Param{Key: k, Value: v})
		}
	}
	add("timestamp", strconv.FormatInt(d.Timestamp, 10))
	add("public_id", d.PublicID)
	add("format", d.Format)
	add("type", d.Type)
	if d.Attachment {
		add("attachment", "1")
	}
	if d.ExpiresAt != 0 {
		add("expires_at", strconv.FormatInt(d.ExpiresAt, 10))
	}
	alg := d.Algorithm
	if alg == "" {
		alg = sign.SHA1
	}
	sig := sign.Sign(params, d.APISecret, alg, sign.DefaultVersion)
	params = append(params, sign.Param{Key: "signature", Value: sig}, sign.Param{Key: "api_key", Value: d.APIKey})

	var b strings.Builder
	b.WriteString(host + "/v1_1/" + d.CloudName + "/" + rt + "/download?")
	for i, p := range params {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(url.QueryEscape(p.Key) + "=" + url.QueryEscape(p.Value))
	}
	return b.String()
}
