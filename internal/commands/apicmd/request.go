package apicmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/api/ops"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// input is the checked command line of one run.
type input struct {
	values  []value
	body    []byte // --body, nil when not given
	unknown []Unknown
}

// collect parses and checks every flag of the run: values against their types and enums,
// --body, required parameters, and --to for a download. Every problem is USAGE with its own
// fix, found before anything is sent.
func (o *opCmd) collect(rc *runctx.Context, unknown []Unknown) (input, error) {
	in := input{unknown: unknown}
	for i, p := range o.params {
		v, err := parse(p, o.values[i].raw, o.allowUnknown)
		if err != nil {
			return in, err
		}
		in.values = append(in.values, v)
	}
	help := fmt.Sprintf("Run `%s --help` to see the parameters.", o.path())
	if o.cmd.Flags().Changed(flagBody) {
		body, err := o.readBody(rc)
		if err != nil {
			return in, err
		}
		in.body = body
		if err := o.checkBodyFile(body); err != nil {
			return in, err
		}
		var inBody []string
		for _, v := range in.values {
			if v.isSet && v.p.In == ops.InBody && v.p.Type != ops.TypeFile {
				inBody = append(inBody, "--"+v.p.flag)
			}
		}
		if len(unknown) > 0 && o.op.Encoding != ops.EncNone {
			for _, u := range unknown {
				inBody = append(inBody, "--"+u.Name)
			}
		}
		if len(inBody) > 0 {
			return in, usage(fmt.Sprintf("--%s cannot be used with %s, which also set the body.", flagBody, strings.Join(inBody, ", ")),
				fmt.Sprintf("Put every body parameter in --%s, or drop --%s and use the flags.", flagBody, flagBody))
		}
	} else if o.op.BodyIsArray {
		return in, usage(fmt.Sprintf("%s takes its body as a JSON array, given with --%s.", o.path(), flagBody),
			fmt.Sprintf("Pass the array, for example: %s --%s '[...]'. %s", o.path(), flagBody, help))
	}
	var missing []string
	for _, v := range in.values {
		// --body supplies the body parameters, but never the file.
		if v.p.Required && !v.isSet && (in.body == nil || v.p.In != ops.InBody || v.p.Type == ops.TypeFile) {
			missing = append(missing, "--"+v.p.flag)
		}
	}
	if len(missing) > 0 {
		noun := "a required parameter"
		if len(missing) > 1 {
			noun = "required parameters"
		}
		return in, usage(fmt.Sprintf("%s needs %s: %s.", o.path(), noun, strings.Join(missing, ", ")),
			"Pass "+strings.Join(missing, ", ")+". "+help)
	}
	for _, v := range in.values {
		if err := checkValue(v); err != nil {
			return in, err
		}
	}
	if o.op.Binary && strings.TrimSpace(o.to) == "" {
		return in, usage(fmt.Sprintf("%s returns a file, and needs --%s to say where to save it.", o.path(), flagTo),
			fmt.Sprintf("Pass --%s <path>, for example --%s download.bin.", flagTo, flagTo))
	}
	return in, nil
}

// checkValue rejects a given value that cannot be sent as it is: an empty required value, and a
// path value that is empty, has a "." or ".." segment, or (for a parameter whose slashes are
// kept) an empty segment from a leading, trailing or doubled slash. Any of these would address
// another resource than the one meant, often the whole collection.
func checkValue(v value) error {
	if !v.isSet {
		return nil
	}
	flag := "--" + v.p.flag
	if v.p.In != ops.InPath {
		empty := v.p.Type == ops.TypeArray && len(v.list) == 0 ||
			v.p.Type != ops.TypeArray && strings.TrimSpace(v.one.text) == ""
		if v.p.Required && empty {
			return usage(flag+" is required and was given an empty value.", "Pass a value for "+flag+".")
		}
		return nil
	}
	text := v.one.text
	if strings.TrimSpace(text) == "" {
		return usage(flag+" is part of the path and was given an empty value.",
			"Pass a value for "+flag+"; an empty value would address the whole collection.")
	}
	for _, seg := range strings.Split(text, "/") {
		switch {
		case seg == "." || seg == "..":
			return usage(flag+" has a \".\" or \"..\" segment.",
				"Segments of exactly . or .. are not allowed in a path value; pass the full name.")
		case seg == "" && slashParams[v.p.Name]:
			return usage(flag+" has an empty segment (a leading, trailing or doubled /).",
				"Pass the value without a leading, trailing or doubled /.")
		}
	}
	return nil
}

// checkBodyFile rejects a --body that names an operation's file parameter: a local path given
// there would be sent as text, not uploaded.
func (o *opCmd) checkBodyFile(body []byte) error {
	if body[0] != '{' {
		return nil
	}
	pairs, err := objectPairs(body)
	if err != nil {
		return err
	}
	for _, p := range o.params {
		if p.Type != ops.TypeFile {
			continue
		}
		for _, kv := range pairs {
			if kv.Key == p.Name {
				return usage(fmt.Sprintf("--%s cannot carry %q: the file would be sent as text.", flagBody, p.Name),
					fmt.Sprintf("Pass the file with --%s <path or URL>, and the other parameters in --%s.", p.flag, flagBody))
			}
		}
	}
	return nil
}

// path is the command's full path, `cld api <group> <name>`.
func (o *opCmd) path() string {
	return "cld " + Use + " " + o.op.Group + " " + o.op.Name
}

// readBody reads --body: a JSON value, @file or - for stdin. It must be JSON: an array for an
// operation whose body is an array, else an object; an operation with no body takes none.
func (o *opCmd) readBody(rc *runctx.Context) ([]byte, error) {
	if o.op.Encoding == ops.EncNone && !o.op.BodyIsArray {
		return nil, usage(fmt.Sprintf("%s sends no request body, so --%s does not apply.", o.path(), flagBody),
			fmt.Sprintf("Pass the parameters as flags; run `%s --help` to see them.", o.path()))
	}
	raw := []byte(o.body)
	switch {
	case o.body == "-":
		data, err := io.ReadAll(rc.Stdin)
		if err != nil {
			e := clierr.New(clierr.IO, "Could not read --body from stdin: "+err.Error())
			e.Fix = "Pipe the JSON body into the command, or pass it inline with --body."
			return nil, e
		}
		raw = data
	case strings.HasPrefix(o.body, "@"):
		name := strings.TrimPrefix(o.body, "@")
		data, err := os.ReadFile(name)
		if err != nil {
			e := clierr.New(clierr.IO, fmt.Sprintf("Could not read the --%s file %s.", flagBody, name))
			e.Fix = "Check that the file exists and is readable, or pass the JSON inline."
			return nil, e
		}
		raw = data
	}
	raw = bytes.TrimSpace(raw)
	want, open := "a JSON object", byte('{')
	if o.op.BodyIsArray {
		want, open = "a JSON array", '['
	}
	if !json.Valid(raw) || len(raw) == 0 || raw[0] != open {
		return nil, usage(fmt.Sprintf("--%s must be %s.", flagBody, want),
			fmt.Sprintf("Pass %s inline, as @file or as - to read stdin.", want))
	}
	return raw, nil
}

// slashParams are the path parameters whose value may hold "/", kept as is in the path: a
// folder path, a public ID in a folder, a chained transformation.
var slashParams = map[string]bool{"folder": true, "public_id": true, "transformation": true}

// request builds the request for in. cloud and account fill {cloud_name} and {account_id}. The
// returned function closes a file opened for upload; call it after the request is sent.
func (o *opCmd) request(in input, cloud, account string) (transport.Request, func(), error) {
	op := o.op
	done := func() {}
	req := transport.Request{
		Method:     op.Method,
		Encoding:   encoding(op.Encoding),
		Auth:       transport.AuthBasic,
		Write:      op.Write,
		Idempotent: !op.Write,
	}
	switch {
	case op.Auth == ops.AuthSigned:
		req.Auth = transport.AuthSigned
	case o.noAuth:
		req.Auth = transport.AuthNone
	}
	path := op.Path
	// The cloud and the account come from the configuration: checked as every other path value
	// (transport.PathSegment) when the path has a place for them.
	for name, v := range map[string]string{"{cloud_name}": cloud, "{account_id}": account} {
		if !strings.Contains(path, name) {
			continue
		}
		seg, err := transport.PathSegment(v, false)
		if err != nil {
			return req, done, err
		}
		path = strings.ReplaceAll(path, name, seg)
	}
	filled := map[string]string{}
	for _, v := range in.values {
		if !v.isSet {
			continue
		}
		switch v.p.In {
		case ops.InPath:
			filled[v.p.Name] = transport.PathEscape(v.one.text, slashParams[v.p.Name])
		case ops.InQuery:
			req.Query = append(req.Query, transport.Pair{Key: v.p.Name, Value: wireValue(v), Secret: v.secret()})
		case ops.InHeader:
			req.Headers = append(req.Headers, transport.Pair{Key: v.p.Name, Value: v.one.text, Secret: v.secret()})
		case ops.InBody:
			if v.p.Type == ops.TypeFile {
				part, pair, err := filePart(v.one.text)
				if err != nil {
					return req, done, err
				}
				if part != nil {
					req.File = part
					done = func() { _ = part.Reader.(io.Closer).Close() }
				} else {
					req.Body = append(req.Body, pair)
				}
				continue
			}
			if req.Encoding == transport.EncodingJSON {
				req.Body = append(req.Body, transport.Pair{Key: v.p.Name, Value: v.jsonValue(), Secret: v.secret()})
			} else {
				req.Body = append(req.Body, transport.Pair{Key: v.p.Name, Value: wireValue(v), Secret: v.secret()})
			}
		}
	}
	path, err := fillPath(path, filled, o.params)
	if err != nil {
		done()
		return req, func() {}, err
	}
	req.Path = path
	if in.body != nil {
		if req.Encoding == transport.EncodingJSON && req.Auth != transport.AuthSigned {
			req.JSONBody = in.body
		} else {
			pairs, err := objectPairs(in.body)
			if err != nil {
				done()
				return req, func() {}, err
			}
			for _, p := range pairs {
				if pv, ok := formValue(p.Value.(json.RawMessage)); ok {
					req.Body = append(req.Body, transport.Pair{Key: p.Key, Value: pv, Secret: transport.SecretName(p.Key)})
				}
			}
		}
	}
	for _, u := range in.unknown {
		switch {
		case op.Encoding == ops.EncNone:
			req.Query = append(req.Query, transport.Pair{Key: u.wireName(), Value: u.Value, Secret: u.secret()})
		case req.Encoding == transport.EncodingJSON:
			req.Body = append(req.Body, transport.Pair{Key: u.wireName(), Value: guessJSON(u.Value), Secret: u.secret()})
		default:
			req.Body = append(req.Body, transport.Pair{Key: u.wireName(), Value: u.Value, Secret: u.secret()})
		}
	}
	return req, done, nil
}

// secret reports whether the parameter's value must be masked: the description marks it, or
// its name looks like a secret (transport.SecretName).
func (v value) secret() bool {
	return v.p.Secret || transport.SecretName(v.p.Name)
}

// secret reports whether the unknown parameter's name looks like a secret.
func (u Unknown) secret() bool {
	return transport.SecretName(u.wireName())
}

// encoding maps the table's body encoding to the transport's.
func encoding(e ops.Encoding) transport.Encoding {
	switch e {
	case ops.EncJSON:
		return transport.EncodingJSON
	case ops.EncForm:
		return transport.EncodingForm
	case ops.EncMultipart:
		return transport.EncodingMultipart
	}
	return transport.EncodingNone
}

// wireValue is v as sent in a query, form or multipart body: a list of texts, a boolean (the
// transport writes it as the encoding needs), JSON for an object, else the text.
func wireValue(v value) any {
	switch v.p.Type {
	case ops.TypeArray:
		return v.texts()
	case ops.TypeBoolean:
		return v.one.text == "true"
	case ops.TypeObject:
		return v.one.json
	case ops.TypeInteger, ops.TypeNumber:
		return json.Number(v.one.text)
	}
	return v.one.text
}

// fillPath replaces each {name} in path with filled[name]. A placeholder left unfilled is
// USAGE naming its flag.
func fillPath(path string, filled map[string]string, params []paramFlag) (string, error) {
	var b strings.Builder
	rest := path
	for {
		i := strings.IndexByte(rest, '{')
		if i < 0 {
			b.WriteString(rest)
			return b.String(), nil
		}
		j := strings.IndexByte(rest[i:], '}')
		if j < 0 {
			b.WriteString(rest)
			return b.String(), nil
		}
		name := rest[i+1 : i+j]
		v, ok := filled[name]
		if !ok {
			flag := NormalizeFlag(name)
			for _, p := range params {
				if p.Name == name {
					flag = p.flag
				}
			}
			return "", usage("The path needs a value for --"+flag+".", "Pass --"+flag+".")
		}
		b.WriteString(rest[:i])
		b.WriteString(v)
		rest = rest[i+j+1:]
	}
}

// filePart opens path for a multipart upload. A remote address (http:, https:, s3:, gs:,
// data: and the like) is not a local file: it is sent as the file parameter's text, which the
// API fetches itself.
func filePart(path string) (*transport.FilePart, transport.Pair, error) {
	if isRemote(path) {
		return nil, transport.Pair{Key: "file", Value: path}, nil
	}
	f, err := os.Open(path)
	if err != nil {
		e := clierr.New(clierr.IO, "Could not open "+path+" to upload.")
		e.Fix = "Check that the file exists and is readable; pass a remote address (https://...) to upload from the web."
		return nil, transport.Pair{}, e
	}
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		_ = f.Close()
		e := clierr.New(clierr.IO, path+" is not a file that can be uploaded.")
		e.Fix = "Pass the path of a file, not a directory."
		return nil, transport.Pair{}, e
	}
	return &transport.FilePart{Name: filepath.Base(path), Reader: f, Size: st.Size()}, transport.Pair{}, nil
}

// isRemote reports whether s is an address the API fetches rather than a local path.
func isRemote(s string) bool {
	if strings.HasPrefix(s, "data:") {
		return true
	}
	scheme, _, ok := strings.Cut(s, "://")
	if !ok || len(scheme) < 2 {
		return false // "C:\..." is a Windows path
	}
	inScheme := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '+' || r == '.' || r == '-'
	}
	return strings.IndexFunc(scheme, func(r rune) bool { return !inScheme(r) }) < 0
}

// objectPairs returns the members of a JSON object in order, each value as raw JSON.
func objectPairs(data []byte) ([]transport.Pair, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	bad := usage("The request body is not a JSON object.", "Pass a JSON object with --"+flagBody+".")
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, bad
	}
	var out []transport.Pair
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, bad
		}
		key, ok := t.(string)
		if !ok {
			return nil, bad
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, bad
		}
		out = append(out, transport.Pair{Key: key, Value: raw})
	}
	return out, nil
}

// formValue turns a JSON member of --body into a form value: a string as is, a number as
// written, a boolean, a list of scalars as a list of texts, anything else as compact JSON. A
// null is left out (ok false).
func formValue(raw json.RawMessage) (any, bool) {
	raw = bytes.TrimSpace(raw)
	switch {
	case string(raw) == "null":
		return nil, false
	case string(raw) == "true" || string(raw) == "false":
		return string(raw) == "true", true
	case len(raw) > 0 && raw[0] == '"':
		var s string
		_ = json.Unmarshal(raw, &s)
		return s, true
	case len(raw) > 0 && raw[0] == '[':
		var elems []json.RawMessage
		if json.Unmarshal(raw, &elems) == nil {
			texts := make([]string, 0, len(elems))
			scalars := true
			for _, e := range elems {
				e = bytes.TrimSpace(e)
				var s string
				if json.Unmarshal(e, &s) == nil {
					texts = append(texts, s)
					continue
				}
				if len(e) > 0 && (e[0] == '{' || e[0] == '[') {
					scalars = false
					break
				}
				texts = append(texts, string(e))
			}
			if scalars {
				return texts, true
			}
		}
		return compact(raw), true
	case len(raw) > 0 && raw[0] == '{':
		return compact(raw), true
	}
	return json.Number(raw), true
}

func compact(raw json.RawMessage) json.RawMessage {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return raw
	}
	return b.Bytes()
}

// guessJSON types an unknown parameter's text for a JSON body: true and false are booleans, a
// JSON number, object or array is that value, anything else is a string.
func guessJSON(s string) json.RawMessage {
	t := strings.TrimSpace(s)
	if t == "true" || t == "false" {
		return json.RawMessage(t)
	}
	if t != "" && json.Valid([]byte(t)) && (t[0] == '{' || t[0] == '[' || t[0] == '-' || (t[0] >= '0' && t[0] <= '9')) {
		return compact(json.RawMessage(t))
	}
	js, _ := marshal(s)
	return js
}

// withParam returns req with the parameter name set to v, in the query or the body (where loc
// says), replacing any value it had. A body given whole with --body is rewritten with the
// member replaced or added.
func withParam(req transport.Request, loc ops.Location, name string, v any) (transport.Request, error) {
	set := func(pairs []transport.Pair) []transport.Pair {
		out := make([]transport.Pair, 0, len(pairs)+1)
		for _, p := range pairs {
			if p.Key != name {
				out = append(out, p)
			}
		}
		return append(out, transport.Pair{Key: name, Value: v})
	}
	if loc != ops.InBody {
		req.Query = set(req.Query)
		return req, nil
	}
	if req.JSONBody != nil {
		pairs, err := objectPairs(req.JSONBody)
		if err != nil {
			return req, err
		}
		js, _ := marshal(v)
		pairs = set(pairs)
		pairs[len(pairs)-1].Value = json.RawMessage(js)
		var b bytes.Buffer
		b.WriteByte('{')
		for i, p := range pairs {
			if i > 0 {
				b.WriteByte(',')
			}
			k, _ := marshal(p.Key)
			b.Write(k)
			b.WriteByte(':')
			b.Write(p.Value.(json.RawMessage))
		}
		b.WriteByte('}')
		req.JSONBody = b.Bytes()
		return req, nil
	}
	req.Body = set(req.Body)
	return req, nil
}
