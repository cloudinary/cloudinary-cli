package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// This file reads the YAML subset the release files use (the workflows and .goreleaser.yaml)
// into a tree, so tests can assert exact values per key instead of searching text. It is not a
// general YAML parser and adds no module: block mappings and sequences by indentation, "- key:
// value" items, plain, single- and double-quoted scalars (escapes \\, \", \n and \t only),
// trailing comments, literal block scalars ("|" and "|-"), one-line flow sequences ("[a, "b"]")
// and flow mappings ("{}", "{a: b}"). Anything else is an error, so the reader cannot silently
// misread a file: any byte that is not printable ASCII or a newline, anywhere, comments included
// (tabs, carriage returns, control characters, and all non-ASCII, such as U+0085 and U+2028,
// which YAML treats as line breaks); other escapes; anchors, aliases, tags, merge keys, quoted
// or complex keys, folded, "|+" and multi-line plain scalars, a second document, duplicate keys,
// and a line at an unexpected indent. It is a security control: the tests that use it pin what
// the release workflow and .goreleaser.yaml say.

// ymap is a mapping that keeps its keys' order.
type ymap struct {
	keys []string
	vals map[string]any
}

func (m *ymap) get(k string) (any, bool) {
	v, ok := m.vals[k]
	return v, ok
}

// yamlParser holds the lines and the position of one parse.
type yamlParser struct {
	lines []string
	i     int
	virt  map[int]yline // "- key: v" items, re-read as "key: v" at a deeper indent
}

type yline struct {
	indent int
	text   string
}

var yamlKey = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_.-]*):(?: (.*)|)$`)

// parseYAML parses text, or returns an error naming the line it cannot read.
func parseYAML(text string) (root any, err error) {
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(yamlError); ok {
				root, err = nil, e
				return
			}
			panic(r)
		}
	}()
	line := 1
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c == '\n' {
			line++
			continue
		}
		if c < 0x20 || c > 0x7e {
			return nil, yamlError(fmt.Sprintf("line %d: byte 0x%02x: only printable ASCII and newlines are read", line, c))
		}
	}
	p := &yamlParser{lines: strings.Split(text, "\n"), virt: map[int]yline{}}
	j := p.peek()
	if j < 0 {
		return &ymap{vals: map[string]any{}}, nil
	}
	ind, _ := p.at(j)
	root = p.block(ind)
	if j := p.peek(); j >= 0 {
		p.fail(j, "unexpected content after the document")
	}
	return root, nil
}

type yamlError string

func (e yamlError) Error() string { return string(e) }

func (p *yamlParser) fail(n int, msg string) {
	panic(yamlError(fmt.Sprintf("line %d: %s: %q", n+1, msg, p.lines[n])))
}

// at returns line n's indent and content.
func (p *yamlParser) at(n int) (int, string) {
	if v, ok := p.virt[n]; ok {
		return v.indent, v.text
	}
	l := strings.TrimRight(p.lines[n], " ")
	c := strings.TrimLeft(l, " ")
	if strings.HasPrefix(c, "\t") {
		p.fail(n, "a tab in the indentation")
	}
	return len(l) - len(c), c
}

// peek returns the next line that is not blank or a comment, from p.i, or -1.
func (p *yamlParser) peek() int {
	for n := p.i; n < len(p.lines); n++ {
		if _, ok := p.virt[n]; ok {
			return n
		}
		c := strings.TrimSpace(p.lines[n])
		if c == "" || strings.HasPrefix(c, "#") {
			continue
		}
		return n
	}
	return -1
}

func isItem(text string) bool { return text == "-" || strings.HasPrefix(text, "- ") }

// block parses the mapping or sequence that starts at the next line, at indent ind.
func (p *yamlParser) block(ind int) any {
	j := p.peek()
	if _, text := p.at(j); isItem(text) {
		return p.seq(ind)
	}
	return p.mapping(ind)
}

func (p *yamlParser) mapping(ind int) *ymap {
	m := &ymap{vals: map[string]any{}}
	for {
		j := p.peek()
		if j < 0 {
			return m
		}
		li, text := p.at(j)
		if li < ind || (li == ind && isItem(text)) {
			return m
		}
		if li > ind {
			p.fail(j, "unexpected indent")
		}
		k := yamlKey.FindStringSubmatch(text)
		if k == nil {
			p.fail(j, "not a key: value line")
		}
		if _, dup := m.vals[k[1]]; dup {
			p.fail(j, "duplicate key "+k[1])
		}
		p.i = j + 1
		m.keys = append(m.keys, k[1])
		m.vals[k[1]] = p.value(j, ind, k[2])
	}
}

func (p *yamlParser) seq(ind int) []any {
	out := []any{}
	for {
		j := p.peek()
		if j < 0 {
			return out
		}
		li, text := p.at(j)
		if li != ind || !isItem(text) {
			if li > ind {
				p.fail(j, "unexpected indent")
			}
			return out
		}
		item := strings.TrimLeft(strings.TrimPrefix(text, "-"), " ")
		switch {
		case item == "" || strings.HasPrefix(item, "#"):
			p.i = j + 1
			out = append(out, p.value(j, ind, ""))
		case yamlKey.MatchString(item):
			p.virt[j] = yline{ind + len(text) - len(item), item}
			p.i = j
			out = append(out, p.mapping(ind+len(text)-len(item)))
		default:
			p.i = j + 1
			out = append(out, p.scalar(j, item))
		}
	}
}

// value parses what follows "key:" on line n (rest), for a key at indent ind.
func (p *yamlParser) value(n, ind int, rest string) any {
	rest = strings.TrimSpace(rest)
	switch {
	case rest == "" || strings.HasPrefix(rest, "#"):
		j := p.peek()
		if j < 0 {
			return ""
		}
		li, text := p.at(j)
		if li > ind {
			return p.block(li)
		}
		if li == ind && isItem(text) {
			return p.seq(ind)
		}
		return ""
	case rest == "|" || rest == "|-" || strings.HasPrefix(rest, "| #") || strings.HasPrefix(rest, "|- #"):
		return p.literal(n, ind, strings.HasPrefix(rest, "|-"))
	case strings.HasPrefix(rest, "&") || strings.HasPrefix(rest, "*") || strings.HasPrefix(rest, "!") ||
		strings.HasPrefix(rest, ">"):
		p.fail(n, "anchors, aliases, tags and folded scalars are not supported")
	}
	return p.scalar(n, rest)
}

// literal reads a literal block scalar under the key on line n.
func (p *yamlParser) literal(n, ind int, strip bool) string {
	var body []string
	block := -1
	k := n + 1
	for ; k < len(p.lines); k++ {
		l := p.lines[k]
		if strings.TrimSpace(l) == "" {
			body = append(body, "")
			continue
		}
		c := strings.TrimLeft(l, " ")
		li := len(l) - len(c)
		if li <= ind {
			break
		}
		if block < 0 {
			block = li
		}
		if li < block {
			p.fail(k, "a block scalar line less indented than its first line")
		}
		body = append(body, strings.TrimRight(l[block:], " "))
	}
	for len(body) > 0 && body[len(body)-1] == "" {
		body = body[:len(body)-1]
		k--
	}
	// Move past the block, blank lines after it included.
	for k < len(p.lines) && strings.TrimSpace(p.lines[k]) == "" {
		k++
	}
	p.i = k
	s := strings.Join(body, "\n")
	if !strip && s != "" {
		s += "\n"
	}
	return s
}

// scalar reads one scalar, a flow sequence or a flow mapping, without its trailing comment.
func (p *yamlParser) scalar(n int, s string) any {
	s = strings.TrimSpace(s)
	switch {
	case strings.HasPrefix(s, "["):
		end := strings.LastIndex(s, "]")
		if end < 0 || strings.TrimSpace(trimComment(s[end+1:])) != "" {
			p.fail(n, "a flow sequence must end on its line")
		}
		out := []any{}
		for _, item := range splitFlow(s[1:end]) {
			if item = strings.TrimSpace(item); item != "" {
				out = append(out, p.scalar(n, item))
			}
		}
		return out
	case strings.HasPrefix(s, "{"):
		end := strings.LastIndex(s, "}")
		if end < 0 || strings.TrimSpace(trimComment(s[end+1:])) != "" {
			p.fail(n, "a flow mapping must end on its line")
		}
		m := &ymap{vals: map[string]any{}}
		for _, item := range splitFlow(s[1:end]) {
			if item = strings.TrimSpace(item); item == "" {
				continue
			}
			k, v, ok := strings.Cut(item, ": ")
			if !ok {
				p.fail(n, "not a key: value pair in a flow mapping")
			}
			m.keys = append(m.keys, k)
			m.vals[k] = p.scalar(n, v)
		}
		return m
	case strings.HasPrefix(s, `"`):
		var b strings.Builder
		for i := 1; i < len(s); i++ {
			switch c := s[i]; {
			case c == '\\' && i+1 < len(s):
				i++
				switch s[i] {
				case 'n':
					b.WriteByte('\n')
				case 't':
					b.WriteByte('\t')
				case '\\', '"':
					b.WriteByte(s[i])
				default:
					p.fail(n, fmt.Sprintf("the escape \\%c is not read", s[i]))
				}
			case c == '"':
				if strings.TrimSpace(trimComment(s[i+1:])) != "" {
					p.fail(n, "text after a quoted scalar")
				}
				return b.String()
			default:
				b.WriteByte(c)
			}
		}
		p.fail(n, "an unterminated double-quoted scalar")
	case strings.HasPrefix(s, "'"):
		var b strings.Builder
		for i := 1; i < len(s); i++ {
			if s[i] == '\'' {
				if i+1 < len(s) && s[i+1] == '\'' {
					b.WriteByte('\'')
					i++
					continue
				}
				if strings.TrimSpace(trimComment(s[i+1:])) != "" {
					p.fail(n, "text after a quoted scalar")
				}
				return b.String()
			}
			b.WriteByte(s[i])
		}
		p.fail(n, "an unterminated single-quoted scalar")
	case strings.HasPrefix(s, "&") || strings.HasPrefix(s, "*") || strings.HasPrefix(s, "!") || strings.HasPrefix(s, "|") ||
		strings.HasPrefix(s, ">") || strings.HasPrefix(s, "%") || strings.HasPrefix(s, "@") || strings.HasPrefix(s, "`"):
		p.fail(n, "a scalar this reader does not support")
	}
	return strings.TrimSpace(trimComment(s))
}

// trimComment cuts a plain scalar at " #".
func trimComment(s string) string {
	if strings.HasPrefix(s, "#") {
		return ""
	}
	if i := strings.Index(s, " #"); i >= 0 {
		return s[:i]
	}
	return s
}

// splitFlow splits a flow collection's inside at commas outside quotes.
func splitFlow(s string) []string {
	var out []string
	var quote byte
	start := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == ',':
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// readYAML parses a file, failing the test when it cannot.
func readYAML(t *testing.T, path string) any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return mustYAML(t, path, string(data))
}

func mustYAML(t *testing.T, name, text string) any {
	t.Helper()
	root, err := parseYAML(text)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return root
}

// yget follows a path of mapping keys (strings) and sequence indexes (ints). ok is false when a
// step is missing or of the wrong kind.
func yget(node any, path ...any) (any, bool) {
	for _, step := range path {
		switch s := step.(type) {
		case string:
			m, ok := node.(*ymap)
			if !ok {
				return nil, false
			}
			if node, ok = m.get(s); !ok {
				return nil, false
			}
		case int:
			l, ok := node.([]any)
			if !ok || s < 0 || s >= len(l) {
				return nil, false
			}
			node = l[s]
		}
	}
	return node, true
}

// ystr returns the scalar at path, or "" when it is missing or not a scalar.
func ystr(node any, path ...any) string {
	v, _ := yget(node, path...)
	s, _ := v.(string)
	return s
}

// ykeys returns a mapping's keys in order, or nil.
func ykeys(node any, path ...any) []string {
	v, _ := yget(node, path...)
	if m, ok := v.(*ymap); ok {
		return slices.Clone(m.keys)
	}
	return nil
}

// yflat flattens a tree into "path=value" lines, sorted, with sequence items numbered
// (builds[0].flags[1]=-trimpath); an empty mapping or sequence is "path={}" or "path=[]".
func yflat(node any) []string {
	var out []string
	var walk func(string, any)
	walk = func(path string, n any) {
		switch v := n.(type) {
		case *ymap:
			if len(v.keys) == 0 {
				out = append(out, path+"={}")
			}
			for _, k := range v.keys {
				p := k
				if path != "" {
					p = path + "." + k
				}
				walk(p, v.vals[k])
			}
		case []any:
			if len(v) == 0 {
				out = append(out, path+"=[]")
			}
			for i, item := range v {
				walk(fmt.Sprintf("%s[%d]", path, i), item)
			}
		case string:
			out = append(out, path+"="+v)
		}
	}
	walk("", node)
	slices.Sort(out)
	return out
}

// TestYAMLSubset checks the reader on the constructs the release files use, and that it
// refuses what it cannot read rather than misreading it.
func TestYAMLSubset(t *testing.T) {
	doc := `# a comment
name: release   # trailing
on:
  push:
    tags: ["v*"]
  workflow_dispatch:
permissions: {}
env:
  A: 'it''s'
  B: "a \"q\" # not a comment"
jobs:
  one:
    needs: [a, b]
    steps:
      - uses: x/y@1 # v1
        with:
          k: false
      - name: Run
        run: |
          echo "a: b" # kept
            indented

          last
      - plain item
    list:
    - same-indent item
`
	root := mustYAML(t, "doc", doc)
	want := []string{
		`env.A=it's`, `env.B=a "q" # not a comment`, `jobs.one.list[0]=same-indent item`,
		`jobs.one.needs[0]=a`, `jobs.one.needs[1]=b`,
		`jobs.one.steps[0].uses=x/y@1`, `jobs.one.steps[0].with.k=false`,
		`jobs.one.steps[1].name=Run`, "jobs.one.steps[1].run=echo \"a: b\" # kept\n  indented\n\nlast\n",
		`jobs.one.steps[2]=plain item`,
		`name=release`, `on.push.tags[0]=v*`, `on.workflow_dispatch=`, `permissions={}`,
	}
	if got := yflat(root); !slices.Equal(got, want) {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}
	if got := ykeys(root); !slices.Equal(got, []string{"name", "on", "permissions", "env", "jobs"}) {
		t.Errorf("keys %q", got)
	}
	if got := ystr(mustYAML(t, "escapes", `a: "q\"b\\c\nd\te"`+"\n"), "a"); got != "q\"b\\c\nd\te" {
		t.Errorf("escapes read as %q", got)
	}
	for name, bad := range map[string]string{
		"duplicate key":           "a: 1\na: 2\n",
		"unexpected indent":       "a:\n  b: 1\n   c: 2\n",
		"anchor":                  "a: &x 1\n",
		"alias":                   "a: *x\n",
		"tag":                     "a: !!str 1\n",
		"folded scalar":           "a: >\n  b\n",
		"keep chomping":           "a: |+\n  b\n",
		"unclosed flow":           "a: [1, 2\n",
		"text after a quote":      "a: 'x' y\n",
		"sequence then key":       "- a\nb: 1\n",
		"not a key":               "a b\n",
		"unterminated quote":      "a: \"x\n",
		"merge key":               "a:\n  <<: {b: 1}\n",
		"quoted key":              "\"a\": 1\n",
		"complex key":             "? a\n: 1\n",
		"multi-line plain scalar": "a: b\n  c\n",
		"second document":         "a: 1\n---\nb: 2\n",
		"document end":            "a: 1\n...\n",
		"escape \\N":              "a: \"$EVE\\NT\"\n",
		"escape \\e":              "name: \"r\\elease\"\n",
		"escape \\x":              "a: \"\\x41\"\n",
		"escape \\u":              "a: \"\\u0041\"\n",
		"tab in indentation":      "a:\n\tb: 1\n",
		"tab in a value":          "a: b\tc\n",
		"tab in a comment":        "# x\ty\na: 1\n",
		"carriage return":         "a: 1\r\nb: 2\r\n",
		"control character":       "a: b\x1bc\n",
		"DEL":                     "a: b\x7fc\n",
		"non-ASCII letter":        "jobs:\n  g\u00e4tes:\n    x: 1\n",
		"U+2028 in a comment":     "jobs:\n  gates:\n    # note\u2028    continue-on-error: true\n    x: 1\n",
		"U+0085 in a comment":     "jobs:\n  draft:\n    # note\u0085    environment: signing\n    x: 1\n",
		"non-ASCII in a block":    "a: |\n  caf\u00e9\n",
		"byte-order mark":         "\ufeffa: 1\n",
	} {
		if _, err := parseYAML(bad); err == nil {
			t.Errorf("%s: %q parsed, want an error", name, bad)
		}
	}
}

// stepID names a workflow step: its name, else "uses:" and its action without the version,
// followed by " if: <condition>" when it has one.
func stepID(step any) string {
	id := ystr(step, "name")
	if id == "" {
		action, _, _ := strings.Cut(ystr(step, "uses"), "@")
		id = "uses:" + action
	}
	if c := ystr(step, "if"); c != "" {
		id += " if: " + c
	}
	return id
}

// readerFiles are the files the release tests read with this reader.
var readerFiles = []string{"public/.github/workflows/release.yml", "public/.github/workflows/ci.yml", ".goreleaser.yaml"}

// readerFile returns a reader file's path from cmd/cld: public/.github/workflows/<name> here,
// .github/workflows/<name> in the public tree.
func readerFile(t *testing.T, rel string) string {
	t.Helper()
	p := filepath.Join("..", "..", filepath.FromSlash(rel))
	if _, err := os.Stat(p); err == nil {
		return p
	}
	alt := filepath.Join("..", "..", filepath.FromSlash(strings.TrimPrefix(rel, "public/")))
	if _, err := os.Stat(alt); err != nil {
		t.Fatalf("neither %s nor %s exists", rel, strings.TrimPrefix(rel, "public/"))
	}
	return alt
}

// TestWorkflowFilesASCII: the public workflows and .goreleaser.yaml are printable ASCII and
// newlines only, so nothing in them can read one way to a person or this reader and another to
// GitHub or goreleaser.
func TestWorkflowFilesASCII(t *testing.T) {
	for _, rel := range readerFiles {
		data, err := os.ReadFile(readerFile(t, rel))
		if err != nil {
			t.Fatal(err)
		}
		line := 1
		for _, c := range data {
			if c == '\n' {
				line++
			} else if c < 0x20 || c > 0x7e {
				t.Errorf("%s:%d: byte 0x%02x: not printable ASCII", rel, line, c)
			}
		}
	}
}

// pyyamlFlat is a Python script that reads one YAML file with PyYAML and prints yflat's lines as
// a JSON list (YAML 1.1's "on" key, read as true, is named back; booleans, numbers and nulls are
// written as this reader reads them). Exit 3: PyYAML is not importable.
const pyyamlFlat = `import json, sys
try:
    import yaml
except ImportError:
    sys.exit(3)
def norm(v):
    if v is True:
        return "true"
    if v is False:
        return "false"
    if v is None:
        return ""
    if isinstance(v, (int, float)):
        return str(v)
    return v
out = []
def walk(path, n):
    if isinstance(n, dict):
        if not n:
            out.append(path + "={}")
        for k, v in n.items():
            k = "on" if k is True else norm(k)
            walk(k if path == "" else path + "." + k, v)
    elif isinstance(n, list):
        if not n:
            out.append(path + "=[]")
        for i, v in enumerate(n):
            walk("%s[%d]" % (path, i), v)
    else:
        out.append(path + "=" + norm(n))
with open(sys.argv[1], encoding="ascii") as f:
    docs = list(yaml.safe_load_all(f))
if len(docs) != 1:
    sys.exit("not one document")
walk("", docs[0])
print(json.dumps(sorted(out)))
`

// requirePyYAMLEnv, set to 1, makes TestYAMLSubsetMatchesPyYAML fail instead of skipping where
// python3 or PyYAML is missing. The public CI sets it, so the comparison runs there.
const requirePyYAMLEnv = "CLD_REQUIRE_PYYAML"

// TestYAMLSubsetMatchesPyYAML compares this reader with PyYAML on the files it reads, when
// PyYAML is importable (no dependency is added for it): both must read the same keys and
// values. Without PyYAML it skips, unless CLD_REQUIRE_PYYAML=1, which makes that a failure.
func TestYAMLSubsetMatchesPyYAML(t *testing.T) {
	skip := func(why string) {
		t.Helper()
		if os.Getenv(requirePyYAMLEnv) == "1" {
			t.Fatalf("%s, and %s=1 requires the comparison: install PyYAML for python3", why, requirePyYAMLEnv)
		}
		t.Skip(why + ": the reader is not compared with PyYAML")
	}
	if _, err := exec.LookPath("python3"); err != nil {
		skip("python3 is not installed")
		return
	}
	for _, rel := range readerFiles {
		path := readerFile(t, rel)
		out, err := exec.Command("python3", "-I", "-c", pyyamlFlat, path).Output()
		var ee *exec.ExitError
		if errors.As(err, &ee) && ee.ExitCode() == 3 {
			skip("PyYAML is not importable here")
			return
		}
		if err != nil {
			t.Fatalf("%s: PyYAML: %v", rel, err)
		}
		var want []string
		if err := json.Unmarshal(out, &want); err != nil {
			t.Fatal(err)
		}
		got := yflat(readYAML(t, path))
		if !slices.Equal(got, want) {
			for _, l := range got {
				if !slices.Contains(want, l) {
					t.Errorf("%s: this reader has %q, PyYAML not", rel, l)
				}
			}
			for _, l := range want {
				if !slices.Contains(got, l) {
					t.Errorf("%s: PyYAML has %q, this reader not", rel, l)
				}
			}
		}
	}
}
