// Command gen generates internal/api/ops/ops_gen.go, the table of API operations, from the
// vendored API descriptions in internal/api/spec and the hand-written overlay there.
//
// Run it with `go generate ./internal/api/...` or `go run ./internal/api/gen`. It finds
// the module root from the working directory, so both work. The output is deterministic:
// the same inputs give the same bytes.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// apiNames are the four descriptions, in SOURCE.json order.
var apiNames = []string{"asset-management", "environment-config", "structured-metadata", "provisioning"}

func main() {
	root, err := moduleRoot()
	if err != nil {
		fail(err)
	}
	specDir := flag.String("spec", filepath.Join(root, "internal", "api", "spec"), "directory with the vendored descriptions, SOURCE.json and overlay.json")
	out := flag.String("out", filepath.Join(root, "internal", "api", "ops", "ops_gen.go"), "file to write")
	summary := flag.Bool("summary", false, "print one line per operation and group to stdout instead of writing the file")
	flag.Parse()

	t, digest, err := load(*specDir)
	if err != nil {
		fail(err)
	}
	if *summary {
		if _, err := os.Stdout.Write(summarize(t)); err != nil {
			fail(err)
		}
		return
	}
	src, err := emit(t, digest)
	if err != nil {
		fail(err)
	}
	if err := os.WriteFile(*out, src, 0o644); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "gen:", err)
	os.Exit(1)
}

// moduleRoot walks up from the working directory to the directory holding go.mod.
func moduleRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no go.mod found above the working directory")
		}
		dir = parent
	}
}

// source is SOURCE.json: each vendored description's version, operation count and SHA-256.
type source struct {
	Files []struct {
		Name       string `json:"name"`
		Source     string `json:"source"`
		Version    string `json:"version"`
		OpenAPI    string `json:"openapi"`
		Operations int    `json:"operations"`
		SHA256     string `json:"sha256"`
	} `json:"files"`
}

// overlay is overlay.json: hand-written corrections and additions to the descriptions.
type overlay struct {
	Comment    string                  `json:"comment"`
	Groups     map[string]groupOverlay `json:"groups"`
	Operations map[string]opOverlay    `json:"operations"`
	// Exclude lists elements the descriptions mark as internal in prose only (what they mark
	// with x-speakeasy-ignore is excluded without an entry): they are not in the table.
	Exclude []excludeOverlay `json:"exclude"`
	// ExtraOperations is reserved for operations the descriptions lack. It is not
	// implemented yet, so the generator rejects a non-empty list.
	ExtraOperations []json.RawMessage `json:"extra_operations"`
}

// excludeOverlay is one entry of overlay.Exclude: an operation, or a property of a schema in
// components/schemas (in every description that has that schema).
type excludeOverlay struct {
	// Why records the reason, such as the description's own wording. Required.
	Why       string `json:"why"`
	Operation string `json:"operation"`
	Schema    string `json:"schema"`
	Property  string `json:"property"`
}

type groupOverlay struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
}

type opOverlay struct {
	// Why records the reason for the entry. The generator does not read it.
	Why           string   `json:"why"`
	Name          string   `json:"name"`
	Aliases       []string `json:"aliases"`
	RemoveAliases []string `json:"remove_aliases"`
	Write         *bool    `json:"write"`
	Destructive   *bool    `json:"destructive"`
	ListKey       *string  `json:"list_key"`
	IDField       *string  `json:"id_field"`
	CursorParam   string   `json:"cursor_param"`
	SecretParams  []string `json:"secret_params"`
	// DropBodyParams are body properties not offered as parameters, because a path
	// parameter of the same name supplies the value.
	DropBodyParams []string `json:"drop_body_params"`
	// BodyFlags gives a body property a different command-line name, when its own name is
	// taken by a path or query parameter.
	BodyFlags  map[string]string `json:"body_flags"`
	ParamOrder []string          `json:"param_order"`
	// ParamHelp replaces a parameter's description where the vendored one misleads. The text
	// is the full description; its first sentence is the short help.
	ParamHelp map[string]string `json:"param_help"`
	// Note is one line the operation's help shows below its summary: something a caller must
	// know that the description does not say.
	Note string `json:"note"`
	// Replaces marks an update that replaces the whole object: the service clears every
	// setting the request leaves out. `cld api` then reads the object first and merges.
	Replaces *replacesOverlay `json:"replaces"`
}

// replacesOverlay is opOverlay.Replaces.
type replacesOverlay struct {
	// Read is the operationId of the GET that returns the object, at the same path.
	Read string `json:"read"`
	// Settings is the member of the read's response that holds the settings; the other
	// members the update takes as parameters are carried over too.
	Settings string `json:"settings"`
	// Noun names the object in outcomes ("upload preset").
	Noun string `json:"noun"`
	// List, when set, is the operationId of the cursor-paged GET, at the parent path, that
	// lists the objects: a merge reads from it the settings the read does not show in full.
	List string `json:"list,omitempty"`
}

func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// generate reads specDir and returns the formatted source of ops_gen.go.
func generate(specDir string) ([]byte, error) {
	t, digest, err := load(specDir)
	if err != nil {
		return nil, err
	}
	return emit(t, digest)
}

// load reads specDir and builds the table; it also returns the descriptions' digest: the
// SHA-256 of the four files, in SOURCE.json order.
func load(specDir string) (*table, string, error) {
	var src source
	data, err := os.ReadFile(filepath.Join(specDir, "SOURCE.json"))
	if err != nil {
		return nil, "", err
	}
	if err := decodeStrict(data, &src); err != nil {
		return nil, "", fmt.Errorf("SOURCE.json: %w", err)
	}
	var ov overlay
	data, err = os.ReadFile(filepath.Join(specDir, "overlay.json"))
	if err != nil {
		return nil, "", err
	}
	if err := decodeStrict(data, &ov); err != nil {
		return nil, "", fmt.Errorf("overlay.json: %w", err)
	}
	var docs []*doc
	h := sha256.New()
	for _, name := range apiNames {
		data, err := os.ReadFile(filepath.Join(specDir, name+".json"))
		if err != nil {
			return nil, "", err
		}
		h.Write(data)
		root, err := parseJSON(data)
		if err != nil {
			return nil, "", fmt.Errorf("%s.json: %w", name, err)
		}
		docs = append(docs, &doc{name: name, root: root})
	}
	t, err := build(docs, &ov)
	if err != nil {
		return nil, "", err
	}
	return t, hex.EncodeToString(h.Sum(nil)), nil
}

// sortedKeys returns the keys of m in order, so errors are deterministic.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
