package cldurl

import (
	"encoding/base64"
	"regexp"
	"sort"
	"strings"
)

// This file ports generate_transformation_string and the helpers it calls from
// the Python SDK (cloudinary 1.47.0, cloudinary/utils.py), quirks included.

var (
	rangeValueRE = regexp.MustCompile(`^((\d+\.)?\d+)([%pP])?$`)
	rangeRE      = regexp.MustCompile(`^(\d+\.)?\d+[%pP]?\.\.(\d+\.)?\d+[%pP]?$`)
	varNameRE    = regexp.MustCompile(`\$\([a-zA-Z]\w+\)`)
	spaceUnderRE = regexp.MustCompile(`[ _]+`)
)

// simpleParams is _SIMPLE_TRANSFORMATION_PARAMS: URL key to option name.
var simpleParams = [][2]string{
	{"ac", "audio_codec"}, {"af", "audio_frequency"}, {"br", "bit_rate"}, {"cs", "color_space"},
	{"d", "default_image"}, {"dl", "delay"}, {"dn", "density"}, {"f", "fetch_format"},
	{"g", "gravity"}, {"p", "prefix"}, {"pg", "page"}, {"sp", "streaming_profile"},
	{"vs", "video_sampling"},
}

// generateTransformation is generate_transformation_string. opts is the
// function's own keyword dictionary: the caller passes a copy.
func generateTransformation(opts map[string]any) (string, error) {
	responsiveWidth := pop(opts, "responsive_width", nil)
	if size := pop(opts, "size", nil); truthy(size) {
		s, ok := size.(string)
		if !ok {
			return "", errType("size", "a string like 100x200")
		}
		parts := strings.Split(s, "x")
		if len(parts) != 2 {
			return "", errPy("size "+s+" is not WIDTHxHEIGHT", "Pass size as WIDTHxHEIGHT, for example 100x200")
		}
		opts["width"], opts["height"] = parts[0], parts[1]
	}
	width := get(opts, "width", nil)
	height := get(opts, "height", nil)

	crop := pop(opts, "crop", nil)
	angleItems := buildArray(pop(opts, "angle", nil))
	angleParts := make([]string, len(angleItems))
	for i, a := range angleItems {
		angleParts[i] = pyStr(a)
	}
	angle := strings.Join(angleParts, ".")

	background, err := hashToRGB(pop(opts, "background", nil), "background")
	if err != nil {
		return "", err
	}
	color, err := hashToRGB(pop(opts, "color", nil), "color")
	if err != nil {
		return "", err
	}

	base := buildArray(pop(opts, "transformation", nil))
	var named any
	hasDict := false
	for _, b := range base {
		if _, ok := b.(map[string]any); ok {
			hasDict = true
		}
	}
	var chain []string
	if hasDict {
		for _, b := range base {
			var sub string
			if m, ok := b.(map[string]any); ok {
				sub, err = generateTransformation(copyMap(m))
			} else {
				sub, err = generateTransformation(map[string]any{"transformation": b})
			}
			if err != nil {
				return "", err
			}
			chain = append(chain, sub)
		}
	} else {
		n, err := joinStrings(base, ".", "transformation")
		if err != nil {
			return "", err
		}
		named = n
	}

	effect := pop(opts, "effect", nil)
	switch e := effect.(type) {
	case []any, []string:
		items := buildArray(e)
		parts := make([]string, len(items))
		for i, x := range items {
			parts[i] = pyStr(x)
		}
		effect = strings.Join(parts, ":")
	case map[string]any:
		if len(e) == 0 {
			return "", errPy("effect is an empty mapping", "Pass effect as NAME or NAME:VALUE")
		}
		// Python takes the first item; a mapping with one item has no ambiguity.
		k := sortedKeys(e)[0]
		effect = k + ":" + pyStr(e[k])
	}

	border := pop(opts, "border", nil)
	if b, ok := border.(map[string]any); ok {
		c, ok := get(b, "color", "black").(string)
		if !ok {
			return "", errType("border color", "a string")
		}
		border = pyStr(get(b, "width", 2)) + "px_solid_" + strings.ReplaceAll(c, "#", "rgb:")
	}

	flags, err := joinStrings(buildArray(pop(opts, "flags", nil)), ".", "flags")
	if err != nil {
		return "", err
	}
	dpr := pop(opts, "dpr", nil)
	duration := normRange(pop(opts, "duration", nil))

	soRaw := pop(opts, "start_offset", nil)
	startOffset := normAutoRange(soRaw)
	if startOffset == nil {
		startOffset = soRaw
	}
	eoRaw := pop(opts, "end_offset", nil)
	endOffset := normRange(eoRaw)
	if endOffset == nil {
		endOffset = eoRaw
	}
	if offset := splitRange(pop(opts, "offset", nil)); offset != nil {
		startOffset = normAutoRange(offset[0])
		endOffset = normRange(offset[1])
	}

	videoCodec, err := processVideoCodec(pop(opts, "video_codec", nil))
	if err != nil {
		return "", err
	}
	aspectRatio := pop(opts, "aspect_ratio", nil)

	overlay, err := processLayer(pop(opts, "overlay", nil), "overlay")
	if err != nil {
		return "", err
	}
	underlay, err := processLayer(pop(opts, "underlay", nil), "underlay")
	if err != nil {
		return "", err
	}
	ifValue := pop(opts, "if", nil)
	if ifValue != nil {
		ifValue = normalizeExpression(ifValue)
	}
	customFunction, err := processCustomFunction(pop(opts, "custom_function", nil))
	if err != nil {
		return "", err
	}
	customPre, err := processCustomPreFunction(pop(opts, "custom_pre_function", nil))
	if err != nil {
		return "", err
	}
	fps, err := processFps(pop(opts, "fps", nil))
	if err != nil {
		return "", err
	}
	ki, err := processKi(pop(opts, "keyframe_interval", nil))
	if err != nil {
		return "", err
	}
	radius, err := processRadius(pop(opts, "radius", nil))
	if err != nil {
		return "", err
	}

	params := map[string]any{
		"a":   normalizeExpression(angle),
		"ar":  normalizeExpression(aspectRatio),
		"b":   background,
		"bo":  border,
		"c":   crop,
		"co":  color,
		"dpr": normalizeExpression(dpr),
		"du":  normalizeExpression(duration),
		"e":   normalizeExpression(effect),
		"eo":  normalizeExpression(endOffset),
		"fl":  flags,
		"fn":  pyOr(customFunction, customPre),
		"fps": fps,
		"h":   normalizeExpression(height),
		"ki":  ki,
		"l":   overlay,
		"o":   normalizeExpression(pop(opts, "opacity", nil)),
		"q":   normalizeExpression(pop(opts, "quality", nil)),
		"r":   radius,
		"so":  normalizeExpression(startOffset),
		"t":   named,
		"u":   underlay,
		"w":   normalizeExpression(width),
		"x":   normalizeExpression(pop(opts, "x", nil)),
		"y":   normalizeExpression(pop(opts, "y", nil)),
		"vc":  videoCodec,
		"z":   normalizeExpression(pop(opts, "zoom", nil)),
	}
	for _, p := range simpleParams {
		params[p[0]] = pop(opts, p[1], nil)
	}

	variables := pop(opts, "variables", map[string]any{})
	var varParams []string
	for key, value := range opts {
		if strings.HasPrefix(key, "$") {
			varParams = append(varParams, key+"_"+pyStr(normalizeExpression(pyStr(value))))
		}
	}
	sort.Strings(varParams)
	if truthy(variables) {
		vars, err := variablePairs(variables)
		if err != nil {
			return "", err
		}
		varParams = append(varParams, vars...)
	}
	varString := strings.Join(varParams, ",")

	var sorted []string
	for k, v := range params {
		if truthy(v) || eqZero(v) {
			sorted = append(sorted, k+"_"+pyStr(v))
		}
	}
	sort.Strings(sorted)
	if varString != "" {
		sorted = append([]string{varString}, sorted...)
	}
	if ifValue != nil {
		sorted = append([]string{"if_" + pyStr(ifValue)}, sorted...)
	}
	if raw, ok := opts["raw_transformation"]; ok && (truthy(raw) || eqZero(raw)) {
		s, ok := raw.(string)
		if !ok {
			return "", errType("raw_transformation", "a string")
		}
		sorted = append(sorted, s)
	}

	transformations := append(chain, strings.Join(sorted, ","))
	if truthy(responsiveWidth) {
		rw, err := generateTransformation(map[string]any{"width": "auto", "crop": "limit"})
		if err != nil {
			return "", err
		}
		transformations = append(transformations, rw)
	}
	var kept []string
	for _, t := range transformations {
		if t != "" {
			kept = append(kept, t)
		}
	}
	return strings.Join(kept, "/"), nil
}

// hashToRGB replaces # with rgb: in a colour option, as the SDK does.
func hashToRGB(v any, option string) (any, error) {
	if !truthy(v) {
		return v, nil
	}
	s, ok := v.(string)
	if !ok {
		return nil, errType(option, "a string")
	}
	return strings.ReplaceAll(s, "#", "rgb:"), nil
}

// variablePairs reads the variables option: a list of [name, value] pairs.
func variablePairs(variables any) ([]string, error) {
	var items []any
	switch v := variables.(type) {
	case []any:
		items = v
	case []string:
		items = buildArray(v)
	case map[string]any:
		// Iterating a mapping yields its keys; each key is then indexed.
		for _, k := range sortedKeys(v) {
			items = append(items, k)
		}
	default:
		return nil, errType("variables", "a list of [name, value] pairs")
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		name, value, ok := pair(item)
		if !ok {
			return nil, errType("variables", "a list of [name, value] pairs")
		}
		out = append(out, pyStr(name)+"_"+pyStr(normalizeExpression(pyStr(value))))
	}
	return out, nil
}

// pair is Python's (item[0], item[1]).
func pair(item any) (any, any, bool) {
	switch x := item.(type) {
	case []any:
		if len(x) >= 2 {
			return x[0], x[1], true
		}
	case []string:
		if len(x) >= 2 {
			return x[0], x[1], true
		}
	case string:
		r := []rune(x)
		if len(r) >= 2 {
			return string(r[0]), string(r[1]), true
		}
	}
	return nil, nil, false
}

// splitRange is split_range.
func splitRange(v any) []any {
	switch x := v.(type) {
	case []any, []string:
		items := buildArray(x)
		if len(items) >= 2 {
			return []any{items[0], items[len(items)-1]}
		}
	case string:
		if rangeRE.MatchString(x) {
			parts := strings.SplitN(x, "..", 2)
			return []any{parts[0], parts[1]}
		}
	}
	return nil
}

// normRange is norm_range_value: nil when the value is not a range value.
func normRange(v any) any {
	if v == nil {
		return nil
	}
	m := rangeValueRE.FindStringSubmatch(pyStr(v))
	if m == nil {
		return nil
	}
	if m[3] != "" {
		return m[1] + "p"
	}
	return m[1]
}

// normAutoRange is norm_auto_range_value.
func normAutoRange(v any) any {
	if eqStr(v, "auto") {
		return v
	}
	return normRange(v)
}

// processVideoCodec is process_video_codec_param.
func processVideoCodec(v any) (any, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return v, nil
	}
	codec, ok := m["codec"]
	if !ok {
		return nil, errPy("video_codec has no codec", "Pass video_codec with a codec, for example {\"codec\": \"h264\"}")
	}
	if _, ok := m["profile"]; !ok {
		return codec, nil
	}
	out, err := concat("video_codec", codec, ":", m["profile"])
	if err != nil {
		return nil, err
	}
	if _, ok := m["level"]; !ok {
		return out, nil
	}
	out, err = concat("video_codec", out, ":", m["level"])
	if err != nil {
		return nil, err
	}
	if b, ok := m["b_frames"].(bool); ok && !b {
		out += ":bframes_no"
	}
	return out, nil
}

// concat is Python's a + sep + b for values that must be strings.
func concat(option string, a any, sep string, b any) (string, error) {
	as, ok1 := a.(string)
	bs, ok2 := b.(string)
	if !ok1 || !ok2 {
		return "", errType(option, "strings")
	}
	return as + sep + bs, nil
}

// processRadius is process_radius.
func processRadius(v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	switch x := v.(type) {
	case []any, []string:
		items := buildArray(x)
		if len(items) < 1 || len(items) > 4 {
			return nil, errPy("radius takes one to four values", "Pass radius as one to four values")
		}
		parts := make([]any, len(items))
		for i, it := range items {
			parts[i] = normalizeExpression(it)
		}
		return joinStrings(parts, ":", "radius")
	}
	return normalizeExpression(pyStr(v)), nil
}

// processFps is process_fps.
func processFps(v any) (any, error) {
	switch x := v.(type) {
	case []any, []string:
		items := buildArray(x)
		parts := make([]any, len(items))
		for i, it := range items {
			parts[i] = normalizeExpression(it)
		}
		return joinStrings(parts, "-", "fps")
	}
	return v, nil
}

// processKi is process_ki.
func processKi(v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	if _, ok := v.(string); ok {
		return v, nil
	}
	if !isNumber(v) {
		return nil, errPy("keyframe_interval must be a number or a string", "Pass keyframe_interval as a positive number")
	}
	f, _ := numberValue(v)
	if f <= 0 {
		return nil, errPy("keyframe_interval must be greater than zero", "Pass keyframe_interval as a positive number")
	}
	return pyFloatRepr(f), nil
}

// processCustomFunction is process_custom_function.
func processCustomFunction(v any) (any, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return v, nil
	}
	ft := m["function_type"]
	source := m["source"]
	if eqStr(ft, "remote") {
		s, ok := source.(string)
		if !ok {
			return nil, errType("custom_function source", "a string")
		}
		source = base64urlEncode(s)
	}
	return joinStrings([]any{ft, source}, ":", "custom_function")
}

// processCustomPreFunction is process_custom_pre_function.
func processCustomPreFunction(v any) (any, error) {
	value, err := processCustomFunction(v)
	if err != nil {
		return nil, err
	}
	if truthy(value) {
		return "pre:" + pyStr(value), nil
	}
	return nil, nil
}

// base64urlEncode is the SDK's base64url_encode: URL-safe, padding kept.
func base64urlEncode(s string) string {
	return base64.URLEncoding.EncodeToString([]byte(s))
}

// layerKeywords is __LAYER_KEYWORD_PARAMS: option and its default, nil for None.
var layerKeywords = []struct {
	name string
	def  any
}{
	{"font_weight", "normal"}, {"font_style", "normal"}, {"text_decoration", "none"},
	{"text_align", nil}, {"stroke", "none"},
}

// processTextOptions is __process_text_options.
func processTextOptions(layer map[string]any, param string) (any, error) {
	textStyle := pyStr(get(layer, "text_style", ""))
	if textStyle != "" && !isSpace(textStyle) {
		return textStyle, nil
	}
	fontFamily := layer["font_family"]
	fontSize := layer["font_size"]
	var keywords []any
	for _, kw := range layerKeywords {
		v := layer[kw.name]
		if v == nil {
			continue
		}
		if s, ok := kw.def.(string); ok && eqStr(v, s) {
			continue
		}
		keywords = append(keywords, v)
	}
	for _, kw := range [][2]string{{"letter_spacing", "letter_spacing_"}, {"line_spacing", "line_spacing_"},
		{"font_antialiasing", "antialias_"}, {"font_hinting", "hinting_"}} {
		if v := layer[kw[0]]; v != nil {
			keywords = append(keywords, kw[1]+pyStr(v))
		}
	}
	if fontSize == nil && fontFamily == nil && len(keywords) == 0 {
		return nil, nil
	}
	if fontFamily == nil {
		return nil, errPy("text in "+param+" needs font_family", "Add font_family to the "+param+" text")
	}
	if fontSize == nil {
		return nil, errPy("text in "+param+" needs font_size", "Add font_size to the "+param+" text")
	}
	parts := []string{pyStr(fontFamily), pyStr(fontSize)}
	for _, k := range keywords {
		parts = append(parts, pyStr(k))
	}
	return strings.Join(parts, "_"), nil
}

// processLayer is process_layer, for overlay and underlay.
func processLayer(v any, param string) (any, error) {
	if s, ok := v.(string); ok {
		var resourceType, url string
		runes := []rune(s)
		head := string(runes[:min(len(runes), 12)])
		switch {
		case strings.HasPrefix(s, "fetch:"):
			url = s[len("fetch:"):]
		case strings.Contains(head, ":fetch:"):
			parts := strings.SplitN(s, ":", 3)
			resourceType, url = parts[0], parts[2]
		default:
			return s, nil
		}
		m := map[string]any{"url": url, "type": "fetch"}
		if resourceType != "" {
			m["resource_type"] = resourceType
		}
		v = m
	}
	layer, ok := v.(map[string]any)
	if !ok {
		return v, nil
	}
	resourceType := layer["resource_type"]
	text := layer["text"]
	typ := layer["type"]
	publicID := layer["public_id"]
	format := layer["format"]
	fetchURL := layer["url"]
	var components []any

	if text != nil && resourceType == nil {
		resourceType = "text"
	}
	if truthy(fetchURL) && typ == nil {
		typ = "fetch"
	}
	if publicID != nil && format != nil {
		pid, err := concat(param+" public_id", publicID, ".", format)
		if err != nil {
			return nil, err
		}
		publicID = pid
	}
	if publicID == nil && !eqStr(resourceType, "text") && !eqStr(typ, "fetch") {
		return nil, errPy(param+" needs a public_id", "Add public_id to the "+param)
	}
	if resourceType != nil && !eqStr(resourceType, "image") {
		components = append(components, resourceType)
	}
	if typ != nil && !eqStr(typ, "upload") {
		components = append(components, typ)
	}

	switch {
	case eqStr(resourceType, "text") || eqStr(resourceType, "subtitles"):
		if publicID == nil && text == nil {
			return nil, errPy(param+" needs text or a public_id", "Add text or public_id to the "+param)
		}
		textOptions, err := processTextOptions(layer, param)
		if err != nil {
			return nil, err
		}
		if textOptions != nil {
			components = append(components, textOptions)
		}
		if publicID != nil {
			pid, ok := publicID.(string)
			if !ok {
				return nil, errType(param+" public_id", "a string")
			}
			components = append(components, strings.ReplaceAll(pid, "/", ":"))
		}
		if text != nil {
			t, ok := text.(string)
			if !ok {
				return nil, errType(param+" text", "a string")
			}
			components = append(components, encodeLayerText(t))
		}
	case eqStr(typ, "fetch"):
		u, ok := fetchURL.(string)
		if !ok {
			return nil, errType(param+" url", "a string")
		}
		components = append(components, base64urlEncode(u))
	default:
		pid, ok := publicID.(string)
		if !ok {
			return nil, errType(param+" public_id", "a string")
		}
		components = append(components, strings.ReplaceAll(pid, "/", ":"))
	}
	return joinStrings(components, ":", param)
}

// encodeLayerText escapes overlay text, leaving $(name) variables as they are.
func encodeLayerText(text string) string {
	var b strings.Builder
	last := 0
	escape := func(part string) string {
		return smartEscape(smartEscape(part, unsafeCommaSlash), unsafeDefault)
	}
	for _, loc := range varNameRE.FindAllStringIndex(text, -1) {
		b.WriteString(escape(text[last:loc[0]]))
		b.WriteString(text[loc[0]:loc[1]])
		last = loc[1]
	}
	b.WriteString(escape(text[last:]))
	return b.String()
}

// ifOperators is IF_OPERATORS, in the order the SDK's pattern tries them.
var ifOperators = [][2]string{
	{"||", "or"}, {">=", "gte"}, {"<=", "lte"}, {"&&", "and"}, {"!=", "ne"}, {">", "gt"},
	{"=", "eq"}, {"<", "lt"}, {"/", "div"}, {"-", "sub"}, {"+", "add"}, {"*", "mul"}, {"^", "pow"},
}

// predefinedVars is PREDEFINED_VARS, in the SDK's order.
var predefinedVars = [][2]string{
	{"aspect_ratio", "ar"}, {"aspectRatio", "ar"}, {"current_page", "cp"}, {"currentPage", "cp"},
	{"face_count", "fc"}, {"faceCount", "fc"}, {"height", "h"}, {"initial_aspect_ratio", "iar"},
	{"initialAspectRatio", "iar"}, {"trimmed_aspect_ratio", "tar"}, {"trimmedAspectRatio", "tar"},
	{"initial_height", "ih"}, {"initialHeight", "ih"}, {"initial_width", "iw"},
	{"initialWidth", "iw"}, {"page_count", "pc"}, {"pageCount", "pc"}, {"page_x", "px"},
	{"pageX", "px"}, {"page_y", "py"}, {"pageY", "py"}, {"tags", "tags"}, {"width", "w"},
	{"duration", "du"}, {"initial_duration", "idu"}, {"initialDuration", "idu"},
	{"illustration_score", "ils"}, {"illustrationScore", "ils"}, {"context", "ctx"},
}

func translateName(name string) string {
	for _, op := range ifOperators {
		if op[0] == name {
			return op[1]
		}
	}
	for _, v := range predefinedVars {
		if v[0] == name {
			return v[1]
		}
	}
	return name
}

// normalizeExpression is normalize_expression. A quoted string (!...!) and a
// false value come back unchanged; anything else comes back as a string.
func normalizeExpression(v any) any {
	s := pyStr(v)
	if len(s) >= 3 && s[0] == '!' && s[len(s)-1] == '!' && !strings.Contains(s[1:len(s)-1], "\n") {
		return v
	}
	if !truthy(v) {
		return v
	}
	return spaceUnderRE.ReplaceAllString(translateExpression(s), "_")
}

// translateExpression applies the SDK's replaceRE with translate_if. The
// pattern uses lookahead and lookbehind, which Go's regexp lacks, so it is
// matched by hand, trying the alternatives in the pattern's order at each
// position as Python's engine does.
func translateExpression(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if n, rep := matchExpressionAt(s, i); n > 0 {
			b.WriteString(rep)
			i += n
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func matchExpressionAt(s string, i int) (int, string) {
	rest := s[i:]
	for _, op := range ifOperators {
		n := len(op[0])
		if strings.HasPrefix(rest, op[0]) && n < len(rest) && (rest[n] == ' ' || rest[n] == '_') {
			return n, op[1]
		}
	}
	if rest[0] == '$' {
		j := 1
		for j < len(rest) && rest[j] == '_' {
			j++
		}
		k := j
		for k < len(rest) && rest[k] != '_' && rest[k] != ' ' {
			k++
		}
		if k > j {
			return k, translateName(rest[:k])
		}
	}
	if i == 0 || (s[i-1] != '$' && s[i-1] != ':') {
		for _, v := range predefinedVars {
			if strings.HasPrefix(rest, v[0]) {
				return len(v[0]), v[1]
			}
		}
	}
	return 0, ""
}
