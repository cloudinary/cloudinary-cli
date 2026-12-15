package notifications

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/cloudinary/cloudinary-cli/v2/internal/core/clierr"
	"github.com/cloudinary/cloudinary-cli/v2/internal/core/transport"
)

// Sender sends one API request; *transport.Client is one. It authenticates with the key pair
// (HTTP Basic) or, for a sign-in, the token.
type Sender interface {
	Do(ctx context.Context, req transport.Request) (transport.Response, error)
}

// Client reads and acknowledges the notifications of one product environment.
type Client struct {
	// Transport sends the requests.
	Transport Sender
	// Cloud is the product environment's cloud name.
	Cloud string
	// APIKey and Secret are the key pair held; Secret is "" for a sign-in. They are used only
	// to check signatures: the transport authenticates.
	APIKey, Secret string
	// NoVerify turns the signature check off (--no-verify).
	NoVerify bool
	// Sleep pauses before an acknowledgement is sent again; nil uses a timer.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Address is where messages are read: exactly one of a batch ID and a channel.
type Address struct {
	BatchID, Channel string
}

// ReceiveOptions are the limits of one read (contract, cld notifications receive).
type ReceiveOptions struct {
	// WaitSeconds is how long the read waits when there is nothing: 0 to 60.
	WaitSeconds int
	// MaxMessages is the most messages one read returns: 1 to 100.
	MaxMessages int
	// Visibility is how long, in seconds, a message read stays hidden from other reads: 1 to 600.
	Visibility int
	// Timeout limits the request; 0 is WaitSeconds plus 15 seconds (the edge holds a read for
	// up to 75 seconds).
	Timeout time.Duration
	// Once makes a rate-limit answer RATE_LIMITED at once, with its stated wait, instead of
	// being waited out by the transport: for a caller that waits within its own time limit.
	Once bool
}

// Limits of one read, from the service's reference.
const (
	MaxWaitSeconds = 60
	MaxMessages    = 100
	MaxVisibility  = 600
)

// readSlack is added to a read's wait for its own request limit.
const readSlack = 15 * time.Second

// DefaultReceiveOptions are the defaults of cld notifications receive: a 20-second wait, 10
// messages, 30 seconds of visibility.
func DefaultReceiveOptions() ReceiveOptions {
	return ReceiveOptions{WaitSeconds: 20, MaxMessages: 10, Visibility: 30}
}

func (o ReceiveOptions) requestTimeout() time.Duration {
	if o.Timeout > 0 {
		return o.Timeout
	}
	return time.Duration(o.WaitSeconds)*time.Second + readSlack
}

// Check returns USAGE, naming the flag, for an address or a limit Receive would refuse: what
// Receive checks before sending, for a caller that checks before it resolves credentials.
func Check(addr Address, o ReceiveOptions) error { return check(addr, o) }

// check returns USAGE, naming the flag, for an address or a limit the service would refuse.
func check(addr Address, o ReceiveOptions) error {
	usage := func(msg, fix string) error {
		e := clierr.New(clierr.Usage, msg)
		e.Fix = fix + " Nothing was sent."
		return e
	}
	switch {
	case addr.BatchID == "" && addr.Channel == "":
		return usage("Give --batch-id or --channel.", "Read one batch with --batch-id <id>, or one channel with --channel <name>.")
	case addr.BatchID != "" && addr.Channel != "":
		return usage("Give --batch-id or --channel, not both.", "Read one batch with --batch-id <id>, or one channel with --channel <name>.")
	case addr.Channel != "" && strings.TrimSpace(addr.Channel) == "":
		return usage("--channel is empty.", "Name the channel to read with --channel <name>.")
	}
	if addr.BatchID != "" {
		if err := CheckBatchID("--batch-id", addr.BatchID); err != nil {
			return err
		}
	}
	if o.WaitSeconds < 0 || o.WaitSeconds > MaxWaitSeconds {
		return usage(fmt.Sprintf("--wait-seconds %d is outside 0 to %d.", o.WaitSeconds, MaxWaitSeconds),
			fmt.Sprintf("Give --wait-seconds from 0 to %d.", MaxWaitSeconds))
	}
	if o.MaxMessages < 1 || o.MaxMessages > MaxMessages {
		return usage(fmt.Sprintf("--max %d is outside 1 to %d.", o.MaxMessages, MaxMessages),
			fmt.Sprintf("Give --max from 1 to %d.", MaxMessages))
	}
	if o.Visibility < 1 || o.Visibility > MaxVisibility {
		return usage(fmt.Sprintf("--visibility %d is outside 1 to %d.", o.Visibility, MaxVisibility),
			fmt.Sprintf("Give --visibility from 1 to %d seconds.", MaxVisibility))
	}
	return nil
}

// messagesPath is the path of the cloud's messages, with sub ("" or "/ack") appended.
func (c *Client) messagesPath(sub string) (string, error) {
	cloud, err := transport.PathSegmentFor("The cloud name", c.Cloud, false)
	if err != nil {
		return "", err
	}
	return "/v2/notifications/" + cloud + "/messages" + sub, nil
}

// Receive reads once from addr and returns the messages, each with its signature checked (see
// Message.Verification). An empty read is an empty, non-nil list: the service answers {} with
// no messages member. The address and limits are checked before anything is sent
// (USAGE). A refusal maps to a code and a fix (errors.go); a transport failure is returned as
// the transport reports it.
func (c *Client) Receive(ctx context.Context, addr Address, o ReceiveOptions) ([]Message, error) {
	var ref refusal
	req, err := c.readRequest(addr, o, &ref)
	if err != nil {
		return nil, err
	}
	resp, err := c.Transport.Do(ctx, req)
	if err != nil {
		return nil, ref.error(err)
	}
	msgs, err := parseRead(resp)
	if err != nil {
		return nil, err
	}
	for i := range msgs {
		verify(&msgs[i], c.APIKey, c.Secret, c.NoVerify)
	}
	return msgs, nil
}

// PlanReceive returns the description of the read Receive would send, and sends nothing: for a
// dry run, since a read hides what it returns for the visibility time. The read is handed to
// the transport as a write, which a dry-run transport answers with its description (method,
// URL, masked headers); a transport that answers otherwise is INTERNAL, so a misuse is never
// mistaken for a read.
func (c *Client) PlanReceive(ctx context.Context, addr Address, o ReceiveOptions) ([]byte, error) {
	var ref refusal
	req, err := c.readRequest(addr, o, &ref)
	if err != nil {
		return nil, err
	}
	req.Write = true
	resp, err := c.Transport.Do(ctx, req)
	if err != nil {
		return nil, ref.error(err)
	}
	if !resp.DryRun {
		return nil, clierr.New(clierr.Internal, "A planned read was answered as if it had been sent.")
	}
	return resp.Body, nil
}

// readRequest is the request of one read from addr, after the address and limits are checked
// (USAGE). Refusals are kept in ref.
func (c *Client) readRequest(addr Address, o ReceiveOptions, ref *refusal) (transport.Request, error) {
	if err := check(addr, o); err != nil {
		return transport.Request{}, err
	}
	path, err := c.messagesPath("")
	if err != nil {
		return transport.Request{}, err
	}
	q := make([]transport.Pair, 0, 4)
	if addr.BatchID != "" {
		q = append(q, transport.Pair{Key: "batch_id", Value: addr.BatchID})
	} else {
		q = append(q, transport.Pair{Key: "channel", Value: addr.Channel})
	}
	q = append(q,
		transport.Pair{Key: "wait_seconds", Value: o.WaitSeconds},
		transport.Pair{Key: "max_messages", Value: o.MaxMessages},
		transport.Pair{Key: "visibility_timeout", Value: o.Visibility},
	)
	return transport.Request{
		Method: "GET", Path: path, Query: q, Auth: transport.AuthBasic,
		Idempotent: true, Once: o.Once, Timeout: o.requestTimeout(), OnRefusal: ref.keep,
	}, nil
}

// parseRead reads a read's answer: an object whose messages member, when present and not null,
// is a list of messages. Anything else is API: it is never read as data.
func parseRead(resp transport.Response) ([]Message, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body, &doc); err != nil || doc == nil {
		return nil, transport.NotJSON(resp.Status)
	}
	var raws []json.RawMessage
	if raw, ok := doc["messages"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &raws); err != nil {
			return nil, unexpected(resp.Status)
		}
	}
	msgs := make([]Message, 0, len(raws))
	for _, raw := range raws {
		m, err := parseMessage(raw)
		if err != nil {
			return nil, unexpected(resp.Status)
		}
		msgs = append(msgs, m)
	}
	return msgs, nil
}

// unexpected is the API error for JSON that is not the answer the call needs.
func unexpected(status int) *clierr.Error {
	e := clierr.New(clierr.API, fmt.Sprintf("The notification service answered HTTP %d with JSON that is not the answer expected.", status))
	e.Fix = clierr.RetryThenReport("Run the same command again")
	return e
}
