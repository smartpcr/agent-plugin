package endpoint

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"time"

	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/scriptwire"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
)

func (e *Endpoint) accept() {
	defer e.wg.Done()
	var delay time.Duration
	for {
		c, err := e.ln.Accept()
		if err != nil {
			if e.ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			// A persistent error such as EMFILE would otherwise spin a core;
			// back off as net/http.Server does until an accept succeeds.
			if delay == 0 {
				delay = 5 * time.Millisecond
			} else {
				delay = min(2*delay, time.Second)
			}
			t := time.NewTimer(delay)
			select {
			case <-e.ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
			continue
		}
		delay = 0
		select {
		case e.conns <- struct{}{}:
		default:
			// Over the bound a few connections still get a reply naming it,
			// read within a short deadline; past those the connection is
			// closed unread, so the goroutines and buffers stay bounded.
			select {
			case e.overflow <- struct{}{}:
			default:
				_ = c.Close()
				continue
			}
			e.wg.Add(1)
			go func() {
				defer e.wg.Done()
				defer func() { <-e.overflow }()
				e.serve(c, refuseAll(scriptwire.Reply{Outcome: scriptwire.Limit,
					Error: &scriptwire.Error{Code: string(tools.CodeLimit), Limit: "maxConnections", Message: "too many connections to the tool endpoint"}}),
					min(e.cfg.RequestTimeout, RefusalTimeout))
			}()
			continue
		}
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			defer func() { <-e.conns }()
			e.serve(c, e.methods(), e.cfg.RequestTimeout)
		}()
	}
}

// serve answers the one request of c. The request must arrive within timeout;
// the call it starts is bounded by its outer call instead.
func (e *Endpoint) serve(c net.Conn, methods map[string]jsonrpc.Handler, timeout time.Duration) {
	_ = c.SetReadDeadline(time.Now().Add(timeout))
	wrapped := make(map[string]jsonrpc.Handler, len(methods))
	for name, h := range methods {
		wrapped[name] = func(ctx context.Context, params json.RawMessage) (any, error) {
			_ = c.SetReadDeadline(time.Time{})
			return h(ctx, params)
		}
	}
	_ = jsonrpc.ServeOne(e.ctx, c, c, jsonrpc.Options{Methods: wrapped, MaxFrameBytes: scriptwire.MaxFrameBytes})
}

func refuseAll(r scriptwire.Reply) map[string]jsonrpc.Handler {
	h := func(context.Context, json.RawMessage) (any, error) { return r, nil }
	return map[string]jsonrpc.Handler{scriptwire.MethodCall: h, scriptwire.MethodList: h, scriptwire.MethodDescribe: h}
}

func (e *Endpoint) methods() map[string]jsonrpc.Handler {
	return map[string]jsonrpc.Handler{
		scriptwire.MethodCall:     e.withLease(e.call),
		scriptwire.MethodList:     e.withLease(e.list),
		scriptwire.MethodDescribe: e.withLease(e.describe),
	}
}

// withLease decodes the request strictly and finds its token's lease before h
// runs: a request without a live token is refused before stage 0, and nothing
// is logged for it.
func (e *Endpoint) withLease(h func(ctx context.Context, l *lease, req scriptwire.Request) scriptwire.Reply) jsonrpc.Handler {
	return func(ctx context.Context, params json.RawMessage) (any, error) {
		var req scriptwire.Request
		dec := json.NewDecoder(bytes.NewReader(params))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			return scriptwire.Fail(scriptwire.BadRequest, string(tools.CodeBadRequest), "the request does not decode: "+err.Error()), nil
		}
		if req.V != scriptwire.Version {
			return scriptwire.Fail(scriptwire.BadRequest, string(tools.CodeBadRequest), "the request's v is not 1"), nil
		}
		l := e.lookup(req.Token)
		if req.Token == "" || l == nil {
			return scriptwire.Fail(scriptwire.TokenRejected, string(tools.CodeTokenRejected), "the call token is unknown or was revoked"), nil
		}
		return h(ctx, l, req), nil
	}
}

// reachable is the script-reachable tool name of the outer call's step view.
func reachable(l *lease, name string) (*tools.Declaration, bool) {
	d, ok := l.grant.View.Lookup(name)
	if !ok || !d.Reaches(tools.OriginScript) {
		return nil, false
	}
	return d, true
}

func describe(d *tools.Declaration, params bool) scriptwire.Tool {
	t := scriptwire.Tool{Name: d.Name(), Description: d.Description()}
	if params {
		t.Parameters = d.Schema().Parameters
	}
	return t
}

func (e *Endpoint) list(_ context.Context, l *lease, req scriptwire.Request) scriptwire.Reply {
	if req.Name != "" || len(req.Args) > 0 || req.Attach {
		return scriptwire.Fail(scriptwire.BadRequest, string(tools.CodeBadRequest), "list takes no name, args or attach")
	}
	out := []scriptwire.Tool{}
	for _, d := range l.grant.View.Tools() {
		if d.Reaches(tools.OriginScript) {
			out = append(out, describe(d, false))
		}
	}
	return scriptwire.Reply{Outcome: scriptwire.OK, Tools: out}
}

func (e *Endpoint) describe(_ context.Context, l *lease, req scriptwire.Request) scriptwire.Reply {
	if len(req.Args) > 0 || req.Attach {
		return scriptwire.Fail(scriptwire.BadRequest, string(tools.CodeBadRequest), "describe takes only a name")
	}
	d, ok := reachable(l, req.Name)
	if !ok {
		r := scriptwire.Fail(scriptwire.BadRequest, string(tools.CodeUnknownTool), "no script-reachable tool is named "+req.Name)
		r.Error.Tool = req.Name
		return r
	}
	return scriptwire.Reply{Outcome: scriptwire.OK, Tools: []scriptwire.Tool{describe(d, true)}}
}

// call runs one nested call through tools.Service, attributed to the outer
// call, and appends tool/endpoint-call once it settled.
func (e *Endpoint) call(ctx context.Context, l *lease, req scriptwire.Request) scriptwire.Reply {
	if req.Attach {
		// Image attachments are not delivered at M4: refuse rather than answer
		// ok without the images asked for.
		return scriptwire.Fail(scriptwire.BadRequest, string(tools.CodeBadRequest), "attach is not supported by this endpoint")
	}
	args := bytes.TrimSpace(req.Args)
	if len(args) == 0 {
		args = []byte("{}")
	}
	if args[0] != '{' {
		return scriptwire.Fail(scriptwire.BadRequest, string(tools.CodeBadRequest), "args is not a JSON object")
	}
	d, ok := reachable(l, req.Name)
	if !ok {
		r := scriptwire.Fail(scriptwire.BadRequest, string(tools.CodeUnknownTool), "no script-reachable tool is named "+req.Name)
		r.Error.Tool = req.Name
		return r
	}
	id, bound, ok := l.admit(time.Now())
	if !ok {
		if bound == "" {
			return scriptwire.Fail(scriptwire.TokenRejected, string(tools.CodeTokenRejected), "the call token was revoked")
		}
		return scriptwire.Reply{Outcome: scriptwire.Limit, Error: &scriptwire.Error{Code: string(tools.CodeLimit), Tool: req.Name,
			Limit: bound, Message: "the outer call's bound " + bound + " refused this nested call"}}
	}
	defer l.done()
	// The nested call ends with its outer call's token or with the script's
	// connection, whichever ends first.
	cctx, cancel := context.WithCancelCause(l.ctx)
	defer cancel(nil)
	stop := context.AfterFunc(ctx, func() { cancel(context.Cause(ctx)) })
	defer stop()
	ov := d.Classify(args)
	if slices.Contains(l.grant.ForceExclusive, req.Name) {
		ov = tools.Exclusive
	}
	release, err := l.schedule(cctx, ov)
	if err != nil {
		return scriptwire.Reply{Outcome: scriptwire.Cancelled, Error: &scriptwire.Error{Code: string(tools.CodeAbortedBeforeStart),
			Tool: req.Name, Message: "cancelled before start: " + err.Error()}}
	}
	br, err := e.svc.ExecuteBatch(cctx, tools.Batch{View: l.grant.View, Log: l.grant.Log, Origin: tools.OriginScript,
		Parent: l.grant.CallID, Calls: []tools.CallRequest{{ID: id, Name: req.Name, Arguments: string(args)}}})
	release()
	if err != nil || len(br.Results) != 1 {
		msg := "the pipeline returned no result"
		if err != nil {
			msg = err.Error()
		}
		return scriptwire.Reply{Outcome: scriptwire.Unavailable, Call: id,
			Error: &scriptwire.Error{Code: string(tools.CodeEndpointUnavailable), Tool: req.Name, Call: id, Message: msg}}
	}
	reply := e.reply(br.Results[0], id)
	code := br.Results[0].Code
	if code == "" && reply.Error != nil {
		code = tools.Code(reply.Error.Code)
	}
	draft, err := tools.EndpointCallType.Draft(tools.EndpointCall{CallID: id, Parent: l.grant.CallID, Tool: req.Name,
		Outcome: string(reply.Outcome), Code: code})
	if err == nil {
		_, err = l.grant.Log.Append(context.WithoutCancel(cctx), draft)
	}
	if err != nil && reply.Outcome == scriptwire.OK {
		return scriptwire.Reply{Outcome: scriptwire.Unavailable, Call: id, Error: &scriptwire.Error{Code: string(tools.CodeEndpointUnavailable),
			Tool: req.Name, Call: id, Message: "the endpoint call could not be logged: " + err.Error()}}
	}
	return reply
}

// reply is the wire form of a settled nested call.
func (e *Endpoint) reply(r tools.Result, id string) scriptwire.Reply {
	out := scriptwire.Reply{Outcome: outcome(r.Code), Text: r.Text, Truncated: r.Truncated, Call: id}
	if r.IsError || r.Code != "" {
		out.Error = &scriptwire.Error{Code: string(r.Code), Tool: r.Name, Call: id, Message: r.Text}
		out.Text = ""
		return out
	}
	if r.Value != nil {
		v, err := json.Marshal(r.Value)
		switch {
		case err != nil:
		case len(v) > e.cfg.MaxNestedValueBytes:
			// A shortened result must be visible (DH-ADR-TOOLS-4): a script asking
			// for the typed value must not silently get the text as a string, so the
			// reply is a limit naming the bound; Text stays for --envelope readers.
			out.Outcome, out.Truncated = scriptwire.Limit, true
			out.Error = &scriptwire.Error{Code: string(tools.CodeLimit), Tool: r.Name, Call: id,
				Message: fmt.Sprintf("value truncated at maxNestedValueBytes: the typed value is %d bytes, over the %d-byte bound",
					len(v), e.cfg.MaxNestedValueBytes)}
		default:
			out.Value = v
		}
	}
	return out
}

// outcome is the class of a pipeline code (areas/tools.md sec. 6.3).
func outcome(c tools.Code) scriptwire.Outcome {
	switch c {
	case "":
		return scriptwire.OK
	case tools.CodeDenied, tools.CodeBlocked, tools.CodeApprovalRejected, tools.CodeApprovalUnavailable:
		return scriptwire.Refused
	case tools.CodeLimit, tools.CodeTimeout:
		return scriptwire.Limit
	case tools.CodeAbortedBeforeStart, tools.CodeAborted, tools.CodeOutcomeUnknown, tools.CodeNotStarted, tools.CodeApprovalCancelled:
		return scriptwire.Cancelled
	case tools.CodeInvalidArguments, tools.CodeArgumentsTooLarge, tools.CodeUnknownTool, tools.CodeBadRequest:
		return scriptwire.BadRequest
	case tools.CodeActivationFailed, tools.CodeEndpointUnavailable:
		return scriptwire.Unavailable
	case tools.CodeTokenRejected:
		return scriptwire.TokenRejected
	}
	return scriptwire.ToolFailed
}
