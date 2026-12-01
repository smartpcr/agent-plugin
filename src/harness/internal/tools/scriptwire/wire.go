// Package scriptwire is the tool endpoint's wire (DH-D-TOOLS-4, areas/tools.md
// sec. 6.3): the request and reply of one connection, their closed outcome set,
// and the client that sends one request. The endpoint serves it and the tool
// command line (dsh tool) sends it; neither imports the other.
package scriptwire

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

// Version is the wire version every request carries in V.
const Version = 1

// The methods: one request per connection.
const (
	MethodCall     = "call"
	MethodList     = "list"
	MethodDescribe = "describe"
)

// MaxFrameBytes bounds one request or reply line.
const MaxFrameBytes = 8 << 20

// Outcome is the closed class of a reply.
type Outcome string

// The outcomes.
const (
	OK            Outcome = "ok"
	ToolFailed    Outcome = "tool-failed"
	Refused       Outcome = "refused"
	Limit         Outcome = "limit"
	Cancelled     Outcome = "cancelled"
	TokenRejected Outcome = "token-rejected"
	BadRequest    Outcome = "bad-request"
	Unavailable   Outcome = "unavailable"
)

// Request is the params of every method. Unknown fields are refused.
type Request struct {
	V     int    `json:"v"`
	Token string `json:"token"`
	// Name is the tool of call and describe.
	Name string `json:"name,omitempty"`
	// Args is the call's arguments object.
	Args json.RawMessage `json:"args,omitempty"`
	// Attach asks that the nested result's images join the outer result.
	Attach bool `json:"attach,omitempty"`
}

// Error is why a reply is not ok.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
	Tool    string `json:"tool,omitempty"`
	// Limit names the bound that refused the call.
	Limit string `json:"limit,omitempty"`
	// Call is the nested call's id, when it reached the pipeline.
	Call string `json:"call,omitempty"`
}

// Tool is one script-reachable tool of list and describe.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

// Reply is the result of every method.
type Reply struct {
	Outcome Outcome `json:"outcome"`
	Error   *Error  `json:"error,omitempty"`
	// Value is the body's typed value of an ok call; Text its model-facing text.
	Value     json.RawMessage `json:"value,omitempty"`
	Text      string          `json:"text,omitempty"`
	Truncated bool            `json:"truncated,omitempty"`
	Call      string          `json:"call,omitempty"`
	// Tools is list's tools, or describe's one tool.
	Tools []Tool `json:"tools,omitempty"`
}

// Fail is a reply of outcome o with code and message.
func Fail(o Outcome, code, msg string) Reply {
	return Reply{Outcome: o, Error: &Error{Code: code, Message: msg}}
}

// Send sends one request of method to the endpoint at address (a Unix socket
// path) and returns its reply. A connection that cannot be made or that ends
// without a reply is an error the caller reports as unavailable.
func Send(ctx context.Context, address, method string, req Request) (Reply, error) {
	if req.V == 0 {
		req.V = Version
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", address)
	if err != nil {
		return Reply{}, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	params, err := json.Marshal(req)
	if err != nil {
		return Reply{}, err
	}
	w := jsonrpc.NewWriter(conn, MaxFrameBytes)
	if err := w.Write(&jsonrpc.Request{ID: jsonrpc.Int64ID(1), Method: method, Params: params}); err != nil {
		return Reply{}, err
	}
	f, err := jsonrpc.NewReader(conn, MaxFrameBytes).Read()
	if err != nil {
		if ctx.Err() != nil {
			return Reply{}, ctx.Err()
		}
		if errors.Is(err, io.EOF) {
			return Reply{}, errors.New("the endpoint closed the connection without a reply")
		}
		return Reply{}, err
	}
	resp, ok := f.(*jsonrpc.Response)
	if !ok {
		return Reply{}, fmt.Errorf("the endpoint answered with a %T, not a response", f)
	}
	if resp.Error != nil {
		return Reply{}, resp.Error
	}
	var r Reply
	if err := json.NewDecoder(bytes.NewReader(resp.Result)).Decode(&r); err != nil {
		return Reply{}, fmt.Errorf("the endpoint's reply does not decode: %w", err)
	}
	return r, nil
}
