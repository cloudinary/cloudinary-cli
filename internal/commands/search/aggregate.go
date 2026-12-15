package search

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
)

// parseAggregate is the old CLI's parse_aggregate for one -a value
// (cloudinary_cli/utils/search_utils.py):
//
//   - a value starting with "{" (after trimming) is a full JSON object with a "type" key;
//   - a value with ":" is "type:range,range,...", each range "<key>_<from>-<to>" with either
//     bound optional, numbers written as ints when whole, else as floats;
//   - anything else is the attribute name, as a string.
//
// A malformed value is USAGE.
func parseAggregate(s string) (any, error) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "{") {
		dec := json.NewDecoder(bytes.NewReader([]byte(s)))
		dec.UseNumber()
		var m map[string]any
		if err := dec.Decode(&m); err != nil || dec.More() {
			return nil, aggregateError(s, "is not valid JSON")
		}
		if _, ok := m["type"]; !ok {
			return nil, aggregateError(s, "has no \"type\" key")
		}
		return m, nil
	}
	typ, rangeStr, found := strings.Cut(s, ":")
	if !found {
		return s, nil
	}
	ranges := []any{}
	for _, part := range strings.Split(rangeStr, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		key, value, ok := strings.Cut(part, "_")
		if !ok {
			return nil, aggregateError(s, fmt.Sprintf("has a range %q without _ between key and value", part))
		}
		value = strings.TrimSpace(value)
		from, to, ok := strings.Cut(value, "-")
		if !ok {
			return nil, aggregateError(s, fmt.Sprintf("has a range %q without - between from and to", part))
		}
		r := map[string]any{"key": strings.TrimSpace(key)}
		for _, b := range []struct{ name, text string }{{"from", from}, {"to", to}} {
			n, present, err := pyNumber(b.text)
			if err != nil {
				return nil, aggregateError(s, fmt.Sprintf("has an invalid %s value in range %q", b.name, part))
			}
			if present {
				r[b.name] = n
			}
		}
		ranges = append(ranges, r)
	}
	return object{{"type", strings.TrimSpace(typ)}, {"ranges", ranges}}, nil
}

// pyNumber is parse_numeric_value: empty is absent; else float(text), as an int when whole.
func pyNumber(text string) (any, bool, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, false, nil
	}
	f, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return nil, false, err
	}
	if f == math.Trunc(f) && !math.IsInf(f, 0) && math.Abs(f) < 1e18 {
		return int64(f), true, nil
	}
	return f, true, nil
}

func aggregateError(value, why string) error {
	return assets.UsageError(fmt.Sprintf("-a %s %s.", value, why),
		"Pass -a with an attribute (format), a range form (bytes:small_-500000,large_500000-), or a JSON object with a type key.")
}
