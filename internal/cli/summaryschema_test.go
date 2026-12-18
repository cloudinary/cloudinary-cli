package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/repotest"
)

// This file is a hand-written checker for contracts/summary-line.schema.json, so the contract
// tests need no JSON Schema module. TestSummarySchemaCodes ties its code enum to the schema file.

// summarySchemaPath is the summary-line schema, relative to this package: a copy of the
// contract's, which TestContractSchemaCopies keeps byte for byte equal to it.
var summarySchemaPath = filepath.Join("..", "..", "testdata", "contracts", "summary-line.schema.json")

// contractSchemas maps each schema copied into testdata/contracts to the contract file it
// copies. The contracts are in the internal repository only (the public export leaves specs/
// out), so the tests read the copies, and TestContractSchemaCopies checks them where it can.
var contractSchemas = map[string]string{
	"summary-line.schema.json": filepath.Join("..", "..", "specs", "001-core-contract", "contracts", "summary-line.schema.json"),
	"help.schema.json":         filepath.Join("..", "..", "specs", "001-core-contract", "contracts", "help.schema.json"),
}

// TestContractSchemaCopies requires each copy in testdata/contracts to equal its contract
// file, byte for byte. Where the contracts are absent (the public tree) it skips, saying so:
// the copies are then the only schemas there are.
func TestContractSchemaCopies(t *testing.T) {
	t.Parallel()
	for name, contract := range contractSchemas {
		want := repotest.ReadInternal(t, filepath.Join("..", ".."), contract, "the copies in testdata/contracts against the contracts")
		got, err := os.ReadFile(filepath.Join("..", "..", "testdata", "contracts", name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("testdata/contracts/%s differs from %s: copy the contract file over it", name, contract)
		}
	}
}

// checkSummaryLine reports the first way line breaks the summary-line schema; nil means it is
// valid. line is one JSON object on a single line, without the trailing newline.
func checkSummaryLine(line string) error {
	if strings.ContainsAny(line, "\r\n") {
		return errors.New("not a single line")
	}
	dec := json.NewDecoder(strings.NewReader(line))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return fmt.Errorf("not a JSON object: %v", err)
	}
	if obj == nil {
		return errors.New("not a JSON object: null")
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("more than one JSON value")
	}

	if err := onlyKeys(obj, "", "ok", "completed", "dry_run", "outcome", "error", "items", "warnings", "tips", "next_actions"); err != nil {
		return err
	}
	okVal, has := obj["ok"]
	if !has {
		return errors.New("missing required key ok")
	}
	ok, isBool := okVal.(bool)
	if !isBool {
		return fmt.Errorf("ok is %v, not a boolean", okVal)
	}
	if v, has := obj["dry_run"]; has && v != true {
		return fmt.Errorf("dry_run is %v, not the constant true", v)
	}
	// completed (the command's work was done; only its output failed) is the constant true,
	// on a failure only; outcome is a non-empty string, with completed only.
	if v, has := obj["completed"]; has && (v != true || ok) {
		return fmt.Errorf("completed is %v with ok %v; want the constant true, with ok false", v, ok)
	}
	if v, has := obj["outcome"]; has {
		if _, done := obj["completed"]; !done {
			return errors.New("outcome is present without completed")
		}
		if s, isStr := v.(string); !isStr || s == "" {
			return fmt.Errorf("outcome is %v, not a non-empty string", v)
		}
	}
	errVal, hasError := obj["error"]
	switch {
	case !ok && !hasError:
		return errors.New("ok is false but error is missing")
	case ok && hasError:
		return errors.New("ok is true but error is present")
	case hasError:
		if err := checkSummaryError(errVal); err != nil {
			return err
		}
	}
	if v, has := obj["items"]; has {
		m, isObj := v.(map[string]any)
		if !isObj {
			return errors.New("items is not an object")
		}
		if err := onlyKeys(m, "items.", "total", "succeeded", "failed"); err != nil {
			return err
		}
		for _, k := range []string{"total", "succeeded", "failed"} {
			if err := intKey(m, "items.", k, true, 0, -1); err != nil {
				return err
			}
		}
	}
	for _, k := range []string{"warnings", "tips"} {
		if v, has := obj[k]; has {
			arr, err := nonEmptyArray(v, k)
			if err != nil {
				return err
			}
			for i, s := range arr {
				if _, isStr := s.(string); !isStr {
					return fmt.Errorf("%s[%d] is not a string", k, i)
				}
			}
		}
	}
	if v, has := obj["next_actions"]; has {
		arr, err := nonEmptyArray(v, "next_actions")
		if err != nil {
			return err
		}
		for i, a := range arr {
			prefix := fmt.Sprintf("next_actions[%d].", i)
			m, isObj := a.(map[string]any)
			if !isObj {
				return fmt.Errorf("next_actions[%d] is not an object", i)
			}
			if err := onlyKeys(m, prefix, "command", "kind", "description"); err != nil {
				return err
			}
			if err := stringKey(m, prefix, "command", true, 1); err != nil {
				return err
			}
			kind, has := m["kind"]
			if !has {
				return fmt.Errorf("missing required key %skind", prefix)
			}
			if kind != "run" && kind != "template" && kind != "human" {
				return fmt.Errorf("%skind %v is not run, template or human", prefix, kind)
			}
			if err := stringKey(m, prefix, "description", false, 0); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkSummaryError(v any) error {
	m, isObj := v.(map[string]any)
	if !isObj {
		return errors.New("error is not an object")
	}
	if err := onlyKeys(m, "error.", "code", "exit_code", "message", "fix", "http_status", "api_message", "retry_after", "request_id"); err != nil {
		return err
	}
	code, has := m["code"]
	if !has {
		return errors.New("missing required key error.code")
	}
	if s, isStr := code.(string); !isStr || !slices.Contains(registryCodes(), s) {
		return fmt.Errorf("error.code %v is not a registry code", code)
	}
	if err := intKey(m, "error.", "exit_code", true, 1, -1); err != nil {
		return err
	}
	if err := stringKey(m, "error.", "message", true, 1); err != nil {
		return err
	}
	if err := stringKey(m, "error.", "fix", true, 1); err != nil {
		return err
	}
	if err := intKey(m, "error.", "http_status", false, 100, 599); err != nil {
		return err
	}
	if err := stringKey(m, "error.", "api_message", false, 0); err != nil {
		return err
	}
	if err := intKey(m, "error.", "retry_after", false, 0, -1); err != nil {
		return err
	}
	if v, has := m["request_id"]; has {
		if s, isStr := v.(string); !isStr || !requestIDPattern.MatchString(s) {
			return fmt.Errorf("error.request_id %v does not match %s", v, requestIDPattern)
		}
	}
	return nil
}

// requestIDPattern is the schema's pattern for error.request_id.
var requestIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

// onlyKeys reports a key of m that is not in keys (additionalProperties: false).
func onlyKeys(m map[string]any, prefix string, keys ...string) error {
	for k := range m {
		if !slices.Contains(keys, k) {
			return fmt.Errorf("unknown key %s%s", prefix, k)
		}
	}
	return nil
}

// intKey checks that m[key] is an integer in [lo, hi]; hi < 0 means no maximum.
func intKey(m map[string]any, prefix, key string, required bool, lo, hi int64) error {
	v, has := m[key]
	if !has {
		if required {
			return fmt.Errorf("missing required key %s%s", prefix, key)
		}
		return nil
	}
	num, isNum := v.(json.Number)
	if !isNum {
		return fmt.Errorf("%s%s is %v, not an integer", prefix, key, v)
	}
	n, err := num.Int64()
	if err != nil {
		return fmt.Errorf("%s%s is %s, not an integer", prefix, key, num)
	}
	if n < lo || (hi >= 0 && n > hi) {
		return fmt.Errorf("%s%s %d is out of range", prefix, key, n)
	}
	return nil
}

func stringKey(m map[string]any, prefix, key string, required bool, minLen int) error {
	v, has := m[key]
	if !has {
		if required {
			return fmt.Errorf("missing required key %s%s", prefix, key)
		}
		return nil
	}
	s, isStr := v.(string)
	if !isStr {
		return fmt.Errorf("%s%s is %v, not a string", prefix, key, v)
	}
	if len([]rune(s)) < minLen {
		return fmt.Errorf("%s%s is shorter than %d", prefix, key, minLen)
	}
	return nil
}

func nonEmptyArray(v any, name string) ([]any, error) {
	arr, isArr := v.([]any)
	if !isArr {
		return nil, fmt.Errorf("%s is not an array", name)
	}
	if len(arr) == 0 {
		return nil, fmt.Errorf("%s is empty", name)
	}
	return arr, nil
}

// TestSummarySchemaCodes requires the schema file's code enum to equal the registry, in order,
// so checkSummaryLine (which checks against the registry) cannot drift from the contract.
func TestSummarySchemaCodes(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(summarySchemaPath)
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties struct {
			Error struct {
				Properties struct {
					Code struct {
						Enum []string `json:"enum"`
					} `json:"code"`
				} `json:"properties"`
			} `json:"error"`
		} `json:"properties"`
	}
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(&schema); err != nil {
		t.Fatalf("%s: %v", summarySchemaPath, err)
	}
	if got, want := schema.Properties.Error.Properties.Code.Enum, registryCodes(); !slices.Equal(got, want) {
		t.Errorf("schema code enum %q, registry %q", got, want)
	}
}

// TestSummarySchemaChecker proves checkSummaryLine accepts the contract's examples and rejects
// a line breaking each rule once.
func TestSummarySchemaChecker(t *testing.T) {
	t.Parallel()
	valid := []string{
		// The contract's summary line examples.
		`{"ok":true}`,
		`{"ok":true,"dry_run":true,"next_actions":[{"command":"cld errors","kind":"run"}]}`,
		`{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":"Input needed: name.","fix":"Pass --name <value>."}}`,
		`{"ok":false,"error":{"code":"NOT_FOUND","exit_code":4,"message":"Asset not found.","fix":"Check the name; list what exists.","http_status":404,"api_message":"Resource not found - shoes"}}`,
		`{"ok":false,"error":{"code":"API","exit_code":6,"message":"The API failed (HTTP 500): General Error.","fix":"Retry in a moment; the server failed.","http_status":500,"api_message":"General Error","request_id":"0123456789abcdef0123456789abcdef"}}`,
		`{"ok":false,"error":{"code":"PARTIAL","exit_code":11,"message":"2 of 5 items failed.","fix":"Retry only the failed items listed."},"items":{"total":5,"succeeded":3,"failed":2}}`,
		// Every optional key at once.
		`{"ok":false,"completed":true,"dry_run":true,"outcome":"o","error":{"code":"RATE_LIMITED","exit_code":8,"message":"m","fix":"f","http_status":429,"api_message":"","retry_after":0,"request_id":"0123456789abcdef0123456789abcdef"},` +
			`"items":{"total":0,"succeeded":0,"failed":0},"warnings":["w"],"tips":["t"],"next_actions":[{"command":"c","kind":"human","description":""}]}`,
	}
	for _, line := range valid {
		if err := checkSummaryLine(line); err != nil {
			t.Errorf("rejected a valid line %s: %v", line, err)
		}
	}

	const e = `"code":"USAGE","exit_code":2,"message":"m","fix":"f"`
	invalid := []struct{ name, line string }{
		{"not JSON", `ok`},
		{"array", `[{"ok":true}]`},
		{"null", `null`},
		{"two objects", `{"ok":true}{"ok":true}`},
		{"two lines", "{\"ok\":true,\n\"tips\":[\"t\"]}"},
		{"missing ok", `{}`},
		{"ok not bool", `{"ok":"false","error":{` + e + `}}`},
		{"unknown key", `{"ok":true,"extra":1}`},
		{"dry_run false", `{"ok":true,"dry_run":false}`},
		{"completed on success", `{"ok":true,"completed":true}`},
		{"completed false", `{"ok":false,"completed":false,"error":{` + e + `}}`},
		{"outcome without completed", `{"ok":false,"outcome":"o","error":{` + e + `}}`},
		{"empty outcome", `{"ok":false,"completed":true,"outcome":"","error":{` + e + `}}`},
		{"outcome not string", `{"ok":false,"completed":true,"outcome":1,"error":{` + e + `}}`},
		{"ok false without error", `{"ok":false}`},
		{"ok true with error", `{"ok":true,"error":{` + e + `}}`},
		{"error not object", `{"ok":false,"error":"USAGE"}`},
		{"unknown error key", `{"ok":false,"error":{` + e + `,"x":1}}`},
		{"missing code", `{"ok":false,"error":{"exit_code":2,"message":"m","fix":"f"}}`},
		{"unknown code", `{"ok":false,"error":{"code":"OOPS","exit_code":2,"message":"m","fix":"f"}}`},
		{"missing exit_code", `{"ok":false,"error":{"code":"USAGE","message":"m","fix":"f"}}`},
		{"exit_code 0", `{"ok":false,"error":{"code":"USAGE","exit_code":0,"message":"m","fix":"f"}}`},
		{"exit_code fraction", `{"ok":false,"error":{"code":"USAGE","exit_code":2.5,"message":"m","fix":"f"}}`},
		{"exit_code string", `{"ok":false,"error":{"code":"USAGE","exit_code":"2","message":"m","fix":"f"}}`},
		{"empty message", `{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":"","fix":"f"}}`},
		{"missing message", `{"ok":false,"error":{"code":"USAGE","exit_code":2,"fix":"f"}}`},
		{"empty fix", `{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":"m","fix":""}}`},
		{"missing fix", `{"ok":false,"error":{"code":"USAGE","exit_code":2,"message":"m"}}`},
		{"http_status 99", `{"ok":false,"error":{` + e + `,"http_status":99}}`},
		{"http_status 600", `{"ok":false,"error":{` + e + `,"http_status":600}}`},
		{"api_message not string", `{"ok":false,"error":{` + e + `,"api_message":1}}`},
		{"negative retry_after", `{"ok":false,"error":{` + e + `,"retry_after":-1}}`},
		{"empty request_id", `{"ok":false,"error":{` + e + `,"request_id":""}}`},
		{"request_id with escape", `{"ok":false,"error":{` + e + `,"request_id":"a\u001b[31m"}}`},
		{"request_id not string", `{"ok":false,"error":{` + e + `,"request_id":7}}`},
		{"request_id too long", `{"ok":false,"error":{` + e + `,"request_id":"` + strings.Repeat("0", 129) + `"}}`},
		{"items not object", `{"ok":true,"items":5}`},
		{"items missing failed", `{"ok":true,"items":{"total":1,"succeeded":1}}`},
		{"items extra key", `{"ok":true,"items":{"total":1,"succeeded":1,"failed":0,"skipped":0}}`},
		{"items negative", `{"ok":true,"items":{"total":-1,"succeeded":0,"failed":0}}`},
		{"warnings empty", `{"ok":true,"warnings":[]}`},
		{"warnings not array", `{"ok":true,"warnings":"w"}`},
		{"warning not string", `{"ok":true,"warnings":[1]}`},
		{"tips empty", `{"ok":true,"tips":[]}`},
		{"tip not string", `{"ok":true,"tips":[null]}`},
		{"next_actions empty", `{"ok":true,"next_actions":[]}`},
		{"next action not object", `{"ok":true,"next_actions":["cld errors"]}`},
		{"next action missing command", `{"ok":true,"next_actions":[{"kind":"run"}]}`},
		{"next action empty command", `{"ok":true,"next_actions":[{"command":"","kind":"run"}]}`},
		{"next action missing kind", `{"ok":true,"next_actions":[{"command":"c"}]}`},
		{"next action bad kind", `{"ok":true,"next_actions":[{"command":"c","kind":"maybe"}]}`},
		{"next action description not string", `{"ok":true,"next_actions":[{"command":"c","kind":"run","description":1}]}`},
		{"next action extra key", `{"ok":true,"next_actions":[{"command":"c","kind":"run","x":1}]}`},
	}
	for _, c := range invalid {
		if err := checkSummaryLine(c.line); err == nil {
			t.Errorf("%s: accepted %s", c.name, c.line)
		}
	}
}
