package compat

import (
	"regexp"
)

// The Upload API methods, ported from cloudinary/uploader.py (cloudinary-python 1.47.0) with
// the old CLI's override of upload (core/overrides.py: resource_type defaults to auto).

// dataURIRE is the data: branch of the SDK's REMOTE_URL_RE.
var dataURIRE = regexp.MustCompile(`^data:([\w-]+/[\w-]+(\+[\w-]+)?)?(;[\w-]+=[\w-]+)*;base64,([a-zA-Z0-9/+\n=]+)$`)

// nonSignable is _NON_SIGNABLE_NOTIFICATION_PARAMS.
var nonSignable = []string{"notification_url", "batch_id"}

// uploadLargeChunk is UPLOAD_LARGE_CHUNK_SIZE.
const uploadLargeChunk = 20000000

// cliUpload is the old CLI's upload: resource_type auto unless given, then uploader.upload.
func (c *call) cliUpload(file any) (reqs, error) {
	if !c.o.Has("resource_type") {
		c.o.Set("resource_type", "auto")
	}
	p, err := c.buildUploadParams(c.o)
	if err != nil {
		return nil, err
	}
	return c.uploadRequest("upload", p, filePart{set: true, value: file}, nil)
}

func upUpload(c *call) (reqs, error) { return c.cliUpload(c.arg("file")) }

func upUnsignedUpload(c *call) (reqs, error) {
	for _, k := range []string{"upload_preset", "unsigned"} {
		if c.o.Has(k) {
			return nil, c.pyError("upload() got multiple values for keyword argument '" + k + "'")
		}
	}
	o := dictOf("upload_preset", c.arg("upload_preset"), "unsigned", true)
	update(o, c.o)
	c.o = o
	return c.cliUpload(c.arg("file"))
}

func upUploadLarge(c *call) (reqs, error) {
	file := c.arg("file")
	if s, ok := file.(string); ok && remoteURL(s) {
		return c.cliUpload(file) // upload_large calls the module's upload, which the old CLI replaced
	}
	path, ok := file.(string)
	if !ok {
		return nil, c.pyError("the file must be a path or an address, not " + typeName(file))
	}
	chunk := int64(uploadLargeChunk)
	if v := c.o.Get("chunk_size", nil); v != nil {
		n, ok := v.(pyInt)
		var parsed int64
		if ok {
			for _, ch := range string(n) {
				if ch < '0' || ch > '9' || parsed > 1<<40 {
					ok = false
					break
				}
				parsed = parsed*10 + int64(ch-'0')
			}
		}
		if !ok || parsed <= 0 {
			return nil, usageErr("chunk_size must be a positive whole number of bytes.",
				"Give it typed, for example chunk_size=20000000, or leave it out.")
		}
		chunk = parsed
	}
	for _, k := range []string{"file", "http_headers"} {
		if c.o.Has(k) {
			return nil, c.pyError("upload_large_part() got multiple values for argument '" + k + "'")
		}
	}
	name := path
	if fn := c.o.Get("filename", nil); fn != nil {
		s, ok := fn.(string)
		if !ok {
			return nil, c.pyError("filename must be a string")
		}
		name = s
	}
	p, err := c.buildUploadParams(c.o)
	if err != nil {
		return nil, err
	}
	if !c.o.Has("resource_type") {
		c.o.Set("resource_type", "raw")
	}
	// The part's file is the tuple (name, data): the name is sent whatever it is.
	if name == "" {
		name = path
	}
	r, err := c.uploadRequest("upload", p, filePart{set: true, value: path, name: name}, nil)
	if err != nil {
		return nil, err
	}
	c.large, c.chunk, c.largePath = true, chunk, path
	return r, nil
}

func upDestroy(c *call) (reqs, error) {
	p := dictOf("timestamp", c.now, "type", c.o.Get("type", nil), "invalidate", c.o.Get("invalidate", nil),
		"public_id", c.arg("public_id"), "notification_url", c.o.Get("notification_url", nil),
		"batch_id", c.o.Get("batch_id", nil))
	return c.uploadRequest("destroy", p, filePart{}, nil)
}

func upRename(c *call) (reqs, error) {
	o := c.o
	p := dictOf("timestamp", c.now, "type", o.Get("type", nil), "overwrite", o.Get("overwrite", nil),
		"invalidate", o.Get("invalidate", nil), "from_public_id", c.arg("from_public_id"),
		"to_public_id", c.arg("to_public_id"), "to_type", o.Get("to_type", nil), "context", o.Get("context", nil),
		"metadata", o.Get("metadata", nil), "notification_url", o.Get("notification_url", nil),
		"batch_id", o.Get("batch_id", nil))
	return c.uploadRequest("rename", p, filePart{}, nil)
}

func upUpdateMetadata(c *call) (reqs, error) {
	md, err := c.encodeContext(c.arg("metadata"))
	if err != nil {
		return nil, err
	}
	o := c.o
	p := dictOf("timestamp", c.now, "metadata", md, "public_ids", buildArray(c.arg("public_ids")),
		"type", o.Get("type", nil), "clear_invalid", o.Get("clear_invalid", nil),
		"notification_url", o.Get("notification_url", nil), "batch_id", o.Get("batch_id", nil))
	return c.uploadRequest("metadata", p, filePart{}, nonSignable)
}

func upExplicit(c *call) (reqs, error) {
	p, err := c.buildUploadParams(c.o)
	if err != nil {
		return nil, err
	}
	p.Set("public_id", c.arg("public_id"))
	return c.uploadRequest("explicit", p, filePart{}, nil)
}

func upCreateArchive(c *call) (reqs, error) {
	p, err := c.archiveParams(c.o)
	if err != nil {
		return nil, err
	}
	if tf := c.o.Get("target_format", nil); tf != nil {
		p.Set("target_format", tf)
	}
	return c.uploadRequest("generate_archive", p, filePart{}, nil)
}

func upCreateZip(c *call) (reqs, error) {
	if c.o.Has("target_format") {
		return nil, c.pyError("create_archive() got multiple values for keyword argument 'target_format'")
	}
	o := dictOf("target_format", "zip")
	update(o, c.o)
	c.o = o
	return upCreateArchive(c)
}

func upMultiSprite(action string) func(*call) (reqs, error) {
	return func(c *call) (reqs, error) {
		p, err := c.multiSpriteParams(c.arg("tag"), c.arg("urls"), c.o)
		if err != nil {
			return nil, err
		}
		return c.uploadRequest(action, p, filePart{}, nil)
	}
}

func upExplode(c *call) (reqs, error) {
	t, err := c.transformation(c.o)
	if err != nil {
		return nil, err
	}
	o := c.o
	p := dictOf("timestamp", c.now, "public_id", c.arg("public_id"), "format", o.Get("format", nil),
		"type", o.Get("type", nil), "notification_url", o.Get("notification_url", nil),
		"batch_id", o.Get("batch_id", nil), "transformation", t)
	return c.uploadRequest("explode", p, filePart{}, nil)
}

// tagsAPI is call_tags_api(tag, command, public_ids, **options).
func (c *call) tagsAPI(tag any, command string, publicIDs any) (reqs, error) {
	for _, k := range []string{"tag", "command", "public_ids"} {
		if c.o.Has(k) {
			return nil, c.pyError("call_tags_api() got multiple values for argument '" + k + "'")
		}
	}
	p := dictOf("timestamp", c.now, "tag", tag, "public_ids", buildArray(publicIDs), "command", command,
		"type", c.o.Get("type", nil), "notification_url", c.o.Get("notification_url", nil),
		"batch_id", c.o.Get("batch_id", nil))
	return c.uploadRequest("tags", p, filePart{}, nonSignable)
}

// contextAPI is call_context_api(context, command, public_ids, **options).
func (c *call) contextAPI(context any, command string, publicIDs any) (reqs, error) {
	for _, k := range []string{"context", "command", "public_ids"} {
		if c.o.Has(k) {
			return nil, c.pyError("call_context_api() got multiple values for argument '" + k + "'")
		}
	}
	ctx, err := c.encodeContext(context)
	if err != nil {
		return nil, err
	}
	p := dictOf("timestamp", c.now, "context", ctx, "public_ids", buildArray(publicIDs), "command", command,
		"type", c.o.Get("type", nil), "notification_url", c.o.Get("notification_url", nil),
		"batch_id", c.o.Get("batch_id", nil))
	return c.uploadRequest("context", p, filePart{}, nonSignable)
}

func upAddTag(c *call) (reqs, error) {
	command := "add"
	if truthy(c.o.Pop("exclusive", nil)) {
		command = "set_exclusive"
	}
	return c.tagsAPI(c.arg("tag"), command, c.arg("public_ids"))
}

func upRemoveTag(c *call) (reqs, error) {
	return c.tagsAPI(c.arg("tag"), "remove", c.arg("public_ids"))
}

func upReplaceTag(c *call) (reqs, error) {
	return c.tagsAPI(c.arg("tag"), "replace", c.arg("public_ids"))
}

func upRemoveAllTags(c *call) (reqs, error) {
	return c.tagsAPI(nil, "remove_all", c.arg("public_ids"))
}

func upAddContext(c *call) (reqs, error) {
	return c.contextAPI(c.arg("context"), "add", c.arg("public_ids"))
}

func upRemoveAllContext(c *call) (reqs, error) {
	return c.contextAPI(nil, "remove_all", c.arg("public_ids"))
}

// textParams is TEXT_PARAMS.
var textParams = []string{"public_id", "font_family", "font_size", "font_color", "text_align", "font_weight",
	"font_style", "background", "opacity", "text_decoration"}

func upText(c *call) (reqs, error) {
	p := dictOf("timestamp", c.now, "text", c.arg("text"))
	for _, k := range textParams {
		p.Set(k, c.o.Get(k, nil))
	}
	return c.uploadRequest("text", p, filePart{}, nil)
}

func upCreateSlideshow(c *call) (reqs, error) {
	c.o.Set("resource_type", c.o.Get("resource_type", "video"))
	o := c.o
	p := newDict()
	for _, k := range []string{"notification_url", "batch_id", "public_id", "overwrite", "upload_preset"} {
		p.Set(k, o.Get(k, nil))
	}
	t, err := c.buildEager(o.Get("transformation", nil))
	if err != nil {
		return nil, err
	}
	mt, err := c.buildEager(o.Get("manifest_transformation", nil))
	if err != nil {
		return nil, err
	}
	mj, _ := and(o.Get("manifest_json", nil), func(v any) (any, error) { return jsonEncode(v), nil })
	tags, err := and(o.Get("tags", nil), func(v any) (any, error) { return c.encodeList(buildArray(v)) })
	if err != nil {
		return nil, err
	}
	update(p, dictOf("timestamp", c.now, "transformation", t, "manifest_transformation", mt,
		"manifest_json", mj, "tags", tags))
	return c.uploadRequest("create_slideshow", p, filePart{}, nil)
}

// upLocalURL stands for download_generated_sprite and download_multi, which signed a download
// URL locally. Build has no secret to sign with, so they stay unmapped.
func upLocalURL(c *call) (reqs, error) {
	return nil, unmapped(c.m)
}
