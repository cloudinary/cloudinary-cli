package compat

import (
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// The Admin API methods, ported from cloudinary/api.py (cloudinary-python 1.47.0). Each
// function receives the bound named parameters (c.arg) and **options (c.o) and returns the
// request the SDK function sent. Option pops (resource_type, type, ...) happen before the
// request is built, as in the SDK, so they are not checked as reserved options.

type reqs = []transport.Request

func (c *call) jsonGet(uri []any, params any) (reqs, error) {
	return c.admin("get", jsonV1, "", uri, params)
}

func (c *call) jsonCall(method string, uri []any, params any) (reqs, error) {
	return c.admin(method, jsonV1, "", uri, params)
}

func (c *call) metadataAPI(method string, uri []any, params any) (reqs, error) {
	return c.jsonCall(method, append([]any{"metadata_fields"}, uri...), params)
}

func (c *call) metadataRulesAPI(method string, uri []any, params any) (reqs, error) {
	return c.jsonCall(method, append([]any{"metadata_rules"}, uri...), params)
}

func (c *call) notificationsAPI(method string, uri []any, params any) (reqs, error) {
	return c.admin(method, jsonV2, "notifications", uri, params)
}

// resourcesParams is __resources_params.
func (c *call) resourcesParams() (*Dict, error) {
	p, err := c.only(c.o, "tags", "context", "metadata", "moderations")
	if err != nil {
		return nil, err
	}
	if f := c.o.Get("fields", nil); truthy(f) {
		v, err := c.encodeList(buildArray(f))
		if err != nil {
			return nil, err
		}
		p.Set("fields", v)
	}
	return p, nil
}

// listResourcesParams is __list_resources_params.
func (c *call) listResourcesParams() (*Dict, error) {
	p, err := c.resourcesParams()
	if err != nil {
		return nil, err
	}
	more, _ := c.only(c.o, "next_cursor", "max_results", "direction")
	update(p, more)
	return p, nil
}

func (c *call) onlyOpts(keys ...string) *Dict {
	d, _ := c.only(c.o, keys...)
	return d
}

func admPing(c *call) (reqs, error) { return c.jsonGet([]any{"ping"}, newDict()) }

func admUsage(c *call) (reqs, error) {
	date := c.o.Pop("date", nil)
	uri := []any{"usage"}
	if truthy(date) {
		uri = append(uri, date)
	}
	return c.jsonGet(uri, newDict())
}

func admConfig(c *call) (reqs, error) {
	return c.jsonGet([]any{"config"}, c.onlyOpts("settings"))
}

func admResourceTypes(c *call) (reqs, error) { return c.jsonGet([]any{"resources"}, newDict()) }

func admResources(c *call) (reqs, error) {
	rt := c.o.Pop("resource_type", "image")
	typ := c.o.Pop("type", nil)
	uri := []any{"resources", rt}
	if truthy(typ) {
		uri = append(uri, typ)
	}
	switch rt {
	case "video":
		c.operation = "listVideos"
	case "raw":
		c.operation = "listRawFiles"
	}
	p, err := c.listResourcesParams()
	if err != nil {
		return nil, err
	}
	update(p, c.onlyOpts("prefix", "start_at"))
	return c.jsonGet(uri, p)
}

func admResourcesByTag(c *call) (reqs, error) {
	rt := c.o.Pop("resource_type", "image")
	p, err := c.listResourcesParams()
	if err != nil {
		return nil, err
	}
	return c.jsonGet([]any{"resources", rt, "tags", c.arg("tag")}, p)
}

func admResourcesByModeration(c *call) (reqs, error) {
	rt := c.o.Pop("resource_type", "image")
	p, err := c.listResourcesParams()
	if err != nil {
		return nil, err
	}
	return c.jsonGet([]any{"resources", rt, "moderations", c.arg("kind"), c.arg("status")}, p)
}

func admResourcesByIDs(c *call) (reqs, error) {
	rt := c.o.Pop("resource_type", "image")
	typ := c.o.Pop("type", "upload")
	p, err := c.resourcesParams()
	if err != nil {
		return nil, err
	}
	p.Set("public_ids", c.arg("public_ids"))
	return c.jsonGet([]any{"resources", rt, typ}, p)
}

func admResourcesByAssetFolder(c *call) (reqs, error) {
	p, err := c.listResourcesParams()
	if err != nil {
		return nil, err
	}
	p.Set("asset_folder", c.arg("asset_folder"))
	return c.jsonGet([]any{"resources", "by_asset_folder"}, p)
}

func admResourcesByAssetIDs(c *call) (reqs, error) {
	p, err := c.resourcesParams()
	if err != nil {
		return nil, err
	}
	p.Set("asset_ids", c.arg("asset_ids"))
	return c.jsonGet([]any{"resources", "by_asset_ids"}, p)
}

func admResourcesByContext(c *call) (reqs, error) {
	rt := c.o.Pop("resource_type", "image")
	p, err := c.listResourcesParams()
	if err != nil {
		return nil, err
	}
	p.Set("key", c.arg("key"))
	if v := c.arg("value"); v != nil {
		p.Set("value", v)
	}
	return c.jsonGet([]any{"resources", rt, "context"}, p)
}

func admVisualSearch(c *call) (reqs, error) {
	if truthy(c.arg("image_file")) {
		return nil, usageErr("cld admin visual_search with image_file is not supported.",
			"Upload the image first and pass image_asset_id, or pass image_url.")
	}
	p := dictOf("image_url", c.arg("image_url"), "image_asset_id", c.arg("image_asset_id"),
		"text", c.arg("text"), "image_file", nil)
	return c.admin("post", formV1, "", []any{"resources", "visual_search"}, p)
}

// assetDetailsParams is _prepare_asset_details_params.
func (c *call) assetDetailsParams() *Dict {
	return c.onlyOpts("exif", "faces", "colors", "image_metadata", "media_metadata", "cinemagraph_analysis",
		"pages", "phash", "coordinates", "max_results", "quality_analysis", "derived_next_cursor",
		"accessibility_analysis", "versions", "related", "related_next_cursor")
}

func admResource(c *call) (reqs, error) {
	rt := c.o.Pop("resource_type", "image")
	typ := c.o.Pop("type", "upload")
	return c.jsonGet([]any{"resources", rt, typ, c.arg("public_id")}, c.assetDetailsParams())
}

func admResourceByAssetID(c *call) (reqs, error) {
	return c.jsonGet([]any{"resources", c.arg("asset_id")}, c.assetDetailsParams())
}

func admUpdate(c *call) (reqs, error) {
	rt := c.o.Pop("resource_type", "image")
	typ := c.o.Pop("type", "upload")
	o := c.o
	p := c.onlyOpts("moderation_status", "raw_convert", "quality_override", "ocr", "categorization", "detection",
		"similarity_search", "background_removal", "notification_url", "batch_id")
	if o.Has("tags") {
		items, err := c.strItems(buildArray(o.Get("tags", nil)))
		if err != nil {
			return nil, err
		}
		p.Set("tags", joinComma(items))
	}
	for _, k := range []string{"face_coordinates", "custom_coordinates"} {
		if o.Has(k) {
			s, err := c.encodeDoubleArray(o.Get(k, nil))
			if err != nil {
				return nil, err
			}
			p.Set(k, s)
		}
	}
	if o.Has("regions") {
		p.Set("regions", jsonEncode(o.Get("regions", nil)))
	}
	for _, k := range []string{"context", "metadata"} {
		if o.Has(k) {
			v, err := c.encodeContext(o.Get(k, nil))
			if err != nil {
				return nil, err
			}
			p.Set(k, v)
		}
	}
	if o.Has("auto_tagging") {
		s, err := c.str(o.Get("auto_tagging", nil))
		if err != nil {
			return nil, err
		}
		p.Set("auto_tagging", s)
	}
	if o.Has("access_control") {
		l, err := c.buildListOfDicts(o.Get("access_control", nil))
		if err != nil {
			return nil, err
		}
		p.Set("access_control", jsonEncode(l))
	}
	for _, k := range []string{"asset_folder", "display_name", "unique_display_name", "clear_invalid"} {
		if o.Has(k) {
			p.Set(k, o.Get(k, nil))
		}
	}
	return c.jsonCall("post", []any{"resources", rt, typ, c.arg("public_id")}, p)
}

func joinComma(items []string) string {
	out := ""
	for i, s := range items {
		if i > 0 {
			out += ","
		}
		out += s
	}
	return out
}

// deleteResourceParams is __delete_resource_params(options, **params).
func (c *call) deleteResourceParams(extra ...any) (*Dict, error) {
	t, err := c.buildEager(c.o.Get("transformations", nil))
	if err != nil {
		return nil, err
	}
	p := dictOf("transformations", t)
	update(p, c.onlyOpts("keep_original", "next_cursor", "invalidate", "batch_id", "notification_url"))
	update(p, dictOf(extra...))
	return p, nil
}

func admDeleteResources(c *call) (reqs, error) {
	rt := c.o.Pop("resource_type", "image")
	typ := c.o.Pop("type", "upload")
	p, err := c.deleteResourceParams("public_ids", c.arg("public_ids"))
	if err != nil {
		return nil, err
	}
	return c.jsonCall("delete", []any{"resources", rt, typ}, p)
}

func admDeleteResourcesByAssetIDs(c *call) (reqs, error) {
	p, err := c.deleteResourceParams("asset_ids", c.arg("asset_ids"))
	if err != nil {
		return nil, err
	}
	return c.jsonCall("delete", []any{"resources"}, p)
}

func admDeleteResourcesByPrefix(c *call) (reqs, error) {
	rt := c.o.Pop("resource_type", "image")
	typ := c.o.Pop("type", "upload")
	p, err := c.deleteResourceParams("prefix", c.arg("prefix"))
	if err != nil {
		return nil, err
	}
	return c.jsonCall("delete", []any{"resources", rt, typ}, p)
}

func admDeleteAllResources(c *call) (reqs, error) {
	rt := c.o.Pop("resource_type", "image")
	typ := c.o.Pop("type", "upload")
	p, err := c.deleteResourceParams("all", true)
	if err != nil {
		return nil, err
	}
	return c.jsonCall("delete", []any{"resources", rt, typ}, p)
}

func admDeleteResourcesByTag(c *call) (reqs, error) {
	rt := c.o.Pop("resource_type", "image")
	p, err := c.deleteResourceParams()
	if err != nil {
		return nil, err
	}
	return c.jsonCall("delete", []any{"resources", rt, "tags", c.arg("tag")}, p)
}

func admDeleteDerivedResources(c *call) (reqs, error) {
	return c.jsonCall("delete", []any{"derived_resources"}, dictOf("derived_resource_ids", c.arg("derived_resource_ids")))
}

func admDeleteDerivedByTransformation(c *call) (reqs, error) {
	ids := c.arg("public_ids")
	if _, ok := ids.([]any); !ok {
		ids = []any{ids}
	}
	t, err := c.buildEager(c.arg("transformations"))
	if err != nil {
		return nil, err
	}
	p := dictOf("public_ids", ids, "transformations", t, "keep_original", true)
	if inv := c.arg("invalidate"); inv != nil {
		p.Set("invalidate", inv)
	}
	return c.jsonCall("delete", []any{"resources", c.arg("resource_type"), c.arg("type")}, p)
}

func admDeleteBackedUpAssets(c *call) (reqs, error) {
	return c.jsonCall("delete", []any{"resources", "backup", c.arg("asset_id")},
		dictOf("version_ids", buildArray(c.arg("version_ids"))))
}

func admAddRelatedAssets(c *call) (reqs, error) {
	return c.jsonCall("post", []any{"resources", "related_assets", c.arg("resource_type"), c.arg("type"), c.arg("public_id")},
		dictOf("assets_to_relate", buildArray(c.arg("assets_to_relate"))))
}

func admAddRelatedAssetsByAssetIDs(c *call) (reqs, error) {
	return c.jsonCall("post", []any{"resources", "related_assets", c.arg("asset_id")},
		dictOf("assets_to_relate", buildArray(c.arg("assets_to_relate"))))
}

func admDeleteRelatedAssets(c *call) (reqs, error) {
	return c.jsonCall("delete", []any{"resources", "related_assets", c.arg("resource_type"), c.arg("type"), c.arg("public_id")},
		dictOf("assets_to_unrelate", buildArray(c.arg("assets_to_unrelate"))))
}

func admDeleteRelatedAssetsByAssetIDs(c *call) (reqs, error) {
	return c.jsonCall("delete", []any{"resources", "related_assets", c.arg("asset_id")},
		dictOf("assets_to_unrelate", buildArray(c.arg("assets_to_unrelate"))))
}

func admTags(c *call) (reqs, error) {
	rt := c.o.Pop("resource_type", "image")
	return c.jsonGet([]any{"tags", rt}, c.onlyOpts("next_cursor", "max_results", "prefix"))
}

func admTransformations(c *call) (reqs, error) {
	return c.jsonGet([]any{"transformations"}, c.onlyOpts("named", "next_cursor", "max_results"))
}

func admTransformation(c *call) (reqs, error) {
	p := c.onlyOpts("next_cursor", "max_results")
	t, err := c.buildSingleEager(c.arg("transformation"))
	if err != nil {
		return nil, err
	}
	p.Set("transformation", t)
	return c.jsonGet([]any{"transformations"}, p)
}

func admDeleteTransformation(c *call) (reqs, error) {
	t, err := c.buildSingleEager(c.arg("transformation"))
	if err != nil {
		return nil, err
	}
	return c.jsonCall("delete", []any{"transformations"}, dictOf("transformation", t))
}

func admUpdateTransformation(c *call) (reqs, error) {
	p := c.onlyOpts("allowed_for_strict")
	if c.o.Has("unsafe_update") {
		s, err := c.transformationString(c.o.Get("unsafe_update", nil))
		if err != nil {
			return nil, err
		}
		p.Set("unsafe_update", s)
	}
	t, err := c.buildSingleEager(c.arg("transformation"))
	if err != nil {
		return nil, err
	}
	p.Set("transformation", t)
	return c.jsonCall("put", []any{"transformations"}, p)
}

func admCreateTransformation(c *call) (reqs, error) {
	t, err := c.buildSingleEager(c.arg("definition"))
	if err != nil {
		return nil, err
	}
	return c.jsonCall("post", []any{"transformations"}, dictOf("name", c.arg("name"), "transformation", t))
}

func admPublish(key string) func(*call) (reqs, error) {
	return func(c *call) (reqs, error) {
		rt := c.o.Pop("resource_type", "image")
		p := c.onlyOpts("type", "overwrite", "invalidate")
		p.Set(key, c.arg(key))
		return c.jsonCall("post", []any{"resources", rt, "publish_resources"}, p)
	}
}

func admUploadPresets(c *call) (reqs, error) {
	return c.jsonGet([]any{"upload_presets"}, c.onlyOpts("next_cursor", "max_results"))
}

func admUploadPreset(c *call) (reqs, error) {
	return c.jsonGet([]any{"upload_presets", c.arg("name")}, c.onlyOpts("max_results"))
}

func admDeleteUploadPreset(c *call) (reqs, error) {
	return c.jsonCall("delete", []any{"upload_presets", c.arg("name")}, newDict())
}

func (c *call) presetParams(keys ...string) (*Dict, error) {
	p, err := c.buildUploadParams(c.o)
	if err != nil {
		return nil, err
	}
	p = cleanupParams(p)
	update(p, c.onlyOpts(keys...))
	return p, nil
}

func admUpdateUploadPreset(c *call) (reqs, error) {
	p, err := c.presetParams("unsigned", "disallow_public_id", "live")
	if err != nil {
		return nil, err
	}
	return c.jsonCall("put", []any{"upload_presets", c.arg("name")}, p)
}

func admCreateUploadPreset(c *call) (reqs, error) {
	p, err := c.presetParams("unsigned", "disallow_public_id", "name", "live")
	if err != nil {
		return nil, err
	}
	return c.jsonCall("post", []any{"upload_presets"}, p)
}

func admRootFolders(c *call) (reqs, error) {
	return c.jsonGet([]any{"folders"}, c.onlyOpts("next_cursor", "max_results"))
}

func admSubfolders(c *call) (reqs, error) {
	return c.jsonGet([]any{"folders", c.arg("of_folder_path")}, c.onlyOpts("next_cursor", "max_results"))
}

func admCreateFolder(c *call) (reqs, error) {
	return c.jsonCall("post", []any{"folders", c.arg("path")}, newDict())
}

func admRenameFolder(c *call) (reqs, error) {
	return c.jsonCall("put", []any{"folders", c.arg("from_path")}, dictOf("to_folder", c.arg("to_path")))
}

func admDeleteFolder(c *call) (reqs, error) {
	return c.jsonCall("delete", []any{"folders", c.arg("path")}, c.onlyOpts("skip_backup"))
}

func admRestore(c *call) (reqs, error) {
	rt := c.o.Pop("resource_type", "image")
	typ := c.o.Pop("type", "upload")
	p := dictOf("public_ids", c.arg("public_ids"))
	update(p, c.onlyOpts("versions"))
	return c.jsonCall("post", []any{"resources", rt, typ, "restore"}, p)
}

func admRestoreByAssetIDs(c *call) (reqs, error) {
	p := dictOf("asset_ids", c.arg("asset_ids"))
	update(p, c.onlyOpts("versions"))
	return c.jsonCall("post", []any{"resources", "restore"}, p)
}

func admUploadMappings(c *call) (reqs, error) {
	return c.jsonGet([]any{"upload_mappings"}, c.onlyOpts("next_cursor", "max_results"))
}

func admUploadMapping(c *call) (reqs, error) {
	return c.jsonGet([]any{"upload_mappings"}, dictOf("folder", c.arg("name")))
}

func admDeleteUploadMapping(c *call) (reqs, error) {
	return c.jsonCall("delete", []any{"upload_mappings"}, dictOf("folder", c.arg("name")))
}

func admSaveUploadMapping(method string) func(*call) (reqs, error) {
	return func(c *call) (reqs, error) {
		p := dictOf("folder", c.arg("name"))
		update(p, c.onlyOpts("template"))
		return c.jsonCall(method, []any{"upload_mappings"}, p)
	}
}

func admListStreamingProfiles(c *call) (reqs, error) {
	return c.jsonGet([]any{"streaming_profiles"}, newDict())
}

func admGetStreamingProfile(c *call) (reqs, error) {
	return c.jsonGet([]any{"streaming_profiles", c.arg("name")}, newDict())
}

func admDeleteStreamingProfile(c *call) (reqs, error) {
	return c.jsonCall("delete", []any{"streaming_profiles", c.arg("name")}, newDict())
}

// streamingProfileParams is __prepare_streaming_profile_params.
func (c *call) streamingProfileParams() (*Dict, error) {
	p := c.onlyOpts("display_name")
	if c.o.Has("representations") {
		reps, ok := c.o.Get("representations", nil).([]any)
		if !ok {
			return nil, c.pyError("representations must be a list")
		}
		out := make([]any, len(reps))
		for i, r := range reps {
			s, err := c.transformationString(r)
			if err != nil {
				return nil, err
			}
			out[i] = dictOf("transformation", s)
		}
		p.Set("representations", pyDumps(out, false))
	}
	return p, nil
}

func admCreateStreamingProfile(c *call) (reqs, error) {
	p, err := c.streamingProfileParams()
	if err != nil {
		return nil, err
	}
	p.Set("name", c.arg("name"))
	return c.jsonCall("post", []any{"streaming_profiles"}, p)
}

func admUpdateStreamingProfile(c *call) (reqs, error) {
	p, err := c.streamingProfileParams()
	if err != nil {
		return nil, err
	}
	return c.jsonCall("put", []any{"streaming_profiles", c.arg("name")}, p)
}

func admTriggers(c *call) (reqs, error) {
	return c.jsonGet([]any{"triggers"}, dictOf("event_type", c.o.Pop("event_type", nil)))
}

func admCreateTrigger(c *call) (reqs, error) {
	return c.jsonCall("post", []any{"triggers"},
		dictOf("uri", c.arg("uri"), "event_type", c.arg("event_type"), "uri_type", c.arg("uri_type")))
}

func admUpdateTrigger(c *call) (reqs, error) {
	return c.jsonCall("put", []any{"triggers", c.arg("trigger_id")}, dictOf("new_uri", c.arg("new_uri")))
}

func admDeleteTrigger(c *call) (reqs, error) {
	return c.jsonCall("delete", []any{"triggers", c.arg("trigger_id")}, newDict())
}

func admTestTrigger(c *call) (reqs, error) {
	return c.jsonCall("post", []any{"triggers", c.arg("trigger_id"), "test"}, dictOf("sample_data", c.arg("sample_data")))
}

func admNotifications(c *call) (reqs, error) {
	if truthy(c.arg("channel")) == truthy(c.arg("batch_id")) {
		return nil, usageErr("Supply exactly one of 'channel' or 'batch_id'.",
			"Pass channel=NAME or batch_id=ID, not both: cld admin notifications CHANNEL.")
	}
	p := dictOf("channel", c.arg("channel"), "batch_id", c.arg("batch_id"), "max_messages", c.arg("max_messages"),
		"wait_seconds", c.arg("wait_seconds"), "visibility_timeout", c.arg("visibility_timeout"))
	return c.notificationsAPI("get", []any{"messages"}, p)
}

func admAckNotifications(c *call) (reqs, error) {
	h := c.arg("receipt_handles")
	if s, ok := h.(string); ok {
		h = []any{s}
	}
	return c.notificationsAPI("post", []any{"messages", "ack"}, dictOf("receipt_handles", h))
}

func admListMetadataFields(c *call) (reqs, error) { return c.metadataAPI("get", nil, newDict()) }

func admMetadataFieldByFieldID(c *call) (reqs, error) {
	return c.metadataAPI("get", []any{c.arg("field_external_id")}, newDict())
}

func (c *call) metadataFieldParams(field any) (*Dict, error) {
	return c.only(field, "type", "external_id", "label", "mandatory", "restrictions", "default_value",
		"default_disabled", "validation", "datasource", "allow_dynamic_list_values")
}

func admAddMetadataField(c *call) (reqs, error) {
	p, err := c.metadataFieldParams(c.arg("field"))
	if err != nil {
		return nil, err
	}
	return c.metadataAPI("post", nil, p)
}

func admUpdateMetadataField(c *call) (reqs, error) {
	p, err := c.metadataFieldParams(c.arg("field"))
	if err != nil {
		return nil, err
	}
	return c.metadataAPI("put", []any{c.arg("field_external_id")}, p)
}

func admDeleteMetadataField(c *call) (reqs, error) {
	return c.metadataAPI("delete", []any{c.arg("field_external_id")}, newDict())
}

func admDeleteDatasourceEntries(c *call) (reqs, error) {
	return c.metadataAPI("delete", []any{c.arg("field_external_id"), "datasource"},
		dictOf("external_ids", c.arg("entries_external_id")))
}

func admUpdateMetadataFieldDatasource(c *call) (reqs, error) {
	entries, ok := c.arg("entries_external_id").([]any)
	if !ok {
		return nil, c.pyError("entries_external_id must be a list")
	}
	values := []any{}
	for _, item := range entries {
		ext, err := c.only(item, "external_id", "value")
		if err != nil {
			return nil, err
		}
		if ext.Len() > 0 {
			values = append(values, ext)
		}
	}
	return c.metadataAPI("put", []any{c.arg("field_external_id"), "datasource"}, dictOf("values", values))
}

func admRestoreMetadataFieldDatasource(c *call) (reqs, error) {
	return c.metadataAPI("post", []any{c.arg("field_external_id"), "datasource_restore"},
		dictOf("external_ids", c.arg("entries_external_ids")))
}

func admReorderMetadataFieldDatasource(c *call) (reqs, error) {
	return c.metadataAPI("post", []any{c.arg("field_external_id"), "datasource", "order"},
		dictOf("order_by", c.arg("order_by"), "direction", c.arg("direction")))
}

func admReorderMetadataFields(c *call) (reqs, error) {
	return c.metadataAPI("put", []any{"order"}, dictOf("order_by", c.arg("order_by"), "direction", c.arg("direction")))
}

func admListMetadataRules(c *call) (reqs, error) { return c.metadataRulesAPI("get", nil, newDict()) }

func (c *call) metadataRuleParams(rule any) (*Dict, error) {
	return c.only(rule, "external_id", "metadata_field_id", "condition", "result", "name", "state")
}

func admAddMetadataRule(c *call) (reqs, error) {
	p, err := c.metadataRuleParams(c.arg("rule"))
	if err != nil {
		return nil, err
	}
	return c.metadataRulesAPI("post", nil, p)
}

func admUpdateMetadataRule(c *call) (reqs, error) {
	p, err := c.metadataRuleParams(c.arg("rule"))
	if err != nil {
		return nil, err
	}
	return c.metadataRulesAPI("put", []any{c.arg("rule_external_id")}, p)
}

func admDeleteMetadataRule(c *call) (reqs, error) {
	return c.metadataRulesAPI("delete", []any{c.arg("rule_external_id")}, newDict())
}

// admCallMetadataRulesAPI is call_metadata_rules_api(method, uri, params), which the old CLI
// exposed as a method.
func admCallMetadataRulesAPI(c *call) (reqs, error) {
	method, ok := c.arg("method").(string)
	if !ok || !isLetters(method) {
		return nil, c.pyError("method must be an HTTP method name such as get, post, put or delete")
	}
	var uri []any
	switch u := c.arg("uri").(type) {
	case []any:
		uri = u
	default:
		if truthy(u) {
			return nil, c.pyError("uri must be a JSON list of path segments, for example [\"rid\"]")
		}
	}
	return c.metadataRulesAPI(method, uri, c.arg("params"))
}

func isLetters(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') {
			return false
		}
	}
	return true
}

func admAnalyze(c *call) (reqs, error) {
	p := dictOf("analysis_type", c.arg("analysis_type"), "uri", c.arg("uri"), "parameters", c.o.Get("parameters", nil))
	return c.admin("post", jsonV2, "", []any{"analysis", "analyze", c.arg("input_type")}, p)
}
