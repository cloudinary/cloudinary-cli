package notifications

import (
	"context"
	"encoding/json"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// AckStatus is the service's answer for one handle, or WouldAck in a dry run.
type AckStatus string

// The statuses of an acknowledgement (stale, forbidden and unavailable are from the reference;
// the others were observed). A status the service adds later is kept as sent.
const (
	Acked       AckStatus = "acked"
	Expired     AckStatus = "expired"
	Stale       AckStatus = "stale"
	Malformed   AckStatus = "malformed"
	Forbidden   AckStatus = "forbidden"
	Unavailable AckStatus = "unavailable"
	// WouldAck is a dry run's status: nothing was sent.
	WouldAck AckStatus = "would acknowledge"
)

// AckResult is the outcome for one handle.
type AckResult struct {
	Handle string
	Status AckStatus
}

// Limits of acknowledging.
const (
	// AckGroup is the most handles sent in one request.
	AckGroup = 100
	// ackResends is how many times a handle answered unavailable is sent again.
	ackResends = 3
)

// RetryPause is the pause before the attempt-th try again (from 0): 1, 2 and 4 seconds, then 5.
func RetryPause(attempt int) time.Duration {
	switch attempt {
	case 0:
		return time.Second
	case 1:
		return 2 * time.Second
	case 2:
		return 4 * time.Second
	}
	return 5 * time.Second
}

// Ack acknowledges handles, in groups of AckGroup, and returns one result per handle in the
// order given. A handle answered unavailable, or left out of the answer, is sent again with the
// others like it, up to 3 times after the pauses of RetryPause; then it stays unavailable. In a
// transport dry run nothing is sent and every status is WouldAck. When a request fails, the
// results of the groups already answered are returned with the error; when a pause before a
// resend fails (ctx done, or Sleep refused it), so are the group's answers so far.
func (c *Client) Ack(ctx context.Context, handles []string) ([]AckResult, error) {
	path, err := c.messagesPath("/ack")
	if err != nil {
		return nil, err
	}
	out := make([]AckResult, 0, len(handles))
	for start := 0; start < len(handles); start += AckGroup {
		group := handles[start:min(len(handles), start+AckGroup)]
		res, err := c.ackGroup(ctx, path, group)
		out = append(out, res...)
		if err != nil {
			return out, err
		}
	}
	return out, nil
}

// ackGroup acknowledges at most AckGroup handles, sending again those answered unavailable.
func (c *Client) ackGroup(ctx context.Context, path string, handles []string) ([]AckResult, error) {
	res := make([]AckResult, len(handles))
	pending := make([]int, len(handles)) // indexes into handles still to send
	for i, h := range handles {
		res[i] = AckResult{Handle: h, Status: Unavailable}
		pending[i] = i
	}
	for attempt := 0; ; attempt++ {
		send := make([]string, len(pending))
		for i, idx := range pending {
			send[i] = handles[idx]
		}
		got, dry, err := c.ackOnce(ctx, path, send)
		if err != nil {
			return nil, err
		}
		var again []int
		for i, idx := range pending {
			switch {
			case dry:
				res[idx].Status = WouldAck
			default:
				st, ok := got.status(i, send[i])
				if !ok {
					st = Unavailable
				}
				res[idx].Status = st
				if st == Unavailable {
					again = append(again, idx)
				}
			}
		}
		if len(again) == 0 || attempt == ackResends {
			return res, nil
		}
		if err := c.sleep(ctx, RetryPause(attempt)); err != nil {
			// Not sent again (cancelled, or out of time): what was answered stands, the
			// handles not acknowledged keep their last answer.
			return res, err
		}
		pending = again
	}
}

// ackResults is the answer to one acknowledgement.
type ackResults struct {
	Results []struct {
		Handle string    `json:"receipt_handle"`
		Status AckStatus `json:"status"`
	} `json:"results"`
}

// status returns the status of the i-th handle sent, h: the i-th result when it names h, else
// the first result that does.
func (a ackResults) status(i int, h string) (AckStatus, bool) {
	if i < len(a.Results) && a.Results[i].Handle == h {
		return a.Results[i].Status, true
	}
	for _, r := range a.Results {
		if r.Handle == h {
			return r.Status, true
		}
	}
	return "", false
}

// ackOnce sends one acknowledgement; dry reports a dry run's answer.
func (c *Client) ackOnce(ctx context.Context, path string, handles []string) (ackResults, bool, error) {
	body, err := json.Marshal(struct {
		Handles []string `json:"receipt_handles"`
	}{handles})
	if err != nil {
		return ackResults{}, false, err
	}
	var ref refusal
	resp, err := c.Transport.Do(ctx, transport.Request{
		Method: "POST", Path: path, JSONBody: body, Encoding: transport.EncodingJSON,
		Auth: transport.AuthBasic, Write: true, Idempotent: true, OnRefusal: ref.keep,
	})
	if err != nil {
		return ackResults{}, false, ref.error(err)
	}
	if resp.DryRun {
		return ackResults{}, true, nil
	}
	var a ackResults
	var doc map[string]json.RawMessage
	if json.Unmarshal(resp.Body, &doc) != nil || doc == nil {
		return ackResults{}, false, transport.NotJSON(resp.Status)
	}
	if json.Unmarshal(resp.Body, &a) != nil {
		return ackResults{}, false, unexpected(resp.Status)
	}
	return a, false, nil
}

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
