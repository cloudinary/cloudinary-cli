package summary

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// This file is a hand-written checker for contracts/summary-line.schema.json, so the tests need
// no JSON Schema module. It checks required keys, types, allowed values, additionalProperties:
// false, minItems, minLength, minimum/maximum and the ok/error if-then-else.

var schemaCodes = []string{
	"INTERNAL", "USAGE", "AUTH_MISSING", "AUTH_INVALID", "FORBIDDEN", "NOT_FOUND",
	"CONFLICT", "API", "NETWORK", "RATE_LIMITED", "TIMEOUT", "IO", "PARTIAL", "CANCELLED",
}

// schemaErrors returns every way obj breaks the summary-line schema; nil means it is valid.
func schemaErrors(obj map[string]any) []string {
	var errs []string
	add := func(format string, a ...any) { errs = append(errs, fmt.Sprintf(format, a...)) }

	allowed(obj, "", []string{"ok", "completed", "dry_run", "outcome", "error", "items", "warnings", "tips", "next_actions"}, add)
	ok, hasOK := obj["ok"]
	if !hasOK {
		add("missing required key ok")
	} else if _, isBool := ok.(bool); !isBool {
		add("ok is not a boolean")
	}
	if v, has := obj["dry_run"]; has && v != true {
		add("dry_run is not the constant true")
	}
	if v, has := obj["completed"]; has && (v != true || ok != false) {
		add("completed is not the constant true on a failure")
	}
	if v, has := obj["outcome"]; has {
		if _, done := obj["completed"]; !done {
			add("outcome is present without completed")
		}
		if s, isStr := v.(string); !isStr || s == "" {
			add("outcome is not a non-empty string")
		}
	}
	_, hasError := obj["error"]
	if ok == false && !hasError {
		add("ok is false but error is missing")
	}
	if ok != false && hasError {
		add("error is present but ok is not false")
	}
	if v, has := obj["error"]; has {
		checkError(v, add)
	}
	if v, has := obj["items"]; has {
		m, isObj := v.(map[string]any)
		if !isObj {
			add("items is not an object")
		} else {
			allowed(m, "items.", []string{"total", "succeeded", "failed"}, add)
			for _, k := range []string{"total", "succeeded", "failed"} {
				checkInt(m, "items.", k, true, 0, math.MaxInt, add)
			}
		}
	}
	for _, k := range []string{"warnings", "tips"} {
		if v, has := obj[k]; has {
			arr := checkArray(v, k, add)
			for i, s := range arr {
				if _, isStr := s.(string); !isStr {
					add("%s[%d] is not a string", k, i)
				}
			}
		}
	}
	if v, has := obj["next_actions"]; has {
		for i, a := range checkArray(v, "next_actions", add) {
			checkAction(a, fmt.Sprintf("next_actions[%d].", i), add)
		}
	}
	return errs
}

func checkError(v any, add func(string, ...any)) {
	m, isObj := v.(map[string]any)
	if !isObj {
		add("error is not an object")
		return
	}
	allowed(m, "error.", []string{"code", "exit_code", "message", "fix", "http_status", "api_message", "retry_after", "request_id"}, add)
	if c, has := m["code"]; !has {
		add("missing required key error.code")
	} else if s, isStr := c.(string); !isStr || !slices.Contains(schemaCodes, s) {
		add("error.code %v is not in the enum", c)
	}
	checkInt(m, "error.", "exit_code", true, 1, math.MaxInt, add)
	checkString(m, "error.", "message", true, 1, add)
	checkString(m, "error.", "fix", true, 1, add)
	checkInt(m, "error.", "http_status", false, 100, 599, add)
	checkString(m, "error.", "api_message", false, 0, add)
	checkInt(m, "error.", "retry_after", false, 0, math.MaxInt, add)
	if v, has := m["request_id"]; has {
		if s, isStr := v.(string); !isStr || !requestIDPattern.MatchString(s) {
			add("error.request_id %v does not match %s", v, requestIDPattern)
		}
	}
}

// requestIDPattern is the schema's pattern for error.request_id.
var requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

func checkAction(v any, prefix string, add func(string, ...any)) {
	m, isObj := v.(map[string]any)
	if !isObj {
		add("%s is not an object", strings.TrimSuffix(prefix, "."))
		return
	}
	allowed(m, prefix, []string{"command", "kind", "description"}, add)
	checkString(m, prefix, "command", true, 1, add)
	if k, has := m["kind"]; !has {
		add("missing required key %skind", prefix)
	} else if k != "run" && k != "template" && k != "human" {
		add("%skind %v is not in the enum", prefix, k)
	}
	checkString(m, prefix, "description", false, 0, add)
}

// allowed reports keys of m that are not in keys (additionalProperties: false).
func allowed(m map[string]any, prefix string, keys []string, add func(string, ...any)) {
	for k := range m {
		if !slices.Contains(keys, k) {
			add("unknown key %s%s", prefix, k)
		}
	}
}

func checkArray(v any, name string, add func(string, ...any)) []any {
	arr, isArr := v.([]any)
	if !isArr {
		add("%s is not an array", name)
		return nil
	}
	if len(arr) < 1 {
		add("%s is empty (minItems 1)", name)
	}
	return arr
}

func checkInt(m map[string]any, prefix, key string, required bool, lo, hi int, add func(string, ...any)) {
	v, has := m[key]
	if !has {
		if required {
			add("missing required key %s%s", prefix, key)
		}
		return
	}
	f, isNum := v.(float64)
	if !isNum || f != math.Trunc(f) {
		add("%s%s is not an integer", prefix, key)
		return
	}
	if f < float64(lo) || f > float64(hi) {
		add("%s%s %v is outside [%d, %d]", prefix, key, f, lo, hi)
	}
}

func checkString(m map[string]any, prefix, key string, required bool, minLen int, add func(string, ...any)) {
	v, has := m[key]
	if !has {
		if required {
			add("missing required key %s%s", prefix, key)
		}
		return
	}
	s, isStr := v.(string)
	if !isStr {
		add("%s%s is not a string", prefix, key)
		return
	}
	if len([]rune(s)) < minLen {
		add("%s%s is shorter than %d", prefix, key, minLen)
	}
}

// decodeLine parses a summary line into a generic object.
func decodeLine(t *testing.T, line string) map[string]any {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal([]byte(line), &obj); err != nil {
		t.Fatalf("summary line %q is not a JSON object: %v", line, err)
	}
	return obj
}

func TestSchemaCheckerRejectsBadObjects(t *testing.T) {
	cases := map[string]string{
		"missing ok":             `{}`,
		"ok not bool":            `{"ok":"yes"}`,
		"ok false without error": `{"ok":false}`,
		"ok true with error":     `{"ok":true,"error":{"code":"USAGE","exit_code":2,"message":"m","fix":"f"}}`,
		"unknown key":            `{"ok":true,"extra":1}`,
		"unknown error key":      `{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":"m","fix":"f","x":1}}`,
		"bad kind":               `{"ok":true,"next_actions":[{"command":"cld errors","kind":"maybe"}]}`,
		"empty command":          `{"ok":true,"next_actions":[{"command":"","kind":"run"}]}`,
		"empty warnings":         `{"ok":true,"warnings":[]}`,
		"empty next actions":     `{"ok":true,"next_actions":[]}`,
		"exit_code 0":            `{"ok":false,"error":{"code":"USAGE","exit_code":0,"message":"m","fix":"f"}}`,
		"unknown code":           `{"ok":false,"error":{"code":"OOPS","exit_code":1,"message":"m","fix":"f"}}`,
		"empty message":          `{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":"","fix":"f"}}`,
		"missing fix":            `{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":"m"}}`,
		"http_status 42":         `{"ok":false,"error":{"code":"API","exit_code":6,"message":"m","fix":"f","http_status":42}}`,
		"negative retry_after":   `{"ok":false,"error":{"code":"RATE_LIMITED","exit_code":8,"message":"m","fix":"f","retry_after":-1}}`,
		"empty request_id":       `{"ok":false,"error":{"code":"API","exit_code":6,"message":"m","fix":"f","request_id":""}}`,
		"request_id with space":  `{"ok":false,"error":{"code":"API","exit_code":6,"message":"m","fix":"f","request_id":"a b"}}`,
		"request_id not string":  `{"ok":false,"error":{"code":"API","exit_code":6,"message":"m","fix":"f","request_id":1}}`,
		"request_id too long":    `{"ok":false,"error":{"code":"API","exit_code":6,"message":"m","fix":"f","request_id":"` + strings.Repeat("a", 129) + `"}}`,
		"dry_run false":          `{"ok":true,"dry_run":false}`,
		"items missing failed":   `{"ok":true,"items":{"total":1,"succeeded":1}}`,
		"items negative":         `{"ok":true,"items":{"total":-1,"succeeded":0,"failed":0}}`,
		"warning not a string":   `{"ok":true,"warnings":[1]}`,
		"completed on success":   `{"ok":true,"completed":true}`,
		"completed false":        `{"ok":false,"completed":false,"error":{"code":"USAGE","exit_code":2,"message":"m","fix":"f"}}`,
		"outcome alone":          `{"ok":false,"outcome":"o","error":{"code":"USAGE","exit_code":2,"message":"m","fix":"f"}}`,
		"empty outcome":          `{"ok":false,"completed":true,"outcome":"","error":{"code":"USAGE","exit_code":2,"message":"m","fix":"f"}}`,
	}
	for name, line := range cases {
		if errs := schemaErrors(decodeLine(t, line)); len(errs) == 0 {
			t.Errorf("%s: checker accepted %s", name, line)
		}
	}
}

func TestSchemaCheckerAcceptsFullObject(t *testing.T) {
	line := `{"ok":false,"completed":true,"dry_run":true,"outcome":"o","error":{"code":"RATE_LIMITED","exit_code":8,"message":"m","fix":"f","http_status":429,"api_message":"","retry_after":0,"request_id":"0123456789abcdef0123456789abcdef"},"items":{"total":0,"succeeded":0,"failed":0},"warnings":["w"],"tips":["t"],"next_actions":[{"command":"c","kind":"human","description":""}]}`
	if errs := schemaErrors(decodeLine(t, line)); len(errs) != 0 {
		t.Errorf("checker rejected a valid line: %v", errs)
	}
}
