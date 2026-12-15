package apicmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/cloudinary/cloudinary-cli/v2/internal/api/ops"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications/wait"
)

// helpFlagSchema is the flag definition of the help schema: testdata/contracts/help.schema.json,
// a copy of the contract's (internal/cli's TestContractSchemaCopies keeps the two equal).
type helpFlagSchema struct {
	Required   []string `json:"required"`
	Properties struct {
		Name struct {
			Pattern string `json:"pattern"`
		} `json:"name"`
		Type struct {
			Enum []string `json:"enum"`
		} `json:"type"`
	} `json:"properties"`
}

func loadHelpFlagSchema(t *testing.T) helpFlagSchema {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "contracts", "help.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Defs struct {
			Flag helpFlagSchema `json:"flag"`
		} `json:"$defs"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Defs.Flag
}

// TestWaitHelp: the text help and the JSON help of the five operations say they take --wait
// and what finishes it (the rules table's line), with --wait and --no-verify among the flags
// as the help schema describes a flag; no other operation says anything about --wait.
// (internal/cli's TestHelpJSONEveryCommand validates every operation's whole JSON help.)
func TestWaitHelp(t *testing.T) {
	t.Parallel()
	schema := loadHelpFlagSchema(t)
	namePattern := regexp.MustCompile(schema.Properties.Name.Pattern)
	if !slices.Contains(schema.Properties.Type.Enum, "bool") {
		t.Fatalf("the help schema has no bool flag type: %v", schema.Properties.Type.Enum)
	}
	root := BuildAll(testBinder())
	for i := range ops.Operations {
		op := &ops.Operations[i]
		cmd, _, err := root.Find([]string{op.Group, op.Name})
		if err != nil {
			t.Fatal(err)
		}
		w, offered := wait.Supported(op.ID)
		text, _ := HelpText(cmd, HelpRequest{})
		summary, _ := JSONSummary(cmd)
		keep, _, _ := HelpFlags(cmd, HelpRequest{})
		if !offered {
			if strings.Contains(text, "--wait") || strings.Contains(summary, "--wait") || keep("--"+flagWait) {
				t.Errorf("%s: help mentions --wait, which it does not offer", op.ID)
			}
			continue
		}
		if !strings.Contains(text, "\n"+w.Help+"\n") {
			t.Errorf("%s: text help lacks %q:\n%s", op.ID, w.Help, text)
		}
		if !strings.Contains(summary, w.Help) {
			t.Errorf("%s: JSON summary %q lacks %q", op.ID, summary, w.Help)
		}
		for _, name := range []string{flagWait, flagNoVerify} {
			f := cmd.Flags().Lookup(name)
			if f == nil || !keep("--"+name) {
				t.Errorf("%s: JSON help does not list --%s", op.ID, name)
				continue
			}
			if !namePattern.MatchString("--"+name) || f.Value.Type() != "bool" || strings.TrimSpace(f.Usage) == "" {
				t.Errorf("%s: --%s does not fit the help schema's flag (type %s, usage %q)", op.ID, name, f.Value.Type(), f.Usage)
			}
			if !regexp.MustCompile(`\n  --` + name + ` +\S`).MatchString(text) {
				t.Errorf("%s: text help does not list --%s:\n%s", op.ID, name, text)
			}
		}
		if u := cmd.Flags().Lookup(flagWait).Usage; !strings.Contains(u, "24 hours") || !strings.Contains(u, "TIMEOUT") {
			t.Errorf("%s: --wait help %q says nothing of the resume route or the 24 hours", op.ID, u)
		}
	}
}
