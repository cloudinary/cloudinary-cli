package apicmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/api/ops"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// A read of an upload preset does not include f_auto in its transformation and eager
// settings (lossyRead), but its listing (Replaces.List, list-upload-presets) returns both as
// the text stored. Recorded on 22 presets (testdata/recordings/api/
// upload-preset-list.json): f_auto alone and mixed, f_webp, q_auto, chains, conditions with
// quoted words, variables, fetch, text and underlay layers, named transformations, eager with
// several chains and formats, video, radius, colours, functions, effects, arithmetic, flags,
// angles and a 15-step chain. Each listed text was the text stored, byte for byte, and was
// still that text after a PUT that sent it back with another setting changed. So when the read
// shows one of the two that the run does not give, the merge takes its text from the listing.
// Anything the recordings do not show is refused before the write: the preset missing from the
// listing, a value that is not text, a value empty in one and not in the other, an eager whose
// number of chains differs from the read's, or a listing that fails or runs past listPageCap.

// listPageSize is the page size asked of the listing: the API's maximum (500, from the API
// description; a request for 500 was answered live).
const listPageSize = 500

// listPageCap is the most pages the listing is followed for: 10 pages of 500 presets, 5,000
// presets, 10 calls at worst. The listing cannot be filtered by name (name and prefix were
// ignored live), so a preset is found by reading pages until it appears.
const listPageCap = 10

// listedText reads the listing and returns, for each lossy setting not given that the read shows
// non-empty, its stored text as JSON. current is the read's settings. Every refusal names each
// refused setting in one error.
func (o *opCmd) listedText(rc *runctx.Context, cl *transport.Client, req transport.Request, name string,
	current []transport.Pair, isGiven map[string]bool) (map[string]json.RawMessage, error) {
	var check []string // every lossy setting not given, in a fixed order
	for _, k := range lossyKeys {
		if !isGiven[k] {
			check = append(check, k)
		}
	}
	read := map[string]json.RawMessage{}
	for _, p := range current {
		read[p.Key] = p.Value.(json.RawMessage)
	}
	var needed []string // the ones the read shows: an error before the entry is found names them
	for _, k := range check {
		if v, ok := read[k]; ok && !blankLossy(v) {
			needed = append(needed, k)
		}
	}
	entry, err := o.findListed(rc, cl, req, name, needed)
	if err != nil {
		return nil, err
	}
	listed := map[string]json.RawMessage{}
	if raw, ok := entry[o.op.Replaces.Settings]; ok {
		if pairs, err := objectPairs(raw); err == nil {
			for _, p := range pairs {
				listed[p.Key] = p.Value.(json.RawMessage)
			}
		}
	}
	out := map[string]json.RawMessage{}
	var problems, refused []string
	for _, k := range check {
		before := len(problems)
		got, inRead := read[k]
		readEmpty := !inRead || blankLossy(got)
		lv, inList := listed[k]
		lv = bytes.TrimSpace(lv)
		text, isText := textOf(lv)
		switch {
		case inList && string(lv) != "null" && !isText:
			problems = append(problems, fmt.Sprintf("the listing shows its %s as something other than text", k))
		case readEmpty != (!inList || string(lv) == "null" || text == ""):
			if readEmpty {
				problems = append(problems, fmt.Sprintf("the listing shows %s and the read shows none", withArticle(k)))
			} else {
				problems = append(problems, fmt.Sprintf("the read shows %s and the listing shows none", withArticle(k)))
			}
		case readEmpty:
		case k == "eager" && !sameChains(got, text):
			problems = append(problems, "the listing's eager has a different number of transformations from the read's")
		default:
			out[k] = lv
		}
		if len(problems) > before {
			refused = append(refused, k)
		}
	}
	if len(problems) > 0 {
		return nil, o.listedError(clierr.API, refused, strings.Join(problems, "; "))
	}
	return out, nil
}

// lossyKeys are the lossyRead settings in the order errors name them.
var lossyKeys = []string{"transformation", "eager"}

// sameChains reports whether the listed eager text has as many transformations (|-separated)
// as the read's list of chains. A read that is not a list is not compared.
func sameChains(read json.RawMessage, text string) bool {
	items, err := listItems(read)
	if err != nil {
		return true
	}
	return len(items) == strings.Count(text, "|")+1
}

// blankLossy reports whether a lossy setting's read value holds nothing to keep: null, "" or [].
func blankLossy(raw json.RawMessage) bool {
	switch string(bytes.TrimSpace(raw)) {
	case "null", `""`, "[]":
		return true
	}
	return false
}

// findListed pages through the listing for the entry whose ID field is exactly name and
// returns its members. The pages are reads, sent in a dry run too.
func (o *opCmd) findListed(rc *runctx.Context, cl *transport.Client, req transport.Request, name string, keys []string) (map[string]json.RawMessage, error) {
	list, ok := ops.ByID(o.op.Replaces.List)
	if !ok {
		return nil, o.listedError(clierr.Internal, keys, "the operation names no listing")
	}
	path := req.Path[:max(strings.LastIndex(req.Path, "/"), 0)]
	cursor := ""
	seen := map[string]bool{}
	for page := 1; page <= listPageCap; page++ {
		q := []transport.Pair{{Key: "max_results", Value: listPageSize}}
		if cursor != "" {
			q = append(q, transport.Pair{Key: list.CursorParam, Value: cursor})
		}
		resp, err := cl.Do(rc.Context(), transport.Request{Method: "GET", Path: path, Query: q, Auth: req.Auth, Encoding: transport.EncodingNone, Idempotent: true})
		if err == nil {
			err = transport.CheckJSON(resp.Status, resp.Body)
		}
		if err != nil {
			var e *clierr.Error
			if errors.As(err, &e) {
				e.Message = fmt.Sprintf("Listing %ss (%s) to keep the %s's %s failed: %s", o.op.Replaces.Noun, list.Name, o.op.Replaces.Noun, joinAnd(keys), e.Message)
				e.Fix = strings.TrimSpace(e.Fix + " " + o.listedFix(keys))
			}
			return nil, err
		}
		top, err := objectPairs(resp.Body)
		if err != nil {
			return nil, o.listedError(clierr.API, keys, "the listing is not a JSON object")
		}
		var items []json.RawMessage
		next := ""
		found := false
		for _, p := range top {
			raw := p.Value.(json.RawMessage)
			switch p.Key {
			case list.ListKey:
				if items, err = listItems(raw); err != nil || !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) {
					return nil, o.listedError(clierr.API, keys, fmt.Sprintf("the listing's %s is not a list", list.ListKey))
				}
				found = true
			case list.CursorParam:
				var ok bool
				if next, ok = textOf(raw); !ok && string(bytes.TrimSpace(raw)) != "null" {
					return nil, o.listedError(clierr.API, keys, fmt.Sprintf("the listing's %s is not text", list.CursorParam))
				}
			}
		}
		if !found {
			return nil, o.listedError(clierr.API, keys, fmt.Sprintf("the listing has no %s list", list.ListKey))
		}
		// The name is matched exactly (case and all). A name listed twice on the page with
		// different transformation or eager text is refused: which one is current is unknown.
		var match map[string]json.RawMessage
		for _, it := range items {
			members, err := objectPairs(it)
			if err != nil {
				continue
			}
			entry := map[string]json.RawMessage{}
			for _, m := range members {
				if _, dup := entry[m.Key]; !dup {
					entry[m.Key] = m.Value.(json.RawMessage)
				}
			}
			if id, ok := textOf(entry[list.IDField]); !ok || id != name {
				continue
			}
			if match == nil {
				match = entry
				continue
			}
			if !sameLossy(match[o.op.Replaces.Settings], entry[o.op.Replaces.Settings]) {
				return nil, o.listedError(clierr.API, keys, fmt.Sprintf("the listing shows the %s %s twice, with different transformation or eager text", o.op.Replaces.Noun, name))
			}
		}
		if match != nil {
			return match, nil
		}
		if next == "" {
			return nil, o.listedError(clierr.API, keys, fmt.Sprintf("the listing does not show the %s %s", o.op.Replaces.Noun, name))
		}
		if seen[next] {
			return nil, o.listedError(clierr.API, keys, "the same page of the listing was returned twice")
		}
		seen[next], cursor = true, next
	}
	return nil, o.listedError(clierr.API, keys, fmt.Sprintf("the %s %s was not found within the first %s listed (%d pages of %d, the most read)",
		o.op.Replaces.Noun, name, thousands(listPageCap*listPageSize), listPageCap, listPageSize))
}

// listedError is the error for a lossy setting whose stored text could not be taken from the
// listing: nothing is written.
func (o *opCmd) listedError(code clierr.Code, keys []string, reason string) *clierr.Error {
	noun := o.op.Replaces.Noun
	e := clierr.New(code, fmt.Sprintf("The %s's current %s cannot be sent back safely: %s. Its read does not include f_auto, so the stored text is taken from %s instead; nothing was written.",
		noun, joinAnd(keys), reason, listName(o.op)))
	e.Fix = o.listedFix(keys)
	return e
}

// listedFix is the way out when the listing cannot supply the lossy settings keys.
func (o *opCmd) listedFix(keys []string) string {
	flags := make([]string, len(keys))
	for i, k := range keys {
		flags[i] = "--" + NormalizeFlag(k)
	}
	return fmt.Sprintf("Nothing was written. Pass %s with the full value from your own source, not from %s, or --%s to send only what is given (every other setting is cleared).",
		joinAnd(flags), readName(o.op), flagReplace)
}

// listName is the command name of the listing a merge takes lossy settings from.
func listName(op *ops.Operation) string {
	if l, ok := ops.ByID(op.Replaces.List); ok {
		return l.Name
	}
	return op.Replaces.List
}

// joinAnd joins words as "a", "a and b" or "a, b and c".
func joinAnd(words []string) string {
	switch len(words) {
	case 0:
		return ""
	case 1:
		return words[0]
	}
	return strings.Join(words[:len(words)-1], ", ") + " and " + words[len(words)-1]
}

// sameLossy reports whether two listed settings objects hold the same lossy settings, value for
// value as listed.
func sameLossy(a, b json.RawMessage) bool {
	values := func(raw json.RawMessage) map[string]string {
		out := map[string]string{}
		if pairs, err := objectPairs(raw); err == nil {
			for _, p := range pairs {
				if lossyRead[p.Key] {
					out[p.Key] = string(bytes.TrimSpace(p.Value.(json.RawMessage)))
				}
			}
		}
		return out
	}
	va, vb := values(a), values(b)
	if len(va) != len(vb) {
		return false
	}
	for k, v := range va {
		if vb[k] != v {
			return false
		}
	}
	return true
}

// thousands writes n with a comma between each group of three digits (5000 as 5,000).
func thousands(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
