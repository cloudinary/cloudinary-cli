package compat

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/cldurl"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
)

// This file ports the parameter helpers of the Python SDK (cloudinary 1.47.0, utils.py and
// api.py) that the old methods call. Where the SDK raises (a TypeError on a value of the wrong
// type, a ValueError), the port returns a USAGE error instead of sending anything.

// pyError is the USAGE error standing for an exception the SDK raised for c's method.
func (c *call) pyError(message string) error {
	return usageErr(fmt.Sprintf("cld %s %s: %s", c.m.Family, c.m.Name, message),
		fmt.Sprintf("Check the values given to %s (strings where the API expects strings, JSON objects where it expects objects); run cld %s -ls to see its parameters.", c.m.Name, c.m.Family))
}

// strItems checks that every item of list is a string, as str.join needs.
func (c *call) strItems(list []any) ([]string, error) {
	out := make([]string, len(list))
	for i, v := range list {
		s, ok := v.(string)
		if !ok {
			return nil, c.pyError(fmt.Sprintf("sequence item %d: expected str instance, %s found", i, typeName(v)))
		}
		out[i] = s
	}
	return out, nil
}

// str is str(v), failing for a list or a dict.
func (c *call) str(v any) (string, error) {
	s, ok := pyStr(v)
	if !ok {
		return "", c.pyError(fmt.Sprintf("a %s value is not supported here", typeName(v)))
	}
	return s, nil
}

// only is api.only(source, *keys): the keys of source that are set, in the order of keys. On a
// string or a list Python tests membership, so a key found there makes the lookup fail.
func (c *call) only(source any, keys ...string) (*Dict, error) {
	out := newDict()
	switch s := source.(type) {
	case *Dict:
		for _, k := range keys {
			if s.Has(k) {
				out.Set(k, s.Get(k, nil))
			}
		}
		return out, nil
	case string:
		for _, k := range keys {
			if strings.Contains(s, k) {
				return nil, c.pyError("string indices must be integers, not 'str' (a JSON object was expected)")
			}
		}
		return out, nil
	case []any:
		for _, k := range keys {
			for _, item := range s {
				if item == any(k) {
					return nil, c.pyError("list indices must be integers or slices, not str (a JSON object was expected)")
				}
			}
		}
		return out, nil
	}
	return nil, c.pyError(fmt.Sprintf("argument of type '%s' is not iterable (a JSON object was expected)", typeName(source)))
}

// update is dict.update.
func update(d, from *Dict) {
	for _, k := range from.keys {
		d.Set(k, from.vals[k])
	}
}

// and is Python's `v and f(v)`: v itself when it is falsy.
func and(v any, f func(any) (any, error)) (any, error) {
	if !truthy(v) {
		return v, nil
	}
	return f(v)
}

// encodeList is encode_list: a list is joined with commas (its items must be strings).
func (c *call) encodeList(v any) (any, error) {
	list, ok := v.([]any)
	if !ok {
		return v, nil
	}
	items, err := c.strItems(list)
	if err != nil {
		return nil, err
	}
	return strings.Join(items, ","), nil
}

// encodeDoubleArray is encode_double_array.
func (c *call) encodeDoubleArray(v any) (string, error) {
	array := buildArray(v)
	if len(array) > 0 {
		if _, nested := array[0].([]any); nested {
			outer := make([]string, len(array))
			for i, inner := range array {
				items := buildArray(inner)
				parts := make([]string, len(items))
				for j, item := range items {
					s, err := c.str(item)
					if err != nil {
						return "", err
					}
					parts[j] = s
				}
				outer[i] = strings.Join(parts, ",")
			}
			return strings.Join(outer, "|"), nil
		}
	}
	parts := make([]string, len(array))
	for i, item := range array {
		s, err := c.str(item)
		if err != nil {
			return "", err
		}
		parts[i] = s
	}
	return strings.Join(parts, ","), nil
}

// jsonEncode is json_encode: a string or None as it is, anything else as compact JSON.
func jsonEncode(v any) any {
	switch v.(type) {
	case string, nil:
		return v
	}
	return pyDumps(v, true)
}

// encodeContext is encode_context: a dict as key=value pairs joined with "|", "=" and "|" in
// values escaped and lists written as JSON; anything else as it is.
func (c *call) encodeContext(v any) (any, error) {
	d, ok := v.(*Dict)
	if !ok {
		return v, nil
	}
	parts := make([]string, 0, d.Len())
	for _, k := range d.keys {
		val := d.vals[k]
		var s string
		if list, isList := val.([]any); isList {
			s = pyDumps(list, true)
		} else {
			var err error
			if s, err = c.str(val); err != nil {
				return nil, err
			}
		}
		s = strings.ReplaceAll(s, "=", `\=`)
		s = strings.ReplaceAll(s, "|", `\|`)
		parts = append(parts, k+"="+s)
	}
	return strings.Join(parts, "|"), nil
}

// buildCustomHeaders is build_custom_headers.
func (c *call) buildCustomHeaders(v any) (any, error) {
	switch x := v.(type) {
	case nil:
		return nil, nil
	case []any:
		items, err := c.strItems(x)
		if err != nil {
			return nil, err
		}
		return strings.Join(items, "\n"), nil
	case *Dict:
		lines := make([]string, 0, x.Len())
		for _, k := range x.keys {
			s, ok := x.vals[k].(string)
			if !ok {
				return nil, c.pyError(fmt.Sprintf("can only concatenate str (not \"%s\") to str", typeName(x.vals[k])))
			}
			lines = append(lines, k+": "+s)
		}
		return strings.Join(lines, "\n"), nil
	}
	return v, nil
}

// buildListOfDicts is build_list_of_dicts.
func (c *call) buildListOfDicts(v any) ([]any, error) {
	if v == nil {
		return []any{}, nil
	}
	if s, ok := v.(string); ok {
		parsed, ok := parseJSON(s)
		if !ok {
			return nil, c.pyError("the value is not valid JSON")
		}
		v = parsed
	}
	if d, ok := v.(*Dict); ok {
		v = []any{d}
	}
	list, ok := v.([]any)
	if !ok {
		return nil, c.pyError("Expected a list of dicts")
	}
	list = slices.Clone(list)
	for i, item := range list {
		if s, ok := item.(string); ok {
			parsed, ok := parseJSON(s)
			if !ok {
				return nil, c.pyError("an item is not valid JSON")
			}
			list[i] = parsed
		}
		if _, ok := list[i].(*Dict); !ok {
			return nil, c.pyError("Expected a list of dicts")
		}
	}
	return list, nil
}

// urlOnlyOptions are the options cloudinary_url reads outside generate_transformation_string.
var urlOnlyOptions = []string{
	"type", "use_fetch_format", "resource_type", "force_version", "version", "format", "shorten",
	"sign_url", "api_secret", "url_suffix", "use_root_path", "auth_token", "long_url_signature",
	"signature_algorithm", "secure", "cname", "private_cdn", "secure_distribution", "cdn_subdomain",
	"secure_cdn_subdomain", "cloud_name", "source",
}

// transformation is generate_transformation_string(**opts)[0]. The CLI's port of that function
// lives in cldurl and is reached through cldurl.Build: the options that only shape the URL are
// left out, the URL is built for a fixed source, and the transformation is read back from it.
func (c *call) transformation(opts *Dict) (string, error) {
	o := cldurl.Options{}
	for _, k := range opts.keys {
		if !slices.Contains(urlOnlyOptions, k) {
			o[k] = urlValue(opts.vals[k])
		}
	}
	o["type"], o["resource_type"] = "upload", "image"
	u, err := cldurl.Build(cldurl.Config{CloudName: "c"}, "s", o)
	if err != nil {
		return "", err
	}
	const marker = "/c/image/upload/"
	i := strings.Index(u, marker)
	if i < 0 {
		return "", clierr.New(clierr.Internal, "unexpected delivery URL while building a transformation")
	}
	rest := u[i+len(marker):]
	switch {
	case rest == "s":
		return "", nil
	case strings.HasSuffix(rest, "/s"):
		return strings.TrimSuffix(rest, "/s"), nil
	}
	return "", clierr.New(clierr.Internal, "unexpected delivery URL while building a transformation")
}

// urlValue converts a value of this package to the values cldurl.Options holds.
func urlValue(v any) any {
	switch x := v.(type) {
	case pyInt:
		return json.Number(x)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = urlValue(e)
		}
		return out
	case *Dict:
		m := make(map[string]any, x.Len())
		for _, k := range x.keys {
			m[k] = urlValue(x.vals[k])
		}
		return m
	}
	return v
}

// transformationOf is generate_transformation_string(**v): v must be a dict.
func (c *call) transformationOf(v any) (string, error) {
	d, ok := v.(*Dict)
	if !ok {
		return "", c.pyError(fmt.Sprintf("argument after ** must be a mapping, not %s", typeName(v)))
	}
	return c.transformation(d)
}

// transformationString is api.transformation_string: a string as it is, else a dict's
// transformation.
func (c *call) transformationString(v any) (string, error) {
	if s, ok := v.(string); ok {
		return s, nil
	}
	return c.transformationOf(v)
}

// buildSingleEager is build_single_eager: a string as it is; a dict as its transformation,
// followed by "/" and its format when it has one.
func (c *call) buildSingleEager(v any) (string, error) {
	if s, ok := v.(string); ok {
		return s, nil
	}
	t, err := c.transformationOf(v)
	if err != nil || t == "" {
		return t, err
	}
	f := v.(*Dict).Get("format", nil)
	if f == nil {
		return t, nil
	}
	fs, ok := f.(string)
	if !ok {
		return "", c.pyError(fmt.Sprintf("can only concatenate str (not \"%s\") to str", typeName(f)))
	}
	return t + "/" + fs, nil
}

// buildEager is build_eager: None stays None; otherwise each item's build_single_eager joined
// with "|".
func (c *call) buildEager(v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	items := buildArray(v)
	parts := make([]string, len(items))
	for i, item := range items {
		s, err := c.buildSingleEager(item)
		if err != nil {
			return nil, err
		}
		parts[i] = s
	}
	return strings.Join(parts, "|"), nil
}

// responsiveBreakpoints is generate_responsive_breakpoints_string.
func (c *call) responsiveBreakpoints(v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	items := buildArray(v)
	out := make([]any, len(items))
	for i, item := range items {
		d, ok := item.(*Dict)
		if !ok {
			return nil, c.pyError(fmt.Sprintf("'%s' object has no attribute 'get' (responsive_breakpoints takes JSON objects)", typeName(item)))
		}
		d = d.Copy()
		if t := d.Get("transformation", nil); t != nil {
			s, err := c.transformationOf(t)
			if err != nil {
				return nil, err
			}
			d.Set("transformation", s)
		}
		out[i] = d
	}
	return pyDumps(out, false), nil
}

// simpleUploadParams is __SIMPLE_UPLOAD_PARAMS.
var simpleUploadParams = []string{
	"public_id", "public_id_prefix", "callback", "format", "type", "backup", "faces", "image_metadata",
	"media_metadata", "exif", "colors", "use_filename", "unique_filename", "display_name",
	"use_filename_as_display_name", "discard_original_filename", "filename_override", "invalidate",
	"notification_url", "eager_notification_url", "eager_async", "eval", "on_success", "proxy", "folder",
	"asset_folder", "use_asset_folder_as_public_id_prefix", "unique_display_name", "overwrite",
	"moderation", "raw_convert", "quality_override", "quality_analysis", "ocr", "categorization",
	"detection", "similarity_search", "visual_search", "background_removal", "upload_preset", "phash",
	"return_delete_token", "auto_tagging", "async", "cinemagraph_analysis", "accessibility_analysis",
	"auto_chaptering", "batch_id",
}

// buildUploadParams is build_upload_params. The account's default upload_preset is not read:
// the old CLI's configuration rarely set one (see the package documentation).
func (c *call) buildUploadParams(o *Dict) (*Dict, error) {
	p := newDict()
	for _, k := range simpleUploadParams {
		if o.Has(k) {
			p.Set(k, o.Get(k, nil))
		}
	}
	p.Set("upload_preset", p.Pop("upload_preset", nil))

	type step struct {
		key string
		f   func() (any, error)
	}
	steps := []step{
		{"timestamp", func() (any, error) { return c.now, nil }},
		{"transformation", func() (any, error) { return c.transformation(o) }},
		{"headers", func() (any, error) { return c.buildCustomHeaders(o.Get("headers", nil)) }},
		{"eager", func() (any, error) { return c.buildEager(o.Get("eager", nil)) }},
		{"tags", func() (any, error) {
			return and(o.Get("tags", nil), func(v any) (any, error) { return c.encodeList(buildArray(v)) })
		}},
		{"allowed_formats", func() (any, error) {
			return and(o.Get("allowed_formats", nil), func(v any) (any, error) { return c.encodeList(buildArray(v)) })
		}},
		{"face_coordinates", func() (any, error) { return c.encodeDoubleArray(o.Get("face_coordinates", nil)) }},
		{"custom_coordinates", func() (any, error) { return c.encodeDoubleArray(o.Get("custom_coordinates", nil)) }},
		{"regions", func() (any, error) { return jsonEncode(o.Get("regions", nil)), nil }},
		{"context", func() (any, error) { return c.encodeContext(o.Get("context", nil)) }},
		{"auto_tagging", func() (any, error) {
			return and(o.Get("auto_tagging", nil), func(v any) (any, error) { return c.str(v) })
		}},
		{"responsive_breakpoints", func() (any, error) { return c.responsiveBreakpoints(o.Get("responsive_breakpoints", nil)) }},
		{"access_control", func() (any, error) {
			return and(o.Get("access_control", nil), func(v any) (any, error) {
				l, err := c.buildListOfDicts(v)
				if err != nil {
					return nil, err
				}
				return jsonEncode(l), nil
			})
		}},
		{"metadata", func() (any, error) { return c.encodeContext(o.Get("metadata", nil)) }},
		{"auto_transcription", func() (any, error) { return jsonEncode(o.Get("auto_transcription", nil)), nil }},
	}
	// Added in __SERIALIZED_UPLOAD_PARAMS order; a key already there (auto_tagging) keeps its
	// place.
	for _, s := range steps {
		v, err := s.f()
		if err != nil {
			return nil, err
		}
		p.Set(s.key, v)
	}
	return p, nil
}

// cleanupParams is cleanup_params: None and "" are dropped, booleans become "1" and "0".
func cleanupParams(p *Dict) *Dict {
	out := newDict()
	for _, k := range p.keys {
		v := p.vals[k]
		if v == nil || v == any("") {
			continue
		}
		if b, ok := v.(bool); ok {
			if b {
				v = "1"
			} else {
				v = "0"
			}
		}
		out.Set(k, v)
	}
	return out
}

// archiveParams is archive_params.
func (c *call) archiveParams(o *Dict) (*Dict, error) {
	ts := o.Get("timestamp", nil)
	if ts == nil {
		ts = c.now
	}
	arr := func(k string) (any, error) {
		return and(o.Get(k, nil), func(v any) (any, error) { return buildArray(v), nil })
	}
	p := newDict()
	for _, k := range []string{"allow_missing", "async", "batch_id", "expires_at", "flatten_folders",
		"flatten_transformations", "keep_derived", "mode", "notification_url", "phash"} {
		p.Set(k, o.Get(k, nil))
	}
	for _, k := range []string{"prefixes", "public_ids", "fully_qualified_public_ids"} {
		v, _ := arr(k)
		p.Set(k, v)
	}
	p.Set("skip_transformation_name", o.Get("skip_transformation_name", nil))
	tags, _ := arr("tags")
	p.Set("tags", tags)
	for _, k := range []string{"target_format", "target_asset_folder", "target_public_id"} {
		p.Set(k, o.Get(k, nil))
	}
	targetTags, _ := arr("target_tags")
	p.Set("target_tags", targetTags)
	p.Set("timestamp", ts)
	eager, err := c.buildEager(o.Get("transformations", nil))
	if err != nil {
		return nil, err
	}
	p.Set("transformations", eager)
	p.Set("type", o.Get("type", nil))
	p.Set("use_original_filename", o.Get("use_original_filename", nil))
	return p, nil
}

// multiSpriteParams is build_multi_and_sprite_params(tag=tag, urls=urls, **o).
func (c *call) multiSpriteParams(tag, urls any, o *Dict) (*Dict, error) {
	if truthy(tag) == truthy(urls) {
		return nil, c.pyError("Either 'tag' or 'urls' parameter has to be set but not both")
	}
	if o.Has("fetch_format") {
		return nil, c.pyError("generate_transformation_string() got multiple values for keyword argument 'fetch_format'")
	}
	all := dictOf("tag", tag, "urls", urls)
	update(all, o)
	all.Set("fetch_format", o.Get("format", nil))
	t, err := c.transformation(all)
	if err != nil {
		return nil, err
	}
	return dictOf(
		"mode", o.Get("mode", nil),
		"timestamp", c.now,
		"async", o.Get("async", nil),
		"batch_id", o.Get("batch_id", nil),
		"notification_url", o.Get("notification_url", nil),
		"tag", tag,
		"urls", urls,
		"public_id", o.Get("public_id", nil),
		"transformation", t,
	), nil
}
