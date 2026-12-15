package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// node is a decoded JSON value that keeps object key order, which the generator needs for
// parameter and field order. encoding/json's map[string]any does not keep it.
type node struct {
	kind  nodeKind
	str   string           // kindString, and the text of kindNumber
	b     bool             // kindBool
	arr   []*node          // kindArray
	keys  []string         // kindObject, in document order
	props map[string]*node // kindObject
}

type nodeKind uint8

const (
	kindNull nodeKind = iota
	kindBool
	kindNumber
	kindString
	kindArray
	kindObject
)

// parseJSON decodes data into a node tree.
func parseJSON(data []byte) (*node, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	n, err := decodeNode(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("trailing data after the JSON value")
	}
	return n, nil
}

func decodeNode(dec *json.Decoder) (*node, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case nil:
		return &node{kind: kindNull}, nil
	case bool:
		return &node{kind: kindBool, b: t}, nil
	case json.Number:
		return &node{kind: kindNumber, str: t.String()}, nil
	case string:
		return &node{kind: kindString, str: t}, nil
	case json.Delim:
		switch t {
		case '[':
			n := &node{kind: kindArray}
			for dec.More() {
				v, err := decodeNode(dec)
				if err != nil {
					return nil, err
				}
				n.arr = append(n.arr, v)
			}
			_, err := dec.Token() // ]
			return n, err
		case '{':
			n := &node{kind: kindObject, props: map[string]*node{}}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k, _ := kt.(string)
				v, err := decodeNode(dec)
				if err != nil {
					return nil, err
				}
				if _, dup := n.props[k]; dup {
					return nil, fmt.Errorf("duplicate key %q", k)
				}
				n.keys = append(n.keys, k)
				n.props[k] = v
			}
			_, err := dec.Token() // }
			return n, err
		}
	}
	return nil, fmt.Errorf("unexpected JSON token %v", tok)
}

// get returns the member key of an object, or nil. It is safe on nil and non-objects.
func (n *node) get(key string) *node {
	if n == nil || n.kind != kindObject {
		return nil
	}
	return n.props[key]
}

// path follows keys through nested objects.
func (n *node) path(keys ...string) *node {
	for _, k := range keys {
		n = n.get(k)
	}
	return n
}

// s returns the string value of n, or "".
func (n *node) s() string {
	if n == nil || n.kind != kindString {
		return ""
	}
	return n.str
}

// isTrue reports whether n is the boolean true.
func (n *node) isTrue() bool { return n != nil && n.kind == kindBool && n.b }

// items returns the elements of an array, or nil.
func (n *node) items() []*node {
	if n == nil || n.kind != kindArray {
		return nil
	}
	return n.arr
}

// scalarString renders a scalar as a string; arrays and objects as compact JSON.
func (n *node) scalarString() string {
	switch n.kind {
	case kindNull:
		return ""
	case kindBool:
		if n.b {
			return "true"
		}
		return "false"
	case kindNumber, kindString:
		return n.str
	}
	var b strings.Builder
	n.writeJSON(&b)
	return b.String()
}

func (n *node) writeJSON(b *strings.Builder) {
	switch n.kind {
	case kindNull:
		b.WriteString("null")
	case kindBool, kindNumber:
		b.WriteString(n.scalarString())
	case kindString:
		q, _ := json.Marshal(n.str)
		b.Write(q)
	case kindArray:
		b.WriteByte('[')
		for i, v := range n.arr {
			if i > 0 {
				b.WriteByte(',')
			}
			v.writeJSON(b)
		}
		b.WriteByte(']')
	case kindObject:
		b.WriteByte('{')
		for i, k := range n.keys {
			if i > 0 {
				b.WriteByte(',')
			}
			q, _ := json.Marshal(k)
			b.Write(q)
			b.WriteByte(':')
			n.props[k].writeJSON(b)
		}
		b.WriteByte('}')
	}
}

// doc is one API description.
type doc struct {
	name string // asset-management, ...
	root *node
	// excluded holds the property schemas the overlay's exclude list names.
	excluded map[*node]bool
}

// ignored reports whether n, or a node its $ref chain reaches, carries x-speakeasy-ignore:
// the SDK generator leaves that element out, and so does this one.
func (d *doc) ignored(n *node) bool {
	for depth := 0; n != nil && depth <= maxRefDepth; depth++ {
		if n.get("x-speakeasy-ignore").isTrue() {
			return true
		}
		ref := n.get("$ref")
		if ref == nil {
			return false
		}
		target, err := d.lookup(ref.s())
		if err != nil {
			return false // deref reports the error
		}
		n = target
	}
	return false
}

// skipProp reports whether a property schema is left out: ignored, or on the exclude list.
func (d *doc) skipProp(raw *node) bool {
	return d.excluded[raw] || d.ignored(raw)
}

// maxRefDepth bounds a chain of $ref, so a cycle fails instead of looping.
const maxRefDepth = 32

// deref follows $ref until it reaches a node without one. Only local references
// ("#/...") are supported.
func (d *doc) deref(n *node) (*node, error) {
	for depth := 0; n != nil; depth++ {
		ref := n.get("$ref")
		if ref == nil {
			return n, nil
		}
		if depth >= maxRefDepth {
			return nil, fmt.Errorf("%s: $ref chain too deep (cycle?) at %s", d.name, ref.s())
		}
		target, err := d.lookup(ref.s())
		if err != nil {
			return nil, err
		}
		n = target
	}
	return nil, nil
}

// lookup resolves a local JSON pointer such as #/components/schemas/x.
func (d *doc) lookup(ref string) (*node, error) {
	if !strings.HasPrefix(ref, "#/") {
		return nil, fmt.Errorf("%s: only local $ref is supported, got %q", d.name, ref)
	}
	n := d.root
	for _, part := range strings.Split(ref[2:], "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		n = n.get(part)
		if n == nil {
			return nil, fmt.Errorf("%s: $ref %q does not resolve", d.name, ref)
		}
	}
	return n, nil
}

// schema is a flattened view of a JSON Schema: $ref followed, allOf merged, and the
// properties of oneOf and anyOf branches collected.
type schema struct {
	types       []string // non-null types, in order; empty when the schema declares none
	format      string
	description string
	deprecated  bool
	enum        []string
	def         *node
	propNames   []string         // in schema order
	props       map[string]*node // raw (unflattened) property schemas
	required    map[string]bool
	items       *node // raw items schema
	isArray     bool
}

func newSchema() *schema {
	return &schema{props: map[string]*node{}, required: map[string]bool{}}
}

func (s *schema) addProp(name string, raw *node) {
	if _, ok := s.props[name]; !ok {
		s.propNames = append(s.propNames, name)
		s.props[name] = raw
	}
}

func (s *schema) hasType(t string) bool {
	for _, x := range s.types {
		if x == t {
			return true
		}
	}
	return false
}

// flatten builds the flattened view of a schema node. visiting guards against cycles
// through allOf, oneOf and anyOf.
func (d *doc) flatten(n *node) (*schema, error) {
	return d.flattenInto(newSchema(), n, map[*node]bool{}, false)
}

// flattenInto merges n into s. In a union branch (oneOf/anyOf) required flags are not
// taken, because a property required by one branch is not required by the operation.
func (d *doc) flattenInto(s *schema, n *node, visiting map[*node]bool, union bool) (*schema, error) {
	n, err := d.deref(n)
	if err != nil || n == nil {
		return s, err
	}
	if visiting[n] {
		return s, nil // a cycle: its properties are already being collected
	}
	if n.get("x-speakeasy-ignore").isTrue() {
		return s, nil // an ignored schema adds nothing
	}
	visiting[n] = true
	defer delete(visiting, n)

	if s.description == "" {
		s.description = n.get("description").s()
	}
	if n.get("deprecated").isTrue() {
		s.deprecated = true
	}
	if s.format == "" {
		s.format = n.get("format").s()
	}
	if s.def == nil {
		s.def = n.get("default")
	}
	if t := n.get("type"); t != nil {
		var ts []string
		if t.kind == kindString {
			ts = []string{t.str}
		} else {
			for _, x := range t.items() {
				ts = append(ts, x.s())
			}
		}
		for _, x := range ts {
			if x != "null" && !s.hasType(x) {
				s.types = append(s.types, x)
			}
		}
	}
	if e := n.get("enum"); e != nil && s.enum == nil {
		for _, v := range e.items() {
			if v.kind != kindNull {
				s.enum = append(s.enum, v.scalarString())
			}
		}
	}
	if c := n.get("const"); c != nil && s.enum == nil && c.kind != kindNull {
		s.enum = []string{c.scalarString()}
	}
	if it := n.get("items"); it != nil && s.items == nil {
		s.items = it
		s.isArray = true
	}
	if s.hasType("array") {
		s.isArray = true
	}
	if !union {
		for _, r := range n.get("required").items() {
			s.required[r.s()] = true
		}
	}
	if p := n.get("properties"); p != nil {
		for _, k := range p.keys {
			if !d.skipProp(p.props[k]) {
				s.addProp(k, p.props[k])
			}
		}
	}
	for _, m := range n.get("allOf").items() {
		if _, err := d.flattenInto(s, m, visiting, union); err != nil {
			return nil, err
		}
	}
	for _, key := range []string{"oneOf", "anyOf"} {
		branches := n.get(key).items()
		if len(branches) == 0 {
			continue
		}
		// Collect each branch's own view to merge types and enums only when they agree.
		var bTypes []string
		agree := true
		var enums []string
		allEnum := true
		for i, b := range branches {
			bs, err := d.flattenInto(newSchema(), b, visiting, true)
			if err != nil {
				return nil, err
			}
			for _, k := range bs.propNames {
				s.addProp(k, bs.props[k])
			}
			if s.items == nil && bs.items != nil {
				s.items = bs.items
			}
			t := strings.Join(bs.types, ",")
			if i == 0 {
				bTypes = bs.types
			} else if t != strings.Join(bTypes, ",") {
				agree = false
			}
			if bs.enum == nil {
				allEnum = false
			}
			enums = append(enums, bs.enum...)
		}
		if len(s.types) == 0 && agree {
			s.types = bTypes
			if s.hasType("array") {
				s.isArray = true
			}
		} else if len(s.types) == 0 {
			s.types = []string{"mixed"}
		}
		if s.enum == nil && allEnum {
			s.enum = dedupe(enums)
		}
	}
	return s, nil
}

func dedupe(xs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range xs {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}
