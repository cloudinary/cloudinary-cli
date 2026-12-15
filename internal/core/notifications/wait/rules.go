// Package wait is the shared waiter of --wait: the completion rule of each kind of
// work, the table of operations --wait is offered on, and the loop that reads one batch ID's
// notifications until the rule is met, then, separately, acknowledges them.
//
// The package uses only the standard library and other internal/core packages, and writes to
// no stream.
package wait

import (
	"encoding/json"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/notifications"
)

// Kind is a kind of work, which says what finishes it (contract, Completion rules).
type Kind string

const (
	// KindNone: nothing ran in the background; finished at once, nothing is read.
	KindNone Kind = "none"
	// KindUploadAsync: an upload sent with async=true (status pending).
	KindUploadAsync Kind = "upload-async"
	// KindEager: an upload's or explicit's eager transformations run in the background.
	KindEager Kind = "eager"
	// KindArchive: generate_archive with async=true (status processing).
	KindArchive Kind = "archive"
	// KindExplode: explode (status processing).
	KindExplode Kind = "explode"
)

// Rule says when the work behind one response is finished.
type Rule struct {
	// Kind is the kind of work.
	Kind Kind
	// Operation is the operation ID the response answered.
	Operation string
	// Eager is how many eager transformations the response listed as processing, for KindEager;
	// for KindUploadAsync the upload notification says.
	Eager int
	// NeedUpload is true for an upload's eager work: the upload notification is expected too.
	NeedUpload bool
}

// Operation is one operation --wait is offered on.
type Operation struct {
	// ID is the operation ID (cld upload uses "upload").
	ID string
	// Help is the line the operation's help shows.
	Help string
}

// Operations are the operations --wait is offered on: exactly those whose completion was
// observed against the service.
var Operations = []Operation{
	{ID: "upload", Help: "--wait: waits for the upload and eager notifications"},
	{ID: "uploadNoResourceType", Help: "--wait: waits for the upload and eager notifications"},
	{ID: "explicitAsset", Help: "--wait: waits for the eager notification (with --eager-async)"},
	{ID: "generateArchive", Help: "--wait: waits for the archive (with --async)"},
	{ID: "explodeResource", Help: "--wait: waits for the derived pages"},
}

// Supported returns the operation with ID id and whether --wait is offered on it.
func Supported(id string) (Operation, bool) {
	for _, op := range Operations {
		if op.ID == id {
			return op, true
		}
	}
	return Operation{}, false
}

// NotOffered is the USAGE error for --wait on an operation it is not offered on.
func NotOffered(id string) *clierr.Error {
	e := clierr.New(clierr.Usage, "--wait is not offered for "+id+".")
	e.Fix = "Send it with --notification-url '" + notifications.PollTarget + "' --batch-id <id>, then run cld notifications receive --batch-id <id>."
	return e
}

// response is what a rule reads of the first response.
type response struct {
	Status string `json:"status"`
	Eager  []struct {
		Status string `json:"status"`
	} `json:"eager"`
}

func busy(status string) bool { return status == "pending" || status == "processing" }

// processing counts the eager entries with status processing.
func (r response) processing() int {
	n := 0
	for _, e := range r.Eager {
		if e.Status == "processing" {
			n++
		}
	}
	return n
}

// RuleFor returns the rule for the response body of operation: KindNone when nothing in it is
// pending or processing. An operation --wait is not offered on is USAGE (NotOffered); a body
// that is not a JSON object is API.
func RuleFor(operation string, body []byte) (Rule, error) {
	if _, ok := Supported(operation); !ok {
		return Rule{}, NotOffered(operation)
	}
	var r response
	var obj map[string]json.RawMessage
	if json.Unmarshal(body, &obj) != nil || obj == nil || json.Unmarshal(body, &r) != nil {
		e := clierr.New(clierr.API, "The response to wait on is not a JSON object.")
		e.Fix = "Run the same command again without --wait. " + clierr.ReportFix
		return Rule{}, e
	}
	rule := Rule{Kind: KindNone, Operation: operation}
	switch operation {
	case "upload", "uploadNoResourceType":
		switch {
		case busy(r.Status):
			rule.Kind = KindUploadAsync
		case r.processing() > 0:
			rule.Kind, rule.Eager, rule.NeedUpload = KindEager, len(r.Eager), true
		}
	case "explicitAsset":
		if r.processing() > 0 {
			rule.Kind, rule.Eager = KindEager, len(r.Eager)
		}
	case "generateArchive":
		if busy(r.Status) {
			rule.Kind = KindArchive
		}
	case "explodeResource":
		if busy(r.Status) {
			rule.Kind = KindExplode
		}
	}
	return rule, nil
}

// State is where the work stands.
type State string

const (
	// Pending: not finished yet.
	Pending State = "pending"
	// Complete: finished.
	Complete State = "complete"
	// Failed: the service reported a failure.
	Failed State = "failed"
)

// Status is the rule's verdict on the messages read so far.
type Status struct {
	State State
	// Upload, Eager and Result are the messages used in each role: the upload notification,
	// the eager notification, and the archive's or explode's notification.
	Upload, Eager, Result *notifications.Message
	// Used are the messages the rule used, in the order given; Unrecognised the others.
	Used, Unrecognised []notifications.Message
	// Failure is the service's message for a failure: an eager entry's reason, or an error
	// notification's message. FailStatus is the error notification's status, 0 for none.
	Failure    string
	FailStatus int
}

// notification is what a rule reads of a notification.
type notification struct {
	Eager []struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
	} `json:"eager"`
	Error struct {
		Message string `json:"message"`
		Status  int    `json:"status"`
	} `json:"error"`
}

func parse(m *notifications.Message) notification {
	var n notification
	_ = json.Unmarshal(m.Notification, &n)
	return n
}

// Evaluate applies the rule to msgs, the de-duplicated messages read under batchID, in the
// order they arrived (any order: eager can come before upload). A message is matched by the
// envelope's batch ID, never by a batch_id inside the notification. A message the rule does
// not expect, or a second one for a role already filled, is unrecognised.
func (r Rule) Evaluate(batchID string, msgs []notifications.Message) Status {
	var s Status
	if r.Kind == KindNone {
		s.State = Complete
		s.Unrecognised = append(s.Unrecognised, msgs...)
		return s
	}
	s.State = Pending
	for i := range msgs {
		m := msgs[i]
		slot := r.slot(&s, &m, batchID)
		if slot == nil || *slot != nil {
			s.Unrecognised = append(s.Unrecognised, m)
			continue
		}
		*slot = &m
		s.Used = append(s.Used, m)
		n := parse(&m)
		switch {
		case m.Type() == "error" && s.Failure == "" && s.FailStatus == 0:
			s.State, s.Failure, s.FailStatus = Failed, n.Error.Message, n.Error.Status
			if s.Failure == "" {
				s.Failure = "The background work failed."
			}
		case m.Type() == "eager" && s.State != Failed:
			for _, e := range n.Eager {
				if e.Status == "failed" {
					s.State, s.Failure = Failed, e.Reason
					if s.Failure == "" {
						s.Failure = "An eager transformation failed."
					}
					break
				}
			}
		}
	}
	if s.State == Pending && r.finished(&s) {
		s.State = Complete
	}
	return s
}

// slot returns where m goes in s, or nil when the rule does not expect it. An error
// notification takes the Result slot.
func (r Rule) slot(s *Status, m *notifications.Message, batchID string) **notifications.Message {
	if m.BatchID != batchID {
		return nil
	}
	switch t := m.Type(); {
	case t == "error":
		return &s.Result
	case t == "upload" && (r.Kind == KindUploadAsync || r.NeedUpload):
		return &s.Upload
	case t == "eager" && (r.Kind == KindUploadAsync || r.Kind == KindEager):
		return &s.Eager
	case t == "generate_archive" && r.Kind == KindArchive, t == "explode" && r.Kind == KindExplode:
		return &s.Result
	}
	return nil
}

// expected is how many messages the rule waits for in all, given what s holds; 0 when that is
// not known yet (an asynchronous upload before its upload notification) or nothing is read.
func (r Rule) expected(s *Status) int {
	switch r.Kind {
	case KindArchive, KindExplode:
		return 1
	case KindEager:
		if r.NeedUpload {
			return 2
		}
		return 1
	case KindUploadAsync:
		if s.Upload == nil {
			return 0
		}
		for _, e := range parse(s.Upload).Eager {
			if e.Status == "processing" {
				return 2
			}
		}
		return 1
	}
	return 0
}

// finished reports whether s holds every message the rule waits for.
func (r Rule) finished(s *Status) bool {
	eagerCovers := func(want int) bool {
		return s.Eager != nil && len(parse(s.Eager).Eager) >= want
	}
	switch r.Kind {
	case KindUploadAsync:
		if s.Upload == nil {
			return false
		}
		up := parse(s.Upload)
		processing := 0
		for _, e := range up.Eager {
			if e.Status == "processing" {
				processing++
			}
		}
		return processing == 0 || eagerCovers(len(up.Eager))
	case KindEager:
		return (!r.NeedUpload || s.Upload != nil) && eagerCovers(r.Eager)
	case KindArchive, KindExplode:
		return s.Result != nil
	}
	return false
}
