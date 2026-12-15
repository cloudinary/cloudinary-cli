package compat

import (
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// This file serves the old bulk commands (upload_dir, sync): their -o KEY VALUE and -O KEY VALUE
// options, merged over the command's own defaults, become the body of the old SDK's
// uploader.upload exactly as `cld uploader upload FILE key=value` builds it.

// OldOptions merges defaults with -o and -O pairs the way the old upload_dir and sync did,
// {**defaults, **group_params(-o, typed -O)}, and returns the upload parameters the old SDK's
// uploader.upload sent for them, in wire form and in order (see OldUploadOptions).
func OldOptions(defaults []transport.Pair, raw, parsed [][2]string) ([]transport.Pair, error) {
	params, _, err := OldUploadOptions(defaults, raw, parsed)
	return params, err
}

// OldUploadOptions is OldOptions, and also returns the resource type the upload goes to: the
// merged resource_type option, "auto" when there is none (as the old CLI's upload did).
//
// The merge: defaults first, in order; then the -o pairs with their values as given; then the
// -O pairs typed as the old parse_option_value did (true and false, then JSON, else the string;
// an integer 0 as the string "0"). A key given more than once among -o and -O collects its values
// in a list, in order; a key from -o or -O replaces a default's value and keeps its place.
//
// The merged options then go through the port of build_upload_params and call_api: only upload
// parameters are kept (resource_type, cloud_name, timeout and unknown keys are not sent), tags
// and allowed_formats are joined with commas, context and metadata are key=value|..., the
// transformation is built from transformation, raw_transformation and the other URL options,
// booleans are "1" and "0", lists are sent as name[] values, None, "" and other falsy values are
// dropped. Timestamp, signature and api_key are left to the transport. Values the old SDK could
// not send, and options that changed how it connected (api_key, api_secret, ...), are USAGE.
// Secret-looking names are marked (transport.MarkSecrets).
//
// A default's Value is a string, a bool, an integer, a float, a json.Number, a []string or nil
// (Python's None: it is dropped unless -o or -O replaces it).
func OldUploadOptions(defaults []transport.Pair, raw, parsed [][2]string) (params []transport.Pair, resourceType string, err error) {
	m, ok := Lookup(Uploader, "upload")
	if !ok {
		return nil, "", clierr.New(clierr.Internal, "The old uploader upload method is missing.")
	}
	o := newDict()
	for _, p := range defaults {
		v, err := defaultValue(p.Value)
		if err != nil {
			return nil, "", clierr.New(clierr.Internal, fmt.Sprintf("Default upload option %s: %v.", p.Key, err))
		}
		o.Set(p.Key, v)
	}
	g := groupParams(kvs(raw), kvs(parsed))
	for _, k := range g.keys {
		o.Set(k, g.vals[k])
	}
	if !o.Has("resource_type") {
		o.Set("resource_type", "auto")
	}

	c := &call{m: m, a: map[string]any{}, o: o}
	if err := c.checkReserved(uploaderReserved); err != nil {
		return nil, "", err
	}
	rt, ok := o.Get("resource_type", nil).(string)
	if ok {
		if err := transport.CheckPathValueFor("-o resource_type", rt); err != nil {
			return nil, "", err // it goes into the upload's address
		}
	}
	if !ok || !segmentOK(rt) {
		return nil, "", usageErr(fmt.Sprintf("The resource_type %s is not one the Upload API accepts.", pyDumps(o.Get("resource_type", nil), true)),
			"Pass -o resource_type with image, video, raw or auto.")
	}
	built, err := c.buildUploadParams(o)
	if err != nil {
		return nil, "", err
	}
	// The timestamp is the transport's to add when it signs.
	built.Pop("timestamp", nil)
	body, err := c.uploadBody(built, !truthy(o.Get("unsigned", nil)))
	if err != nil {
		return nil, "", err
	}
	transport.MarkSecrets(body)
	return body, rt, nil
}

// kvs converts [key, value] pairs to KV.
func kvs(pairs [][2]string) []KV {
	out := make([]KV, len(pairs))
	for i, p := range pairs {
		out[i] = KV{Key: p[0], Value: p[1]}
	}
	return out
}

// defaultValue converts a Go default value to this package's Python values.
func defaultValue(v any) (any, error) {
	switch x := v.(type) {
	case nil, string, bool:
		return x, nil
	case int:
		return pyInt(strconv.Itoa(x)), nil
	case int64:
		return pyInt(strconv.FormatInt(x, 10)), nil
	case float64:
		return x, nil
	case json.Number:
		return numberValue(string(x))
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out, nil
	}
	return nil, fmt.Errorf("a %T value is not supported", v)
}
