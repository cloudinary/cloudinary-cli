package sign

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// minSignatureCases stops the replay from passing on an empty or truncated fixture.
const minSignatureCases = 250

// signatureFile is testdata/reference/signatures.json, written by scripts/gen-reference-cases.py.
type signatureFile struct {
	SDK        string          `json:"sdk"`
	ProducedBy string          `json:"produced_by"`
	Cases      []signatureCase `json:"cases"`
}

type signatureCase struct {
	ID        string                     `json:"id"`
	Params    map[string]json.RawMessage `json:"params"`
	Secret    string                     `json:"secret"`
	Algorithm string                     `json:"algorithm"`
	Version   int                        `json:"version"`
	Signature string                     `json:"signature"`
}

// fixtureValue turns a JSON parameter value into the Go value a caller would pass to Serialize:
// null is nil, a string a string, a boolean a bool, an integer an int64, a float a float64 and
// an array of strings a []string. Any other shape is an error, so a new kind of value in the
// fixture is noticed rather than skipped.
func fixtureValue(raw json.RawMessage) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	switch x := v.(type) {
	case nil, string, bool:
		return x, nil
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n, nil
		}
		return x.Float64()
	case []any:
		out := make([]string, len(x))
		for i, e := range x {
			s, ok := e.(string)
			if !ok {
				return nil, fmt.Errorf("list element %v is not a string", e)
			}
			out[i] = s
		}
		return out, nil
	}
	return nil, fmt.Errorf("unsupported value %s", raw)
}

// TestReferenceSignatures replays every case in testdata/reference/signatures.json. The fixture
// header says each signature is api_sign_request(cleanup_params(params), secret, algorithm,
// version) from the Python SDK, with params as given before cleanup_params. cleanup_params drops
// None and "" and turns booleans into "1" and "0"; api_string_to_sign then drops every falsy
// value left (0, an empty list) and joins lists with ",". Serialize is exactly that pipeline, so
// each param goes through Serialize and only the kept ones are signed.
func TestReferenceSignatures(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "reference", "signatures.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file signatureFile
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	if file.SDK != "cloudinary-python 1.47.0" {
		t.Fatalf("fixture SDK = %q, want cloudinary-python 1.47.0", file.SDK)
	}
	const producedBy = "signature = cloudinary.utils.api_sign_request(cloudinary.utils.cleanup_params(params), secret, algorithm, version)"
	if file.ProducedBy != producedBy {
		t.Fatalf("fixture produced_by = %q; the pre-processing below assumes %q", file.ProducedBy, producedBy)
	}
	if len(file.Cases) < minSignatureCases {
		t.Fatalf("fixture has %d cases, want at least %d", len(file.Cases), minSignatureCases)
	}
	matched := 0
	for _, c := range file.Cases {
		alg, ok := ParseAlgorithm(c.Algorithm)
		if !ok {
			t.Errorf("%s: unknown algorithm %q", c.ID, c.Algorithm)
			continue
		}
		var params []Param
		bad := false
		for k, raw := range c.Params {
			v, err := fixtureValue(raw)
			if err != nil {
				t.Errorf("%s: param %s: %v", c.ID, k, err)
				bad = true
				break
			}
			if s, keep := Serialize(v); keep {
				params = append(params, Param{Key: k, Value: s})
			}
		}
		if bad {
			continue
		}
		if got := Sign(params, c.Secret, alg, c.Version); got != c.Signature {
			t.Errorf("%s: signature %s, want %s (string to sign %q)", c.ID, got, c.Signature, StringToSign(params, c.Version))
			continue
		}
		matched++
	}
	if matched != len(file.Cases) {
		t.Errorf("matched %d of %d cases, want all", matched, len(file.Cases))
	}
}
