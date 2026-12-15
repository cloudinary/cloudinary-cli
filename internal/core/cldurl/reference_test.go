package cldurl

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// minReferenceCases stops the replay from passing on an empty or truncated
// fixture.
const minReferenceCases = 2000

// knownMismatches lists cases the port does not reproduce, by id, with the
// reason. It is empty: every case matches. A case is added here only after
// real effort, never to make the test pass, and is reported.
var knownMismatches = map[string]string{}

type referenceFile struct {
	SDK   string          `json:"sdk"`
	Seed  int             `json:"seed"`
	Cases []referenceCase `json:"cases"`
}

type referenceCase struct {
	ID      string          `json:"id"`
	Config  json.RawMessage `json:"config"`
	Source  string          `json:"source"`
	Options json.RawMessage `json:"options"`
	URL     *string         `json:"url"`
	Error   *string         `json:"error"`
}

func decodeNumbers(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return dec.Decode(v)
}

// TestReferenceURLs replays every case the Python SDK produced
// (scripts/gen-reference-cases.py) and compares the URL byte for byte.
func TestReferenceURLs(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "reference", "urls.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file referenceFile
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	if file.SDK != "cloudinary-python 1.47.0" {
		t.Fatalf("fixture SDK = %q, want cloudinary-python 1.47.0", file.SDK)
	}
	if len(file.Cases) < minReferenceCases {
		t.Fatalf("fixture has %d cases, want at least %d", len(file.Cases), minReferenceCases)
	}

	matched, skipped := 0, 0
	for _, c := range file.Cases {
		if reason, ok := knownMismatches[c.ID]; ok {
			skipped++
			t.Logf("%s: known mismatch: %s", c.ID, reason)
			continue
		}
		var cfg Config
		if err := decodeNumbers(c.Config, &cfg); err != nil {
			t.Fatalf("%s: config: %v", c.ID, err)
		}
		opts, err := DecodeOptions(c.Options)
		if err != nil {
			t.Fatalf("%s: options: %v", c.ID, err)
		}
		got, err := Build(cfg, c.Source, opts)
		switch {
		case c.Error != nil:
			if err == nil {
				t.Errorf("%s: source %q options %s: got %q, want an error (%s)", c.ID, c.Source, c.Options, got, *c.Error)
				continue
			}
		case c.URL != nil:
			if err != nil {
				t.Errorf("%s: source %q options %s: error %v, want %q", c.ID, c.Source, c.Options, err, *c.URL)
				continue
			}
			if got != *c.URL {
				t.Errorf("%s: source %q options %s config %s:\n got  %s\n want %s", c.ID, c.Source, c.Options, c.Config, got, *c.URL)
				continue
			}
		default:
			t.Fatalf("%s: case has neither url nor error", c.ID)
		}
		matched++
	}
	t.Logf("matched %d of %d reference cases (%d known mismatches)", matched, len(file.Cases), skipped)
	if len(knownMismatches) != skipped {
		t.Errorf("knownMismatches has %d ids, %d found in the fixture", len(knownMismatches), skipped)
	}
}
