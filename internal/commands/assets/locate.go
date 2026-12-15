package assets

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	neturl "net/url"
	"runtime"
	"slices"
	"strings"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/shellword"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// ResourceTypes returns the resource types an asset can have, in the order they are looked up:
// image, video, raw. As a new slice.
func ResourceTypes() []string { return []string{"image", "video", "raw"} }

// OtherResourceTypes returns ResourceTypes without rt, in order.
func OtherResourceTypes(rt string) []string {
	var out []string
	for _, t := range ResourceTypes() {
		if t != rt {
			out = append(out, t)
		}
	}
	return out
}

// Place is where an asset is: its resource type and its delivery type.
type Place struct {
	ResourceType, Type string
}

// Limits of a lookup.
const (
	// LocateBatchSize is how many public IDs one listing by public IDs carries at most (the API's
	// limit is 100).
	LocateBatchSize = 100
	// LocateQueryBytes bounds the encoded public_ids part of one listing's query, so a batch of
	// long IDs is split before the address grows past what servers and proxies accept. A single
	// ID longer than this still goes alone.
	LocateQueryBytes = 4000
	// LocateMaxPages bounds the pages of one listing: with max_results equal to the batch, one
	// page should hold every match; a service that pages smaller is followed up to this many.
	LocateMaxPages = 101
	// LocateMaxSplits bounds how often a batch answered 414 (address too long) is halved.
	LocateMaxSplits = 7
)

// Lookup is what looking IDs up found.
type Lookup struct {
	// Found is where each ID found exists.
	Found map[string]Place
	// Failed holds, for each ID not found whose lookup could not be completed at some listing,
	// that listing's error: such an ID cannot be said to be gone.
	Failed map[string]*clierr.Error
	// Stop is set when a listing was answered with a rate limit or rejected credentials: the
	// lookup stopped there, and every ID not found is in Failed with it.
	Stop *clierr.Error
}

func newLookup() Lookup {
	return Lookup{Found: map[string]Place{}, Failed: map[string]*clierr.Error{}}
}

// Resolved reports whether nothing about id is in doubt: it was found, or every listing was
// answered without a failure.
func (lk Lookup) Resolved(id string) bool {
	if _, ok := lk.Found[id]; ok {
		return true
	}
	return lk.Failed[id] == nil
}

// Locator looks up assets not found where a command looked (At), with the Admin API's listing
// of a resource type by public IDs (listImages, listVideos, listRawFiles in the embedded API
// description): GET /v1_1/<cloud>/resources/<resource_type>?public_ids[]=...&max_results=N, with
// type=<delivery type> to keep one delivery type, or without it for every delivery type at once.
type Locator struct {
	Client *transport.Client
	Cloud  string
	// At is where the command looked: its --resource-type and --type.
	At Place
	// ResourceTypeSet and TypeSet report whether --resource-type and --type were given: a
	// dimension given is not searched.
	ResourceTypeSet, TypeSet bool
	// GOOS is the platform the commands in its errors are printed for (shellword), as
	// runctx.Context.GOOSName gives it; "" is this machine's.
	GOOS string
}

// goos is the platform l's commands are printed for.
func (l Locator) goos() string {
	if l.GOOS != "" {
		return l.GOOS
	}
	return runtime.GOOS
}

// listing is one kind of listing: a resource type, and a delivery type or "" for every one.
// elsewhere ignores an item at At (Elsewhere looks for the places the command did not).
type listing struct {
	rt, typ   string
	elsewhere bool
}

// Active reports whether Elsewhere looks anywhere: not both flags were given.
func (l Locator) Active() bool { return !l.ResourceTypeSet || !l.TypeSet }

// AtPlace looks every one of ids up where the command looks (a dry run's view of what the real
// call would find). The error is returned only when the run was interrupted.
func (l Locator) AtPlace(ctx context.Context, ids []string) (Lookup, error) {
	lk := newLookup()
	return lk, l.locate(ctx, &lk, []listing{{l.At.ResourceType, l.At.Type, false}}, Dedupe(ids))
}

// listings returns Elsewhere's listings, in order: the other resource types first (an ID the
// default image did not find is most often a video or raw file), each with At's delivery type
// when --type was given, else with every delivery type in one listing; then, unless --type was
// given, At's resource type with every delivery type. With --resource-type given, only At's
// resource type, every delivery type.
func (l Locator) listings() []listing {
	typ := l.At.Type
	if !l.TypeSet {
		typ = ""
	}
	var out []listing
	if !l.ResourceTypeSet {
		for _, rt := range OtherResourceTypes(l.At.ResourceType) {
			out = append(out, listing{rt, typ, true})
		}
	}
	if !l.TypeSet {
		out = append(out, listing{l.At.ResourceType, "", true})
	}
	return out
}

// Elsewhere looks ids, not found at At, up at every other place the flags leave open (listings):
// each ID is looked up once per listing until it is found, and an ID found is not looked up
// again, so an ID that exists nowhere is in exactly one listing per resource type searched (at
// most three) and no place is queried twice. Requests: per listing, one per batch of the IDs
// still missing (LocateBatches: at most 100 IDs and LocateQueryBytes of query), more only when
// the service pages smaller than max_results or answers 414. The error is returned only when
// the run was interrupted.
func (l Locator) Elsewhere(ctx context.Context, ids []string) (Lookup, error) {
	lk := newLookup()
	return lk, l.locate(ctx, &lk, l.listings(), Dedupe(ids))
}

// locate looks ids up with each of listings, in order, recording into lk. A listing that fails
// marks its IDs Failed (cleared again for an ID found later); a rate limit or rejected
// credentials sets Stop and ends the lookup.
func (l Locator) locate(ctx context.Context, lk *Lookup, listings []listing, ids []string) error {
	for _, li := range listings {
		var missing []string
		for _, id := range ids {
			if _, ok := lk.Found[id]; !ok {
				missing = append(missing, id)
			}
		}
		if len(missing) == 0 {
			return nil
		}
		path, err := Path(l.Cloud, "resources", li.rt)
		if err != nil {
			return err
		}
		var dead *clierr.Error // a single ID answered 414: nothing more can succeed here
		for _, batch := range LocateBatches(missing) {
			if dead == nil {
				if dead, err = l.list(ctx, lk, li, path, batch, 0); err != nil {
					return err
				}
			}
			if dead != nil {
				l.fail(lk, batch, dead)
			}
			if lk.Stop != nil {
				for _, id := range ids {
					if _, ok := lk.Found[id]; !ok {
						lk.Failed[id] = lk.Stop
					}
				}
				return nil
			}
		}
	}
	return nil
}

// fail marks the IDs of batch not found as failed with e.
func (l Locator) fail(lk *Lookup, batch []string, e *clierr.Error) {
	for _, id := range batch {
		if _, ok := lk.Found[id]; !ok {
			lk.Failed[id] = e
		}
	}
}

// list looks one batch up with li, splitting it in halves when the service answers 414. When a
// single ID is answered 414 it returns that error as dead: the listing stops there and its
// remaining IDs fail with it, so a service that refuses every address costs at most one
// request per halving.
func (l Locator) list(ctx context.Context, lk *Lookup, li listing, path string, batch []string, splits int) (dead *clierr.Error, err error) {
	found, err := l.pages(ctx, li, path, batch)
	var e *clierr.Error
	switch {
	case err == nil:
	case Interrupted(ctx, err):
		return nil, err
	case errors.As(err, &e) && e.HTTPStatus == http.StatusNotFound:
		// No match: nothing found here.
	case errors.As(err, &e) && e.HTTPStatus == http.StatusRequestURITooLong && len(batch) > 1 && splits < LocateMaxSplits:
		half := len(batch) / 2
		if dead, err := l.list(ctx, lk, li, path, batch[:half], splits+1); err != nil || dead != nil || lk.Stop != nil {
			if dead != nil {
				l.fail(lk, batch[half:], dead)
			}
			return dead, err
		}
		return l.list(ctx, lk, li, path, batch[half:], splits+1)
	default:
		if s, ok := Stop(err); ok {
			lk.Stop = s
			return nil, nil
		}
		if !errors.As(err, &e) || e == nil {
			e = clierr.New(clierr.Internal, err.Error())
		}
		l.fail(lk, batch, e)
		if e.HTTPStatus == http.StatusRequestURITooLong && len(batch) == 1 {
			return e, nil
		}
		return nil, nil
	}
	for id, p := range found {
		if _, ok := lk.Found[id]; !ok {
			lk.Found[id] = p
			delete(lk.Failed, id)
		}
	}
	return nil, nil
}

// pages fetches the listing of batch with li, following next_cursor, and returns where each ID
// of the batch it holds is (its resource type, and the delivery type the answer gives, else the
// listing's). In a listing elsewhere, an item at At itself is ignored: the command looked there. A cursor that does not
// advance, or more than LocateMaxPages pages, leaves the answer incomplete: API, so the IDs not
// found count as not checked, never as absent.
func (l Locator) pages(ctx context.Context, li listing, path string, batch []string) (map[string]Place, error) {
	want := make(map[string]bool, len(batch))
	for _, id := range batch {
		want[id] = true
	}
	found := map[string]Place{}
	cursor := ""
	for n := 0; ; n++ {
		if n == LocateMaxPages {
			return nil, incompleteListing(path, "it kept answering with more pages")
		}
		q := []transport.Pair{{Key: "public_ids", Value: batch}}
		if li.typ != "" {
			q = append(q, transport.Pair{Key: "type", Value: li.typ})
		}
		q = append(q, transport.Pair{Key: "max_results", Value: len(batch)})
		if cursor != "" {
			q = append(q, transport.Pair{Key: "next_cursor", Value: cursor})
		}
		resp, err := l.Client.Do(ctx, transport.Request{
			Method: http.MethodGet, Path: path, Query: q, Auth: transport.AuthBasic, Idempotent: true,
		})
		if err != nil {
			return nil, err
		}
		page, err := DecodePage(resp.Body)
		if err != nil {
			return nil, err
		}
		for _, r := range page.Resources {
			id, ok := r[FieldPublicID].(string)
			if !ok || !want[id] {
				continue
			}
			p := Place{ResourceType: li.rt, Type: li.typ}
			if t, ok := r[FieldType].(string); ok && t != "" {
				p.Type = t
			}
			if p.Type == "" {
				p.Type = l.At.Type
			}
			if _, seen := found[id]; !seen && (!li.elsewhere || p != l.At) {
				found[id] = p
			}
		}
		if page.NextCursor == "" || len(found) == len(want) {
			return found, nil
		}
		if page.NextCursor == cursor {
			return nil, incompleteListing(path, "the same page was returned twice")
		}
		cursor = page.NextCursor
	}
}

func incompleteListing(path, why string) *clierr.Error {
	e := clierr.New(clierr.API, "The listing by public ID at "+path+" did not finish: "+why+".")
	e.Fix = "Run the same command again; if it keeps failing, pass --resource-type and --type to skip the lookup."
	return e
}

// LocateBatches splits ids into the batches of a listing by public IDs: at most LocateBatchSize
// IDs, and at most LocateQueryBytes of encoded public_ids[] pairs, but at least one ID each.
func LocateBatches(ids []string) [][]string {
	var out [][]string
	var cur []string
	size := 0
	for _, id := range ids {
		n := len(neturl.QueryEscape("public_ids[]")) + 2 + len(neturl.QueryEscape(id))
		if len(cur) > 0 && (len(cur) == LocateBatchSize || size+n > LocateQueryBytes) {
			out = append(out, cur)
			cur, size = nil, 0
		}
		cur = append(cur, id)
		size += n
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

// TypeNoun is a resource type as a noun with its article: "an image", "a video", "a raw file".
func TypeNoun(rt string) string {
	switch rt {
	case "image":
		return "an image"
	case "video":
		return "a video"
	case "raw":
		return "a raw file"
	}
	return "a " + rt + " asset"
}

// describe is at as the messages name it: "an image" when only the resource type differs from
// found, else "an image with delivery type upload".
func describe(at, found Place) string {
	if at.Type == found.Type {
		return TypeNoun(at.ResourceType)
	}
	return TypeNoun(at.ResourceType) + " with delivery type " + at.Type
}

// where is found as the messages name it: "raw", "image with delivery type private".
func where(at, found Place) string {
	if at.Type == found.Type {
		return found.ResourceType
	}
	return found.ResourceType + " with delivery type " + found.Type
}

// Flags returns the flags that select found instead of at: --resource-type and --type, each
// only when it differs.
func Flags(at, found Place) []string {
	var out []string
	if found.ResourceType != at.ResourceType {
		out = append(out, "--resource-type", found.ResourceType)
	}
	if found.Type != at.Type {
		out = append(out, "--type", found.Type)
	}
	return out
}

// ElsewhereMessage says that id was not found at at but exists at found, and gives the flags:
// "a.docx is not an image; it exists as raw. Pass --resource-type raw."
func ElsewhereMessage(id string, at, found Place) string {
	return fmt.Sprintf("%s is not %s; it exists as %s. Pass %s.", id, describe(at, found), where(at, found),
		strings.Join(Flags(at, found), " "))
}

// ElsewhereError is the NOT_FOUND error of a command on one asset (get, download, a rename)
// whose public ID was not found at at but exists at found: the message names where, and the fix
// is the command to run: cmd and flags (without --resource-type and --type), then the
// --resource-type and --type that select found (each when it is not the default or differs from
// at), then the positional
// arguments (after "--" when one starts with "-", so the line runs), shell-quoted for goos
// (shellword). When a word cannot be written safely there, the fix gives the flags only.
func ElsewhereError(goos, id string, at, found Place, cmd, flags, positional []string) *clierr.Error {
	e := clierr.New(clierr.NotFound, fmt.Sprintf("%s is not %s; it exists as %s.", id, describe(at, found), where(at, found)))
	words := append(append([]string(nil), cmd...), flags...)
	if found.ResourceType != "image" || found.ResourceType != at.ResourceType {
		words = append(words, "--resource-type", found.ResourceType)
	}
	if found.Type != "upload" || found.Type != at.Type {
		words = append(words, "--type", found.Type)
	}
	for _, p := range positional {
		if strings.HasPrefix(p, "-") {
			words = append(words, "--")
			break
		}
	}
	pass := "Pass " + strings.Join(Flags(at, found), " ")
	if line, ok := shellword.Line(goos, append(words, positional...)...); ok {
		e.Fix = pass + ": " + line
	} else {
		e.Fix = pass + " (" + shellword.NotShown + ")."
	}
	return e
}

// One is the lookup of a command on one asset (get, download, a rename) whose ID was not found
// at l.At: it returns the error to report. Found elsewhere: ElsewhereError (cmd, flags and
// positional as there). A rate limit or rejected credentials on the lookup: that error. A lookup
// that could not be completed otherwise: notFound, after warn says why (the runner reports
// warnings beside an error). Found nowhere: notFound with SearchedFix as its fix. An
// interruption: the error as the client gave it (the runner reports CANCELLED).
func (l Locator) One(ctx context.Context, warn func(string), id string, notFound error, cmd, flags, positional []string) error {
	lk, err := l.Elsewhere(ctx, []string{id})
	switch {
	case err != nil:
		return err
	case lk.Stop != nil:
		return lk.Stop
	}
	if p, ok := lk.Found[id]; ok {
		return ElsewhereError(l.goos(), id, l.At, p, cmd, flags, positional)
	}
	if e := lk.Failed[id]; e != nil {
		if warn != nil {
			warn(LookupWarning(id, e))
		}
		return notFound
	}
	var e *clierr.Error
	if errors.As(notFound, &e) && e != nil {
		e.Fix = l.SearchedFix() // the other types were checked: no point suggesting them
	}
	return notFound
}

// LookupWarning says that an ID could not be checked elsewhere, and why: for a command on one
// asset that then reports it not found as it was asked.
func LookupWarning(id string, e *clierr.Error) string {
	return fmt.Sprintf("Could not check whether %s exists as another resource or delivery type: %s", id,
		strings.TrimSuffix(e.Message, ".")+".")
}

// NotResolvedItem is the failed item error of an ID not found at at whose lookup elsewhere did
// not complete (lk.Resolved is false): the code of the failed listing, never a success.
func (lk Lookup) NotResolvedItem(id string, at Place) *output.ItemError {
	e := lk.Failed[id]
	if e == nil {
		e = clierr.New(clierr.Internal, "the lookup did not say why")
	}
	return &output.ItemError{Code: string(e.Code), Message: fmt.Sprintf(
		"Not found as %s with delivery type %s; could not check the other types: %s", TypeNoun(at.ResourceType), at.Type,
		strings.TrimSuffix(ItemError(e).Message, ".")+".")}
}

// ElsewhereTips returns one tip per place in found's values, in order (resource type as
// ResourceTypes lists them, then delivery type by name), saying how many of the IDs exist there
// and which flags to pass: for a batch command whose failed items exist elsewhere.
func ElsewhereTips(at Place, found map[string]Place) []string {
	n := map[Place]int{}
	for _, p := range found {
		n[p]++
	}
	places := make([]Place, 0, len(n))
	for p := range n {
		places = append(places, p)
	}
	rank := func(rt string) int { return slices.Index(ResourceTypes(), rt) }
	slices.SortFunc(places, func(a, b Place) int {
		if c := cmp.Compare(rank(a.ResourceType), rank(b.ResourceType)); c != 0 {
			return c
		}
		return cmp.Compare(a.Type, b.Type)
	})
	var tips []string
	for _, p := range places {
		what, was, them := Plural(n[p], "ID exists", "IDs exist"), "were", "them"
		if n[p] == 1 {
			was, them = "was", "it"
		}
		tips = append(tips, fmt.Sprintf("%s as %s and %s left alone: run %s again with %s.",
			what, where(at, p), was, them, strings.Join(Flags(at, p), " ")))
	}
	return tips
}

// Retryable reports whether item, a failed batch item, is one a plain retry of the same command
// may fix: not found elsewhere and not unresolved by the lookup (whose messages say what to do),
// and not a NOT_FOUND (found nowhere: a retry finds nothing more), and a failure a retry may
// fix at all (output.ItemError.Retryable: not a 4xx validation failure).
func (lk Lookup) Retryable(item output.ItemOutcome) bool {
	if item.OK || item.Error == nil || item.Error.Code == string(clierr.NotFound) || !item.Error.Retryable() {
		return false
	}
	if _, ok := lk.Found[item.ID]; ok {
		return false
	}
	return lk.Failed[item.ID] == nil
}

// AnyRetryable reports whether any item of items is Retryable: the generic "run the same
// command with the failed IDs" tip is given only then.
func (lk Lookup) AnyRetryable(items []output.ItemOutcome) bool {
	for _, it := range items {
		if lk.Retryable(it) {
			return true
		}
	}
	return false
}

// SearchedFix is the fix of an asset found nowhere after Elsewhere looked at every place the
// flags left open: where it was looked for.
func (l Locator) SearchedFix() string {
	switch {
	case !l.ResourceTypeSet && !l.TypeSet:
		return "It was looked for under every resource type and delivery type and not found; check the public ID, or list what exists with: cld ls"
	case !l.ResourceTypeSet:
		return "It was looked for under every resource type with delivery type " + l.At.Type + " and not found; check the public ID and --type, or list what exists with: cld ls"
	default:
		return "It was looked for as " + l.At.ResourceType + " under every delivery type and not found; check the public ID and --resource-type, or list what exists with: cld ls"
	}
}

// NetworkFailure returns the first listing failure of lk that is the network's (NETWORK or
// TIMEOUT), or nil.
func NetworkFailure(lk Lookup) *clierr.Error {
	for _, e := range lk.Failed {
		if e != nil && (e.Code == clierr.Network || e.Code == clierr.Timeout) {
			return e
		}
	}
	return nil
}

// UnreachableWarning is a dry run's warning when the service could not be reached to check
// where the IDs are: the plan then lists every ID as the command would act on it.
func UnreachableWarning(e *clierr.Error) string {
	return "Could not reach the service to check which IDs exist, or exist as another resource or delivery type (" +
		strings.TrimSuffix(e.Message, ".") + "); the plan lists every ID as given."
}
