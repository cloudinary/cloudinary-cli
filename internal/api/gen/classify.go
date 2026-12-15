package main

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// genOp and genParam mirror ops.Operation and ops.Param. Enumerated fields hold the Go
// constant names that emit writes, so the generator does not depend on the package it
// generates.
type genOp struct {
	ID, API, Group, Name string
	Aliases              []string
	Summary              string
	Method, Path         string
	Params               []genParam
	Encoding             string
	AltEncodings         []string
	BodyIsArray          bool
	Auth                 string
	Scope                string
	Write, Destructive   bool
	Paging               string
	CursorParam          string
	ListKey, IDField     string
	ResponseFields       []string
	Binary               bool
	Note                 string
	Replaces             *replacesOverlay

	classifiedBy string   // "hint", "overlay" or "get": how Write was decided
	arrayProps   []string // the response's top-level array properties, for the summary
}

type genParam struct {
	Name       string
	Flag       string
	In         string
	Type       string
	ItemType   string
	Required   bool
	Enum       []string
	Default    string
	Help       string
	Doc        string // the full description, when it is longer than Help
	Deprecated bool
	Secret     bool
}

type genGroup struct {
	Name, Summary string
	Count         int
}

type table struct {
	ops    []*genOp
	groups []genGroup
}

var httpMethods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

// signedParams are the body properties that make an operation signed; the runtime adds them.
var signedParams = []string{"api_key", "timestamp", "signature"}

// idFields are tried in order to find the field that identifies a list item.
var idFields = []string{"public_id", "asset_id", "external_id", "id", "name", "path"}

const (
	maxSummary        = 100
	maxHelp           = 120
	maxResponseFields = 40
)

// build turns the descriptions and the overlay into the table.
func build(docs []*doc, ov *overlay) (*table, error) {
	if len(ov.ExtraOperations) > 0 {
		return nil, errors.New("overlay.json: extra_operations is not implemented yet; leave it empty")
	}
	errs := applyExcludes(docs, ov)
	excludedOps := map[string]bool{}
	for _, e := range ov.Exclude {
		if e.Operation != "" {
			excludedOps[e.Operation] = true
		}
	}
	matchedOps := map[string]bool{}
	t := &table{}
	tagSummary := map[string]string{} // kebab tag -> summary from the document's tags
	seenTags := map[string]bool{}
	usedOverlay := map[string]bool{}
	for _, d := range docs {
		for _, tg := range d.root.get("tags").items() {
			k := kebab(tg.get("name").s())
			if _, ok := tagSummary[k]; !ok {
				tagSummary[k] = firstSentence(tg.get("description").s(), maxSummary)
			}
		}
		paths := d.root.get("paths")
		for _, p := range paths.keys {
			item, err := d.deref(paths.props[p])
			if err != nil {
				errs = append(errs, err)
				continue
			}
			itemIgnored := d.ignored(paths.props[p])
			for _, m := range httpMethods {
				raw := item.get(m)
				if raw == nil {
					continue
				}
				id := raw.get("operationId").s()
				if itemIgnored || excludedOps[id] || d.ignored(raw) {
					// Left out: no command, no help, no completion.
					matchedOps[id] = true
					if _, ok := ov.Operations[id]; ok {
						usedOverlay[id] = true
						errs = append(errs, fmt.Errorf("overlay.json: operation %q is excluded; remove its entry", id))
					}
					continue
				}
				if _, ok := ov.Operations[id]; ok {
					usedOverlay[id] = true
				}
				o, err := buildOp(d, p, m, item, raw, ov.Operations[id])
				if err != nil {
					errs = append(errs, fmt.Errorf("%s %s: %w", d.name, id, err))
					continue
				}
				seenTags[o.Group] = true
				t.ops = append(t.ops, o)
			}
		}
	}
	for _, id := range sortedKeys(excludedOps) {
		if !matchedOps[id] {
			errs = append(errs, fmt.Errorf("overlay.json: exclude: operation %q matches no operation", id))
		}
	}
	for _, id := range sortedKeys(ov.Operations) {
		if !usedOverlay[id] {
			errs = append(errs, fmt.Errorf("overlay.json: operation %q matches no operation", id))
		}
	}
	// Group renames and summaries.
	for _, g := range sortedKeys(ov.Groups) {
		if !seenTags[g] {
			errs = append(errs, fmt.Errorf("overlay.json: group %q matches no group", g))
		}
	}
	counts := map[string]int{}
	summaries := map[string]string{}
	for _, o := range t.ops {
		tag := o.Group
		g := ov.Groups[tag]
		if g.Name != "" {
			o.Group = g.Name
		}
		summary := tagSummary[tag]
		if g.Summary != "" {
			summary = g.Summary
		}
		if summary == "" {
			summary = titleFromTag(tag)
		}
		if _, ok := summaries[o.Group]; !ok {
			summaries[o.Group] = summary
		}
		counts[o.Group]++
	}
	for _, name := range sortedKeys(counts) {
		t.groups = append(t.groups, genGroup{Name: name, Summary: summaries[name], Count: counts[name]})
	}
	sort.Slice(t.ops, func(i, j int) bool {
		if t.ops[i].Group != t.ops[j].Group {
			return t.ops[i].Group < t.ops[j].Group
		}
		return t.ops[i].Name < t.ops[j].Name
	})
	errs = append(errs, checkNames(t.ops)...)
	errs = append(errs, checkReplaces(t.ops)...)
	return t, errors.Join(errs...)
}

// applyExcludes checks the overlay's exclude list and marks each property it names in every
// description that has its schema. Operations are matched in build.
func applyExcludes(docs []*doc, ov *overlay) []error {
	var errs []error
	for i, e := range ov.Exclude {
		if strings.TrimSpace(e.Why) == "" {
			errs = append(errs, fmt.Errorf("overlay.json: exclude: entry %d has no \"why\"", i))
		}
		if (e.Operation != "") == (e.Schema != "" || e.Property != "") || (e.Schema == "") != (e.Property == "") {
			errs = append(errs, fmt.Errorf("overlay.json: exclude: entry %d names an operation or a schema and property, not both or neither", i))
			continue
		}
		if e.Schema == "" {
			continue
		}
		found := false
		for _, d := range docs {
			n := d.root.path("components", "schemas", e.Schema, "properties", e.Property)
			if n == nil {
				continue
			}
			if d.excluded == nil {
				d.excluded = map[*node]bool{}
			}
			d.excluded[n] = true
			found = true
		}
		if !found {
			errs = append(errs, fmt.Errorf("overlay.json: exclude: property %q of schema %q matches nothing", e.Property, e.Schema))
		}
	}
	return errs
}

// checkReplaces fails on an overlay "replaces" whose read is not a GET of the same path, or whose
// list is not a cursor-paged GET of the parent path with a list key, an ID field and max_results.
func checkReplaces(all []*genOp) []error {
	var errs []error
	for _, o := range all {
		if o.Replaces == nil {
			continue
		}
		i := slices.IndexFunc(all, func(r *genOp) bool { return r.ID == o.Replaces.Read })
		if i < 0 || all[i].Method != "GET" || all[i].Path != o.Path {
			errs = append(errs, fmt.Errorf("%s: overlay replaces.read %q is not a GET of %s", o.ID, o.Replaces.Read, o.Path))
		}
		if o.Replaces.List == "" {
			continue
		}
		parent := o.Path[:max(strings.LastIndex(o.Path, "/"), 0)]
		j := slices.IndexFunc(all, func(r *genOp) bool { return r.ID == o.Replaces.List })
		if j < 0 || all[j].Method != "GET" || all[j].Path != parent || all[j].Paging != "PagingQueryCursor" ||
			all[j].ListKey == "" || all[j].IDField == "" ||
			!slices.ContainsFunc(all[j].Params, func(p genParam) bool { return p.Name == "max_results" && p.In == "InQuery" }) {
			errs = append(errs, fmt.Errorf("%s: overlay replaces.list %q is not a cursor-paged GET of %s with a list key, an ID field and max_results", o.ID, o.Replaces.List, parent))
		}
	}
	return errs
}

// checkNames fails on a malformed name, a duplicate operation ID, or two operations of a
// group sharing a name or alias.
func checkNames(all []*genOp) []error {
	var errs []error
	ids := map[string]bool{}
	used := map[string]string{} // group + " " + name-or-alias -> operation ID
	for _, o := range all {
		if ids[o.ID] {
			errs = append(errs, fmt.Errorf("duplicate operationId %q", o.ID))
		}
		ids[o.ID] = true
		if !kebabName.MatchString(o.Group) {
			errs = append(errs, fmt.Errorf("%s: group %q is not kebab-case", o.ID, o.Group))
		}
		for _, n := range append([]string{o.Name}, o.Aliases...) {
			if !kebabName.MatchString(n) {
				errs = append(errs, fmt.Errorf("%s: name or alias %q is not kebab-case", o.ID, n))
			}
			key := o.Group + " " + n
			if other, ok := used[key]; ok {
				errs = append(errs, fmt.Errorf("%s and %s both use %q in group %q", other, o.ID, n, o.Group))
			}
			used[key] = o.ID
		}
	}
	return errs
}

// buildOp builds one operation from its path item and operation object.
func buildOp(d *doc, path, method string, item, raw *node, ov opOverlay) (*genOp, error) {
	id := raw.get("operationId").s()
	if id == "" {
		return nil, errors.New("no operationId")
	}
	tags := raw.get("tags").items()
	if len(tags) == 0 {
		return nil, errors.New("no tag")
	}
	o := &genOp{
		ID:     id,
		API:    d.name,
		Group:  kebab(tags[0].s()),
		Name:   kebab(id),
		Method: strings.ToUpper(method),
		Path:   path,
	}
	if ov.Name != "" {
		o.Name = ov.Name
	}
	o.Summary = firstSentence(raw.get("summary").s(), maxSummary)
	if o.Summary == "" {
		o.Summary = firstSentence(raw.get("description").s(), maxSummary)
	}
	switch {
	case strings.Contains(path, "{cloud_name}"):
		o.Scope = "ScopeCloud"
	case strings.Contains(path, "{account_id}"):
		o.Scope = "ScopeAccount"
	default:
		o.Scope = "ScopePublic"
	}

	// Aliases: the MCP name, then the overlay's, less the overlay's removals.
	mcp := raw.get("x-speakeasy-mcp")
	if n := mcp.get("name").s(); n != "" && n != o.Name {
		o.Aliases = append(o.Aliases, n)
	}
	for _, a := range ov.Aliases {
		if a != o.Name && !slices.Contains(o.Aliases, a) {
			o.Aliases = append(o.Aliases, a)
		}
	}
	for _, a := range ov.RemoveAliases {
		i := slices.Index(o.Aliases, a)
		if i < 0 {
			return nil, fmt.Errorf("overlay remove_aliases: %q is not an alias", a)
		}
		o.Aliases = slices.Delete(o.Aliases, i, i+1)
	}

	params, queryNames, bodyNames, err := collectParams(d, item, raw, o, ov)
	if err != nil {
		return nil, err
	}

	// Response.
	resp, binary, err := successResponse(d, raw)
	if err != nil {
		return nil, err
	}
	o.Binary = binary

	// Paging.
	switch {
	case ov.CursorParam != "":
		o.CursorParam = ov.CursorParam
		switch {
		case queryNames[ov.CursorParam]:
			o.Paging = "PagingQueryCursor"
		case bodyNames[ov.CursorParam]:
			o.Paging = "PagingBodyCursor"
		default:
			return nil, fmt.Errorf("overlay cursor_param %q is not a query or body parameter", ov.CursorParam)
		}
	case queryNames["next_cursor"]:
		o.Paging, o.CursorParam = "PagingQueryCursor", "next_cursor"
	case bodyNames["next_cursor"]:
		o.Paging, o.CursorParam = "PagingBodyCursor", "next_cursor"
	case (queryNames["cursor"] || bodyNames["cursor"]) && resp != nil && resp.props["next_cursor"] != nil:
		o.Paging, o.CursorParam = "PagingCursor", "cursor"
	case queryNames["page"] || bodyNames["page"]:
		o.Paging, o.CursorParam = "PagingPage", "page"
	default:
		o.Paging = "PagingNone"
	}

	if err := listShape(d, o, resp, ov); err != nil {
		return nil, err
	}

	// Parameter order: required, then the overlay's most used, then the rest.
	for _, n := range ov.SecretParams {
		i := slices.IndexFunc(params, func(p genParam) bool { return p.Name == n })
		if i < 0 {
			return nil, fmt.Errorf("overlay secret_params: no parameter %q", n)
		}
		params[i].Secret = true
	}
	ordered := make([]genParam, 0, len(params))
	taken := map[string]bool{}
	for _, p := range params {
		if p.Required {
			ordered = append(ordered, p)
			taken[p.Name] = true
		}
	}
	for _, n := range ov.ParamOrder {
		i := slices.IndexFunc(params, func(p genParam) bool { return p.Name == n })
		if i < 0 {
			return nil, fmt.Errorf("overlay param_order: no parameter %q", n)
		}
		if !taken[n] {
			ordered = append(ordered, params[i])
			taken[n] = true
		}
	}
	for _, p := range params {
		if !taken[p.Name] {
			ordered = append(ordered, p)
		}
	}
	o.Params = ordered

	for _, n := range sortedKeys(ov.ParamHelp) {
		i := slices.IndexFunc(o.Params, func(p genParam) bool { return p.Name == n })
		if i < 0 {
			return nil, fmt.Errorf("overlay param_help: no parameter %q", n)
		}
		o.Params[i].setHelp(ov.ParamHelp[n])
	}
	if strings.ContainsAny(ov.Note, "\n\r") {
		return nil, errors.New("overlay note: must be one line")
	}
	o.Note = ov.Note
	if r := ov.Replaces; r != nil {
		if o.Method != "PUT" && o.Method != "PATCH" {
			return nil, fmt.Errorf("overlay replaces: %s is not an update", o.Method)
		}
		if r.Read == "" || r.Noun == "" || r.Settings == "" {
			return nil, errors.New("overlay replaces: needs read, settings and noun")
		}
		o.Replaces = r
	}

	return o, classify(o, mcp, ov)
}

// classify decides Write and Destructive.
func classify(o *genOp, mcp *node, ov opOverlay) error {
	hinted := mcp.get("readOnlyHint") != nil || mcp.get("destructiveHint") != nil || mcp.get("idempotentHint") != nil
	switch {
	case ov.Write != nil:
		o.Write, o.classifiedBy = *ov.Write, "overlay"
	case o.Method == "GET":
		o.Write, o.classifiedBy = false, "get"
	case mcp.get("readOnlyHint").isTrue():
		o.Write, o.classifiedBy = false, "hint"
	case hinted:
		o.Write, o.classifiedBy = true, "hint"
	default:
		return fmt.Errorf("%s %s has no x-speakeasy-mcp hint; add an overlay entry with \"write\"", o.Method, o.Path)
	}
	o.Destructive = o.Method == "DELETE" || mcp.get("destructiveHint").isTrue()
	if ov.Destructive != nil {
		o.Destructive = *ov.Destructive
	}
	if o.Destructive && !o.Write {
		return errors.New("classified destructive but not a write; check the overlay")
	}
	return nil
}

// collectParams lists path, query and header parameters, then the body's top-level
// properties, and sets the body encoding and auth mode on o. It returns the names of the
// query and body parameters before any are dropped, for paging detection.
func collectParams(d *doc, item, raw *node, o *genOp, ov opOverlay) ([]genParam, map[string]bool, map[string]bool, error) {
	queryNames, bodyNames := map[string]bool{}, map[string]bool{}
	var params []genParam

	// Path-level parameters first; an operation-level one with the same name and location
	// replaces it in place.
	type rawParam struct {
		name, in string
		n        *node
	}
	var list []rawParam
	for _, src := range []*node{item.get("parameters"), raw.get("parameters")} {
		for _, pn := range src.items() {
			p, err := d.deref(pn)
			if err != nil {
				return nil, nil, nil, err
			}
			if d.ignored(pn) || d.ignored(p.get("schema")) {
				continue
			}
			rp := rawParam{p.get("name").s(), p.get("in").s(), p}
			i := slices.IndexFunc(list, func(x rawParam) bool { return x.name == rp.name && x.in == rp.in })
			if i >= 0 {
				list[i] = rp
			} else {
				list = append(list, rp)
			}
		}
	}
	for _, rp := range list {
		var in string
		switch rp.in {
		case "path":
			in = "InPath"
			if rp.name == "cloud_name" || rp.name == "account_id" {
				continue // the runtime fills these
			}
		case "query":
			in = "InQuery"
			queryNames[rp.name] = true
		case "header":
			in = "InHeader"
		default:
			continue // cookie parameters are not used
		}
		var s *schema
		var err error
		if sn := rp.n.get("schema"); sn != nil {
			s, err = d.flatten(sn)
		} else {
			// A parameter described with "content" is sent as text; the user gives it whole.
			s = newSchema()
			s.types = []string{"string"}
		}
		if err != nil {
			return nil, nil, nil, err
		}
		desc := rp.n.get("description").s()
		if desc == "" {
			desc = s.description
		}
		p := paramFromSchema(d, rp.name, in, s, desc)
		p.Required = rp.n.get("required").isTrue() || rp.in == "path"
		p.Deprecated = p.Deprecated || rp.n.get("deprecated").isTrue()
		params = append(params, p)
	}

	// Request body.
	rb, err := d.deref(raw.get("requestBody"))
	if err != nil {
		return nil, nil, nil, err
	}
	content := rb.get("content")
	encs := map[string]string{} // encoding constant -> content type
	var order []string
	if content != nil {
		for _, ct := range content.keys {
			e := encodingOf(ct)
			if e == "" {
				return nil, nil, nil, fmt.Errorf("request content type %q is not supported", ct)
			}
			if _, ok := encs[e]; !ok {
				encs[e] = ct
				order = append(order, e)
			}
		}
	}
	// Flatten every offered body schema: properties of all of them are listed, the primary
	// one's first.
	var schemas = map[string]*schema{}
	for _, e := range order {
		s, err := d.flatten(content.get(encs[e]).get("schema"))
		if err != nil {
			return nil, nil, nil, err
		}
		schemas[e] = s
	}
	signed := false
	for _, s := range schemas {
		if s.props["api_key"] != nil && s.props["timestamp"] != nil && s.props["signature"] != nil {
			signed = true
		}
	}
	o.Auth = "AuthBasic"
	if signed {
		o.Auth = "AuthSigned"
	}
	switch {
	case encs["EncMultipart"] != "":
		o.Encoding = "EncMultipart"
	case len(order) > 0 && signed:
		o.Encoding = "EncForm"
	case encs["EncJSON"] != "":
		o.Encoding = "EncJSON"
	case encs["EncForm"] != "":
		o.Encoding = "EncForm"
	default:
		o.Encoding = "EncNone"
	}
	for _, e := range order {
		if e != o.Encoding {
			o.AltEncodings = append(o.AltEncodings, e)
		}
	}
	if len(order) == 0 {
		return params, queryNames, bodyNames, nil
	}
	primary := schemas[o.Encoding]
	if primary == nil { // signed form posts are described as JSON
		primary = schemas[order[0]]
	}
	bodySchemas := []*schema{primary}
	for _, e := range order {
		if schemas[e] != primary {
			bodySchemas = append(bodySchemas, schemas[e])
		}
	}
	if primary.isArray && len(primary.propNames) == 0 {
		o.BodyIsArray = true
		if len(ov.DropBodyParams) > 0 || len(ov.BodyFlags) > 0 {
			return nil, nil, nil, errors.New("overlay drop_body_params or body_flags: the body is an array")
		}
		return params, queryNames, bodyNames, nil
	}
	seen := map[string]bool{}
	for _, bs := range bodySchemas {
		for _, name := range bs.propNames {
			if seen[name] {
				continue
			}
			seen[name] = true
			bodyNames[name] = true
			if signed && slices.Contains(signedParams, name) {
				continue // the runtime adds these
			}
			if slices.Contains(ov.DropBodyParams, name) {
				continue
			}
			ps, err := d.flatten(bs.props[name])
			if err != nil {
				return nil, nil, nil, err
			}
			p := paramFromSchema(d, name, "InBody", ps, ps.description)
			p.Required = bs == primary && bs.required[name]
			p.Flag = ov.BodyFlags[name]
			params = append(params, p)
		}
	}
	for _, n := range ov.DropBodyParams {
		if !seen[n] {
			return nil, nil, nil, fmt.Errorf("overlay drop_body_params: no body parameter %q", n)
		}
	}
	for _, n := range sortedKeys(ov.BodyFlags) {
		if !seen[n] || slices.Contains(ov.DropBodyParams, n) {
			return nil, nil, nil, fmt.Errorf("overlay body_flags: no body parameter %q", n)
		}
	}
	// One flag per name: a body property may not repeat a path or query parameter.
	names := map[string]string{}
	for _, p := range params {
		flag := p.Name
		if p.Flag != "" {
			flag = p.Flag
		}
		if prev, ok := names[flag]; ok {
			return nil, nil, nil, fmt.Errorf("parameter %q is both a %s and a %s parameter; "+
				"set drop_body_params or body_flags in the overlay", flag, strings.TrimPrefix(prev, "In"), strings.TrimPrefix(p.In, "In"))
		}
		names[flag] = p.In
	}
	return params, queryNames, bodyNames, nil
}

func encodingOf(contentType string) string {
	switch {
	case contentType == "multipart/form-data":
		return "EncMultipart"
	case contentType == "application/x-www-form-urlencoded":
		return "EncForm"
	case contentType == "application/json" || strings.HasSuffix(contentType, "+json"):
		return "EncJSON"
	}
	return ""
}

// paramFromSchema makes a parameter from its flattened schema.
func paramFromSchema(d *doc, name, in string, s *schema, desc string) genParam {
	p := genParam{
		Name:       name,
		In:         in,
		Type:       typeOf(s),
		Enum:       s.enum,
		Deprecated: s.deprecated,
		Secret:     name == "api_secret" || name == "signature",
	}
	p.setHelp(desc)
	if s.def != nil {
		p.Default = s.def.scalarString()
	}
	if p.Type == "TypeArray" {
		p.ItemType = "TypeString"
		if s.items != nil {
			if is, err := d.flatten(s.items); err == nil {
				p.ItemType = typeOf(is)
			}
		}
	}
	return p
}

// setHelp sets the short help (the first sentence, at most maxHelp characters) and, when it
// says less than the whole description, the full description on one line.
func (p *genParam) setHelp(desc string) {
	p.Help = firstSentence(desc, maxHelp)
	p.Doc = ""
	if full := strings.TrimSpace(oneLine(desc)); full != p.Help {
		p.Doc = full
	}
}

// typeOf maps a flattened schema to a parameter type constant. A schema with no single
// type (a union) is a string: the user gives the value as text or JSON.
func typeOf(s *schema) string {
	if len(s.types) == 0 {
		switch {
		case s.isArray:
			return "TypeArray"
		case len(s.propNames) > 0:
			return "TypeObject"
		}
		return "TypeString"
	}
	if len(s.types) > 1 {
		return "TypeString"
	}
	switch s.types[0] {
	case "string":
		if s.format == "binary" {
			return "TypeFile"
		}
		return "TypeString"
	case "integer":
		return "TypeInteger"
	case "number":
		return "TypeNumber"
	case "boolean":
		return "TypeBoolean"
	case "array":
		return "TypeArray"
	case "object":
		return "TypeObject"
	}
	return "TypeString"
}

// successResponse returns the flattened JSON schema of the first 2xx response (nil if it
// has none) and whether that response is binary: it has content, none of it JSON.
func successResponse(d *doc, raw *node) (*schema, bool, error) {
	responses := raw.get("responses")
	for _, code := range responses.keys {
		if !strings.HasPrefix(code, "2") {
			continue
		}
		r, err := d.deref(responses.props[code])
		if err != nil {
			return nil, false, err
		}
		content := r.get("content")
		if content == nil || len(content.keys) == 0 {
			return nil, false, nil
		}
		for _, ct := range content.keys {
			if encodingOf(ct) == "EncJSON" {
				s, err := d.flatten(content.get(ct).get("schema"))
				return s, false, err
			}
		}
		return nil, true, nil
	}
	return nil, false, nil
}

// listShape sets ListKey, IDField and ResponseFields.
func listShape(d *doc, o *genOp, resp *schema, ov opOverlay) error {
	if resp == nil {
		if ov.ListKey != nil && *ov.ListKey != "" {
			return fmt.Errorf("overlay list_key %q: the response declares no JSON body", *ov.ListKey)
		}
		return nil
	}
	for _, n := range resp.propNames {
		s, err := d.flatten(resp.props[n])
		if err != nil {
			return err
		}
		if s.isArray {
			o.arrayProps = append(o.arrayProps, n)
		}
	}
	var item *schema
	var list *schema // the schema of the list property
	switch {
	case ov.ListKey != nil:
		o.ListKey = *ov.ListKey
		if o.ListKey != "" {
			// A dotted key names a nested list, such as data.principals.
			cur := resp
			for _, part := range strings.Split(o.ListKey, ".") {
				if cur == nil || cur.props[part] == nil {
					return fmt.Errorf("overlay list_key %q is not a response property", o.ListKey)
				}
				s, err := d.flatten(cur.props[part])
				if err != nil {
					return err
				}
				cur = s
			}
			list = cur
		}
	case resp.isArray && len(resp.propNames) == 0:
		// A top-level array: the items are the document's elements.
		if resp.items != nil {
			s, err := d.flatten(resp.items)
			if err != nil {
				return err
			}
			item = s
		}
	case o.Paging != "PagingNone":
		if len(o.arrayProps) != 1 {
			return fmt.Errorf("paged response has %d array properties %v; set list_key in the overlay", len(o.arrayProps), o.arrayProps)
		}
		o.ListKey = o.arrayProps[0]
		s, err := d.flatten(resp.props[o.ListKey])
		if err != nil {
			return err
		}
		list = s
	}
	if list != nil && list.items != nil {
		s, err := d.flatten(list.items)
		if err != nil {
			return err
		}
		item = s
	}
	fields := resp.propNames
	if o.ListKey != "" {
		fields = nil
	} else if item == nil {
		// One object: IDField names the field that identifies it, for -q.
		item = resp
	}
	if item != nil {
		fields = item.propNames
		for _, f := range idFields {
			if item.props[f] != nil {
				o.IDField = f
				break
			}
		}
	}
	if ov.IDField != nil {
		o.IDField = *ov.IDField
		if o.IDField != "" && (item == nil || item.props[o.IDField] == nil) {
			return fmt.Errorf("overlay id_field %q is not a field of a list item", o.IDField)
		}
	}
	if len(fields) > maxResponseFields {
		fields = fields[:maxResponseFields]
	}
	o.ResponseFields = slices.Clone(fields)
	return nil
}
