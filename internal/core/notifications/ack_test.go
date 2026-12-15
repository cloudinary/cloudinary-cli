package notifications

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// ackAnswer is an ack answer giving each handle of handles the status the function picks.
func ackAnswer(handles []string, status func(string) string) answer {
	type res struct {
		Handle string `json:"receipt_handle"`
		Status string `json:"status"`
	}
	out := struct {
		Results []res `json:"results"`
	}{}
	for _, h := range handles {
		out.Results = append(out.Results, res{h, status(h)})
	}
	b, _ := json.Marshal(out)
	return okBody(string(b))
}

func sentHandles(t *testing.T, body string) []string {
	t.Helper()
	var doc struct {
		Handles []string `json:"receipt_handles"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		t.Fatalf("ack body %q: %v", body, err)
	}
	return doc.Handles
}

func statuses(rs []AckResult) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.Handle + "=" + string(r.Status)
	}
	return out
}

// TestAckGroupsOf100: 250 handles go in three POSTs of 100, 100 and 50, in the order given, as
// {"receipt_handles":[...]}, with the key pair; the results keep that order.
func TestAckGroupsOf100(t *testing.T) {
	t.Parallel()
	handles := make([]string, 250)
	for i := range handles {
		handles[i] = fmt.Sprintf("h-%03d", i)
	}
	acked := func(string) string { return "acked" }
	s := &script{t: t, answers: []answer{
		ackAnswer(handles[:100], acked), ackAnswer(handles[100:200], acked), ackAnswer(handles[200:], acked),
	}}
	c, _ := newTestClient(s)
	rs, err := c.Ack(context.Background(), handles)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.calls) != 3 {
		t.Fatalf("%d requests", len(s.calls))
	}
	for i, call := range s.calls {
		if call.method != "POST" || call.url != testHost+"/v2/notifications/demo/messages/ack" {
			t.Errorf("request %d: %s %s", i, call.method, call.url)
		}
		if ct := call.header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("request %d: Content-Type %q", i, ct)
		}
		if !strings.HasPrefix(call.header.Get("Authorization"), "Basic ") {
			t.Errorf("request %d: Authorization %q", i, call.header.Get("Authorization"))
		}
		want := handles[i*100 : min(250, i*100+100)]
		if got := sentHandles(t, call.body); !reflect.DeepEqual(got, want) {
			t.Errorf("request %d sent %d handles, from %v", i, len(got), got[:1])
		}
	}
	if len(rs) != 250 {
		t.Fatalf("%d results", len(rs))
	}
	for i, r := range rs {
		if r.Handle != handles[i] || r.Status != Acked {
			t.Errorf("result %d: %+v", i, r)
		}
	}
}

// TestAckRecorded: the recorded acknowledgement answers, replayed.
func TestAckRecorded(t *testing.T) {
	t.Parallel()
	var rec struct {
		Exchanges []struct {
			Sent   json.RawMessage `json:"sent"`
			Status int             `json:"status"`
			Body   json.RawMessage `json:"body"`
		} `json:"exchanges"`
	}
	if err := json.Unmarshal(readRecording(t, "ack-results.json"), &rec); err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"handle-a-1=expired", "handle-a-2=acked"},
		{"handle-a-2=expired", "not-a-handle!=malformed", "handle-a-1=expired"},
	}
	for i, ex := range rec.Exchanges {
		handles := sentHandles(t, string(ex.Sent))
		s := &script{t: t, answers: []answer{{status: ex.Status, body: string(ex.Body)}}}
		c, _ := newTestClient(s)
		rs, err := c.Ack(context.Background(), handles)
		if err != nil {
			t.Fatal(err)
		}
		if got := statuses(rs); !reflect.DeepEqual(got, want[i]) {
			t.Errorf("exchange %d: %v, want %v", i, got, want[i])
		}
		if got := sentHandles(t, s.calls[0].body); !reflect.DeepEqual(got, handles) {
			t.Errorf("exchange %d sent %v", i, got)
		}
	}
}

// TestAckUnavailableResent: a handle the service could not process is sent again, alone with
// the others it could not, up to 3 times, after the pauses 1, 2 and 4 seconds; then it stays
// unavailable.
func TestAckUnavailableResent(t *testing.T) {
	t.Parallel()
	unavailable := func(h string) string {
		if h == "h2" {
			return "unavailable"
		}
		return "acked"
	}
	s := &script{t: t, answers: []answer{
		ackAnswer([]string{"h1", "h2", "h3"}, unavailable),
		ackAnswer([]string{"h2"}, unavailable),
		ackAnswer([]string{"h2"}, unavailable),
		ackAnswer([]string{"h2"}, unavailable),
	}}
	c, sl := newTestClient(s)
	rs, err := c.Ack(context.Background(), []string{"h1", "h2", "h3"})
	if err != nil {
		t.Fatal(err)
	}
	if got := statuses(rs); !reflect.DeepEqual(got, []string{"h1=acked", "h2=unavailable", "h3=acked"}) {
		t.Errorf("results %v", got)
	}
	if len(s.calls) != 4 {
		t.Fatalf("%d requests, want 4", len(s.calls))
	}
	for _, call := range s.calls[1:] {
		if got := sentHandles(t, call.body); !reflect.DeepEqual(got, []string{"h2"}) {
			t.Errorf("resent %v", got)
		}
	}
	if !reflect.DeepEqual(sl.waits, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}) {
		t.Errorf("pauses %v", sl.waits)
	}

	// Acknowledged on the second try.
	s = &script{t: t, answers: []answer{
		ackAnswer([]string{"h1", "h2"}, unavailable),
		ackAnswer([]string{"h2"}, func(string) string { return "acked" }),
	}}
	c, _ = newTestClient(s)
	rs, err = c.Ack(context.Background(), []string{"h1", "h2"})
	if err != nil || !reflect.DeepEqual(statuses(rs), []string{"h1=acked", "h2=acked"}) || len(s.calls) != 2 {
		t.Errorf("results %v, err %v, requests %d", statuses(rs), err, len(s.calls))
	}
}

// TestAckMatchesByHandle: results in another order are matched by handle; a handle the answer
// leaves out is unavailable (and sent again); an unknown status is kept as sent.
func TestAckMatchesByHandle(t *testing.T) {
	t.Parallel()
	s := &script{t: t, answers: []answer{
		okBody(`{"results":[{"receipt_handle":"h2","status":"stale"},{"receipt_handle":"h1","status":"forbidden"},{"receipt_handle":"h4","status":"brand_new"}]}`),
		okBody(`{"results":[{"receipt_handle":"h3","status":"acked"}]}`),
	}}
	c, _ := newTestClient(s)
	rs, err := c.Ack(context.Background(), []string{"h1", "h2", "h3", "h4"})
	if err != nil {
		t.Fatal(err)
	}
	if got := statuses(rs); !reflect.DeepEqual(got, []string{"h1=forbidden", "h2=stale", "h3=acked", "h4=brand_new"}) {
		t.Errorf("results %v", got)
	}
}

// TestAckDryRun: a dry run sends nothing and answers would acknowledge for each handle.
func TestAckDryRun(t *testing.T) {
	t.Parallel()
	s := &script{t: t}
	c, _ := newTestClient(s)
	c.Transport.(*transport.Client).DryRun = true
	rs, err := c.Ack(context.Background(), []string{"h1", "h2"})
	if err != nil {
		t.Fatal(err)
	}
	if got := statuses(rs); !reflect.DeepEqual(got, []string{"h1=would acknowledge", "h2=would acknowledge"}) || len(s.calls) != 0 {
		t.Errorf("results %v, requests %d", got, len(s.calls))
	}
}

// TestAckNothing: no handle sends nothing.
func TestAckNothing(t *testing.T) {
	t.Parallel()
	s := &script{t: t}
	c, _ := newTestClient(s)
	if rs, err := c.Ack(context.Background(), nil); err != nil || len(rs) != 0 || len(s.calls) != 0 {
		t.Errorf("results %v, err %v, requests %d", rs, err, len(s.calls))
	}
}

// TestAckFailureKeepsEarlierResults: when a later group fails, the results of the groups
// already answered are returned with the error.
func TestAckFailureKeepsEarlierResults(t *testing.T) {
	t.Parallel()
	handles := make([]string, 150)
	for i := range handles {
		handles[i] = fmt.Sprintf("h-%03d", i)
	}
	s := &script{t: t, answers: []answer{
		ackAnswer(handles[:100], func(string) string { return "acked" }),
		{status: 401, body: `{"error":{"code":"NT_00101","message":"authentication failed","details":{"reason":"Invalid api_key"}}}`},
	}}
	c, _ := newTestClient(s)
	rs, err := c.Ack(context.Background(), handles)
	_ = asCode(t, err, "AUTH_INVALID")
	if len(rs) != 100 || rs[99].Status != Acked {
		t.Errorf("%d results kept", len(rs))
	}
}

// TestAckNotJSON: an answer that is not the results list is API.
func TestAckNotJSON(t *testing.T) {
	t.Parallel()
	for _, body := range []string{`<html/>`, `{"results":{}}`, `[]`} {
		s := &script{t: t, answers: []answer{okBody(body)}}
		c, _ := newTestClient(s)
		_, err := c.Ack(context.Background(), []string{"h1"})
		_ = asCode(t, err, "API")
	}
}
