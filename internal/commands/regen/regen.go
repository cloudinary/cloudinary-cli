// Package regen is the `cld regen_derived <transformation>` command: it regenerates every
// derived asset made with a transformation.
//
// The command exists in the old Python CLI (cloudinary_cli/modules/regen_derived.py), so its
// flags keep their old meanings and short forms: -enu/--eager_notification_url,
// -ea/--eager_async, -A/--auto_paginate, -F/--force, -n/--max_results (default 10, 1 to 500)
// and -w/--concurrent_workers (default 30). Every long flag is accepted with "_" and with "-";
// the multi-letter shorts -enu and -ea are rewritten to their long flags before parsing
// (OldShortFlags).
//
// Steps:
//
//  1. GET /v1_1/<cloud>/transformations/<transformation>?max_results=N lists the derived assets
//     (the transformation path-escaped as `cld api transformations get-transformation` does it,
//     its slashes kept). With -A every page is read, 500 at a time, following next_cursor; a
//     repeated cursor stops with API. Without -A only the first -n are regenerated, and when
//     more exist a warning says so and names -A.
//  2. It asks before regenerating, naming the count and saying each is regenerated and
//     invalidated on the CDN, unless -F or --yes. Off a terminal without either it is USAGE
//     naming both, and no write is sent. --dry-run never asks.
//  3. Each derived asset gets POST /v1_1/<cloud>/<resource_type>/explicit, signed, with what the
//     old CLI sends (utils/api_utils.py, regen_derived_version): public_id, type, eager (the
//     transformation, with the t_ prefix added when the service says it is named and it has
//     none, as the old normalise_trans_name does), eager_async, eager_notification_url when
//     given, overwrite=true and invalidate=true. The requests run on -w workers; outcomes are
//     in the listing's order.
//
// Each item's outcome: id (the public ID), ok, error, action (regenerated; processing when the
// eager is asynchronous or the answer says it is still processing; would regenerate in a dry
// run) and url (the regenerated eager's secure_url when the answer has one). A failed item makes
// the run PARTIAL; a rate limit or rejected credentials stop it (Result.Stop), listing the items
// not sent; Ctrl-C ends it as CANCELLED. A dry run reads the listing and sends no explicit call.
//
// Arguments: the transformation (exactly 1).
package regen

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/spf13/pflag"

	"github.com/cloudinary/cloudinary-cli/v2/internal/commands/assets"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/interact"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/output"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/runctx"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Use is the command's usage line.
const Use = "regen_derived <transformation>"

// Short is the command's one-line summary.
const Short = "Regenerate the derived assets of a transformation; asks first (-F or --yes)."

// Long is the command's help text.
const Long = "Each derived asset made with the transformation is generated again and invalidated on the CDN,\n" +
	"which counts toward transformation usage. Without -A only the first -n (default 10) are regenerated.\n" +
	"A named transformation may be given with or without its t_ prefix."

// MinArgs and MaxArgs: exactly one transformation.
const (
	MinArgs = 1
	MaxArgs = 1
)

// Defaults and limits, as in the old CLI.
const (
	DefaultMaxResults = 10
	MaxMaxResults     = 500
	// PageSize is the page size of -A.
	PageSize       = 500
	DefaultWorkers = 30
	// MaxPages bounds -A.
	MaxPages = 10000
)

// The values of the action field.
const (
	ActionRegenerated      = "regenerated"
	ActionProcessing       = "processing"
	ActionWouldRegenerate  = "would regenerate"
	FieldAction            = "action"
	FieldURL               = "url"
	EventPage              = "regen.page"
	EventItem              = "regen.item"
	EventCancelled         = "regen.cancelled"
	namedTransformationPre = "t_"
)

// Fields returns the declared field names of each item, in order: id, ok, error, action, url.
func Fields() []string { return append(output.BatchFields(), FieldAction, FieldURL) }

// Examples returns example command lines for help, as a new slice.
func Examples() []string {
	return []string{
		"cld regen_derived t_thumbnail -F",
		"cld regen_derived c_fill,w_100,h_100 -A --yes",
		"cld regen_derived thumbnail -A -ea -enu https://example.com/hook --dry-run",
	}
}

// OldShortFlags maps the old CLI's multi-letter short flags, which pflag cannot declare, to the
// long flags the integration layer rewrites them to before parsing.
func OldShortFlags() map[string]string {
	return map[string]string{"-enu": "--eager_notification_url", "-ea": "--eager_async"}
}

// OldTwoValueFlags maps the old CLI's two-value flags to their long flag: regen_derived has none.
func OldTwoValueFlags() map[string]string { return map[string]string{} }

// Options are the command's own flags.
type Options struct {
	// EagerNotificationURL is --eager_notification_url (old -enu): the webhook told when done.
	EagerNotificationURL string
	// EagerAsync is --eager_async (old -ea): regenerate in the background.
	EagerAsync bool
	// AutoPaginate is -A, --auto_paginate: every derived asset, not only the first -n.
	AutoPaginate bool
	// Force is -F, --force: do not ask.
	Force bool
	// MaxResults is -n, --max_results: how many derived assets without -A, 1 to 500.
	MaxResults    int
	MaxResultsSet bool
	// Workers is -w, --concurrent_workers: requests at once, at least 1 (default 30).
	Workers    int
	WorkersSet bool
}

// BindFlags adds the command's flags to fs, bound to o. Each long flag has a "-" spelling (shown
// in help) and an "_" spelling (hidden), the old CLI's.
func BindFlags(fs *pflag.FlagSet, o *Options) {
	b := binder{fs}
	b.str(&o.EagerNotificationURL, "eager_notification_url", "", "Webhook `url` told when the regeneration is done (old -enu)")
	b.boolean(&o.EagerAsync, "eager_async", "", "Regenerate in the background (old -ea)")
	b.boolean(&o.AutoPaginate, "auto_paginate", "A", "Regenerate every derived asset, not only the first -n")
	b.boolean(&o.Force, "force", "F", "Do not ask before regenerating (the same as --yes)")
	o.MaxResults = DefaultMaxResults
	b.integer(&assets.SetInt{P: &o.MaxResults, Given: &o.MaxResultsSet}, "max_results", "n", "Without -A, how many derived assets, 1 to 500")
	o.Workers = DefaultWorkers
	b.integer(&assets.SetInt{P: &o.Workers, Given: &o.WorkersSet}, "concurrent_workers", "w", "Requests at once, at least 1")
}

// binder declares a flag under its "-" spelling, and its "_" spelling hidden.
type binder struct{ fs *pflag.FlagSet }

func (b binder) alt(name string, add func(string)) {
	if alt := strings.ReplaceAll(name, "-", "_"); alt != strings.ReplaceAll(name, "_", "-") {
		add(alt)
		_ = b.fs.MarkHidden(alt)
	}
}

func (b binder) str(p *string, name, short, usage string) {
	b.fs.StringVarP(p, strings.ReplaceAll(name, "_", "-"), short, "", usage)
	b.alt(name, func(n string) { b.fs.StringVar(p, n, "", usage) })
}

func (b binder) boolean(p *bool, name, short, usage string) {
	b.fs.BoolVarP(p, strings.ReplaceAll(name, "_", "-"), short, false, usage)
	b.alt(name, func(n string) { b.fs.BoolVar(p, n, false, usage) })
}

func (b binder) integer(v *assets.SetInt, name, short, usage string) {
	b.fs.VarP(v, strings.ReplaceAll(name, "_", "-"), short, usage)
	b.alt(name, func(n string) { b.fs.Var(v, n, usage) })
}

// derived is one derived asset of the listing.
type derived struct {
	publicID, resourceType, typ string
}

// regenerated is one explicit call's answer.
type regenerated struct {
	action string
	url    any
}

// Run regenerates the derived assets of args[0] and returns one outcome per derived asset. It
// never writes to a stream: progress goes through rc.Progress.
func (o *Options) Run(rc *runctx.Context, args []string) (output.Result, error) {
	if err := o.check(args); err != nil {
		return output.Result{}, err
	}
	trans := args[0]
	creds, err := rc.Credentials()
	if err != nil {
		return output.Result{}, err
	}
	cl, err := rc.Client()
	if err != nil {
		return output.Result{}, err
	}
	list, named, more, err := o.list(rc, cl, creds.CloudName, trans)
	if err != nil {
		return output.Result{}, err
	}
	var warnings []string
	if more {
		which := fmt.Sprintf("Only the first %s of %s are", assets.Plural(len(list), "derived asset", "derived assets"), trans)
		if len(list) == 1 {
			which = "Only the first derived asset of " + trans + " is"
		}
		warnings = append(warnings, which+" regenerated; pass -A to regenerate all of them.")
	}
	if len(list) == 0 {
		res := output.Batch()
		res.Outcome = "No derived assets use " + trans + "; nothing to regenerate."
		return res, nil
	}
	if !o.Force {
		ok, err := interact.Confirm(rc, fmt.Sprintf("Regenerate %s of %s? Each is generated again and invalidated on the CDN, which counts toward transformation usage.",
			assets.Plural(len(list), "derived asset", "derived assets"), trans))
		var e *clierr.Error
		if errors.As(err, &e) && e.Code == clierr.Usage {
			e.Fix = "Pass -F (or --yes) to regenerate, or --dry-run to see what would be regenerated."
			return output.Result{}, e
		}
		if err != nil {
			return output.Result{}, err
		}
		if !ok {
			res := output.Batch()
			res.Outcome = "Nothing regenerated."
			res.Warnings = warnings
			return res, nil
		}
	}
	ids := make([]string, len(list))
	for i, d := range list {
		ids[i] = d.publicID
	}
	if rc.Options.DryRun {
		items := make([]output.ItemOutcome, len(list))
		for i, id := range ids {
			items[i] = output.ItemOutcome{ID: id, OK: true, Fields: fields(ActionWouldRegenerate, nil)}
		}
		res := output.Batch(items...)
		res.DryRun = true
		res.Warnings = warnings
		res.Outcome = fmt.Sprintf("Would regenerate %s of %s.", assets.Plural(len(list), "derived asset", "derived assets"), trans)
		return res, nil
	}

	eager := trans
	if named && !strings.HasPrefix(eager, namedTransformationPre) {
		eager = namedTransformationPre + eager
	}
	ctx := rc.Context()
	results, started, stopErr := assets.RunPool(ctx, o.Workers, list, func(ctx context.Context, _ int, d derived) (regenerated, error) {
		return o.explicit(ctx, cl, creds.CloudName, d, eager)
	}, func(err error) bool { _, ok := assets.Stop(err); return ok }, assets.PoolOptions{OnDone: func(done, total int) {
		rc.Progress(EventItem, output.Field{Name: "done", Value: done}, output.Field{Name: "total", Value: total})
	}})
	if assets.Interrupted(ctx, stopErr) {
		done := 0
		for i, s := range started {
			if s && results[i].Err == nil {
				done++
			}
		}
		return output.Result{}, assets.Cancelled(rc, EventCancelled, done, len(list))
	}
	items := assets.Outcomes(ids, results, started, stopErr, func(_ int, r regenerated) output.ItemOutcome {
		return output.ItemOutcome{OK: true, Fields: fields(r.action, r.url)}
	}, func(int) []output.Field { return fields(nil, nil) })
	res := output.Batch(items...)
	if e, ok := assets.Stop(stopErr); ok {
		res.Stop = e
	}
	res.Warnings = warnings
	res.Outcome = outcome(items, trans)
	if output.AnyRetryable(items) {
		res.Tips = []string{"Run the same command again to retry; regenerating a derived asset twice is safe."}
	}
	return res, nil
}

// check validates the arguments and flags before anything is read or sent.
func (o *Options) check(args []string) error {
	if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
		return assets.UsageError("regen_derived needs one transformation.",
			"Pass a transformation name (t_thumb or thumb) or string (c_fill,w_100), for example: cld regen_derived t_thumb -F")
	}
	// The transformation is a path value of the API: a "." or ".." segment, or an empty one from
	// a leading or doubled slash, would address another resource (as cld api refuses). One
	// trailing slash is allowed: the cloud records some transformations so (for example
	// "c_fill,w_28,h_22/f_auto/"), and that is the name their derived assets are listed under.
	for _, seg := range strings.Split(strings.TrimSuffix(args[0], "/"), "/") {
		switch seg {
		case ".", "..":
			return assets.UsageError("The transformation has a \".\" or \"..\" segment.",
				"Pass the transformation's name or string; segments of exactly . or .. are not allowed.")
		case "":
			return assets.UsageError("The transformation has an empty segment (a leading or doubled /).",
				"Pass the transformation without a leading or doubled /.")
		}
	}
	if o.MaxResults == 0 && !o.MaxResultsSet {
		o.MaxResults = DefaultMaxResults
	}
	if o.Workers == 0 && !o.WorkersSet {
		o.Workers = DefaultWorkers
	}
	if o.MaxResults < 1 || o.MaxResults > MaxMaxResults {
		return assets.UsageError(fmt.Sprintf("-n %d is out of range.", o.MaxResults), "Pass -n from 1 to 500, or -A for every derived asset.")
	}
	if o.Workers < 1 {
		return assets.UsageError(fmt.Sprintf("-w %d is not a number of workers.", o.Workers), "Pass -w 1 or more (default 30).")
	}
	return nil
}

// list reads the derived assets of trans: the first -n, or with -A every page. named is the
// service's "named"; more reports that the listing has more than was read (without -A).
func (o *Options) list(rc *runctx.Context, cl *transport.Client, cloud, trans string) (list []derived, named, more bool, err error) {
	base, err := assets.Path(cloud, "transformations")
	if err != nil {
		return nil, false, false, err
	}
	name, err := transport.PathSegment(trans, true)
	if err != nil {
		return nil, false, false, err
	}
	path := base + "/" + name
	size := o.MaxResults
	if o.AutoPaginate {
		size = PageSize
	}
	cursor := ""
	for pages := 1; ; pages++ {
		query := []transport.Pair{{Key: "max_results", Value: size}}
		if cursor != "" {
			query = append(query, transport.Pair{Key: "next_cursor", Value: cursor})
		}
		resp, err := cl.Do(rc.Context(), transport.Request{
			Method: http.MethodGet, Path: path, Query: query, Auth: transport.AuthBasic, Idempotent: true,
		})
		if err != nil {
			return nil, false, false, notFound(err, trans)
		}
		m, err := assets.Decode(resp.Body)
		if err != nil {
			return nil, false, false, err
		}
		if pages == 1 {
			named, _ = m["named"].(bool)
		}
		items, err := assets.ListField(m, "derived")
		if err != nil {
			return nil, false, false, err
		}
		for _, it := range items {
			d, _ := it.(map[string]any)
			list = append(list, derived{publicID: str(d["public_id"]), resourceType: str(d["resource_type"]), typ: str(d["type"])})
		}
		if pages > 1 {
			rc.Progress(EventPage, output.Field{Name: "pages", Value: pages}, output.Field{Name: "derived", Value: len(list)})
		}
		next, _ := m["next_cursor"].(string)
		if next == "" {
			return list, named, false, nil
		}
		if !o.AutoPaginate {
			return list, named, true, nil
		}
		if next == cursor {
			return nil, false, false, assets.RepeatedCursor()
		}
		if pages >= MaxPages {
			return list, named, true, nil
		}
		cursor = next
	}
}

// notFound gives a 404 of the listing a fix that says how to see the transformations.
func notFound(err error, trans string) error {
	var e *clierr.Error
	if errors.As(err, &e) && e.Code == clierr.NotFound {
		out := *e
		out.Message = "The transformation " + trans + " was not found."
		out.Fix = "List the transformations with: cld api transformations list-transformations"
		return &out
	}
	return err
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// explicit regenerates one derived asset with the explicit call the old CLI makes.
func (o *Options) explicit(ctx context.Context, cl *transport.Client, cloud string, d derived, eager string) (regenerated, error) {
	rt, typ := d.resourceType, d.typ
	if rt == "" {
		rt = "image"
	}
	if typ == "" {
		typ = "upload"
	}
	body := []transport.Pair{
		{Key: "public_id", Value: d.publicID},
		{Key: "type", Value: typ},
		{Key: "eager", Value: eager},
		{Key: "eager_async", Value: o.EagerAsync},
	}
	if o.EagerNotificationURL != "" {
		body = append(body, transport.Pair{Key: "eager_notification_url", Value: o.EagerNotificationURL})
	}
	body = append(body, transport.Pair{Key: "overwrite", Value: true}, transport.Pair{Key: "invalidate", Value: true})
	path, err := assets.Path(cloud, rt, "explicit")
	if err != nil {
		return regenerated{}, err
	}
	resp, err := cl.Do(ctx, transport.Request{
		Method:   http.MethodPost,
		Path:     path,
		Body:     body,
		Encoding: transport.EncodingForm,
		Auth:     transport.AuthSigned,
		Write:    true,
	})
	if err != nil {
		return regenerated{}, err
	}
	m, err := assets.Decode(resp.Body)
	if err != nil {
		return regenerated{}, err
	}
	r := regenerated{action: ActionRegenerated}
	if o.EagerAsync {
		r.action = ActionProcessing
	}
	if list, _ := m["eager"].([]any); len(list) > 0 {
		if e, ok := list[0].(map[string]any); ok {
			if u, ok := e["secure_url"].(string); ok && u != "" {
				r.url = u
			}
			switch strings.ToLower(str(e["status"])) {
			case "processing", "pending":
				r.action = ActionProcessing
			}
		}
	}
	return r, nil
}

// fields is an item's extra fields: action and url (nil for a failed item).
func fields(action, url any) []output.Field {
	return []output.Field{{Name: FieldAction, Value: action}, {Name: FieldURL, Value: url}}
}

func failed(items []output.ItemOutcome) int {
	n := 0
	for _, it := range items {
		if !it.OK {
			n++
		}
	}
	return n
}

// outcome is the sentence for people: "Regenerated 12 derived assets of <t>." with "(n still
// processing)" when any are, and "Regenerated 10 of 12 derived assets of <t>; 2 failed." when
// any failed.
func outcome(items []output.ItemOutcome, trans string) string {
	processing, nFailed := 0, failed(items)
	for _, it := range items {
		if it.OK && len(it.Fields) > 0 && it.Fields[0].Value == ActionProcessing {
			processing++
		}
	}
	ok := len(items) - nFailed
	var s string
	if nFailed == 0 {
		s = "Regenerated " + assets.Plural(ok, "derived asset", "derived assets") + " of " + trans
	} else {
		s = "Regenerated " + strconv.Itoa(ok) + " of " + assets.Plural(len(items), "derived asset", "derived assets") + " of " + trans
	}
	if processing > 0 {
		s += fmt.Sprintf(" (%d still processing)", processing)
	}
	if nFailed > 0 {
		s += fmt.Sprintf("; %d failed", nFailed)
	}
	return s + "."
}
