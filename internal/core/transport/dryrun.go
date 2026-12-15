package transport

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
)

// masked replaces secret values in a dry-run description.
const masked = "****"

// describe returns the compact JSON description of a request that a dry run answers with:
// method, url, headers, query and body, in that order. The Authorization value is "Basic ****",
// and a signature and every value marked Pair.Secret (query, header or body) are "****"; the
// API key is shown; a file part is "<name> (<size> bytes)". The
// API secret appears nowhere, since it is only ever used to compute those masked values.
func (p *prepared) describe() []byte {
	var b bytes.Buffer
	b.WriteString(`{"method":`)
	writeJSON(&b, p.method)
	b.WriteString(`,"url":`)
	if p.urlDesc != "" {
		writeJSON(&b, p.urlDesc)
	} else {
		writeJSON(&b, p.url)
	}

	b.WriteString(`,"headers":{`)
	n := 0
	header := func(k, v string) {
		if n > 0 {
			b.WriteByte(',')
		}
		n++
		writeJSON(&b, k)
		b.WriteByte(':')
		writeJSON(&b, v)
	}
	header("User-Agent", p.header.Get("User-Agent"))
	if v := p.header.Get(ReferralHeader); v != "" {
		header(ReferralHeader, v)
	}
	if p.contentType != "" {
		header("Content-Type", p.contentType)
	}
	switch {
	case p.bearer:
		header("Authorization", "Bearer "+masked)
	case p.header.Get("Authorization") != "":
		header("Authorization", "Basic "+masked)
	}
	for _, k := range slices.Sorted(maps.Keys(p.header)) {
		switch k {
		case "User-Agent", ReferralHeader, "Content-Type", "Authorization":
			continue
		}
		for _, v := range p.header[k] {
			if p.secretHdr[k] {
				v = masked
			}
			header(k, v)
		}
	}
	b.WriteByte('}')

	b.WriteString(`,"query":`)
	writeFields(&b, p.query, nil)
	b.WriteString(`,"body":`)
	switch {
	case p.jsonDesc != nil:
		b.Write(p.jsonDesc)
	case p.jsonBody != nil:
		if json.Valid(p.jsonBody) {
			var c bytes.Buffer
			if json.Compact(&c, p.jsonBody) == nil {
				b.Write(c.Bytes())
				break
			}
		}
		writeJSON(&b, string(p.jsonBody))
	case p.contentType == "":
		b.WriteString("null")
	default:
		writeFields(&b, p.form, p.file)
	}
	b.WriteByte('}')
	return b.Bytes()
}

// writeFields writes fields as one object in order: a list as an array under its name, a
// secret as ****, then the file part.
func writeFields(b *bytes.Buffer, fs []field, file *FilePart) {
	b.WriteByte('{')
	n := 0
	for _, f := range fs {
		if n > 0 {
			b.WriteByte(',')
		}
		n++
		writeJSON(b, f.name)
		b.WriteByte(':')
		switch {
		case f.secret:
			writeJSON(b, masked)
		case f.list:
			writeJSON(b, f.values)
		case len(f.values) == 1:
			writeJSON(b, f.values[0])
		default:
			writeJSON(b, f.values)
		}
	}
	if file != nil {
		if n > 0 {
			b.WriteByte(',')
		}
		desc := file.Name
		if file.Size >= 0 {
			desc += " (" + strconv.FormatInt(file.Size, 10) + " bytes)"
		}
		b.WriteString(`"file":`)
		writeJSON(b, desc)
	}
	b.WriteByte('}')
}

func writeJSON(b *bytes.Buffer, v any) {
	data, err := marshal(v)
	if err != nil {
		data = []byte(`""`)
	}
	b.Write(data)
}
