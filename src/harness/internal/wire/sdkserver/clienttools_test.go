package sdkserver_test

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	fakemodel "github.com/smartpcr/agent-plugin/src/harness/internal/testkit/model"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/sdkserver"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc/jsonrpctest"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

var lookupTool = protocol.ToolDeclaration{
	Name: "lookup", Description: "Looks a record up by its id.",
	InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`),
}

// newToolRig is newAnsRig with client tools switched on or off, the rig's tool
// service mounted, and an approval service over the rig's interaction registry,
// so a tools.Ask decision reaches the client as approval/request.
func newToolRig(t *testing.T, on bool, turns ...fakemodel.Turn) *ansRig {
	t.Helper()
	r := newRig(t, turns...)
	ar := &ansRig{rig: r, hreg: human.New(), errs: make(chan error, 16)}
	t.Cleanup(ar.hreg.Close)
	r.o.Interactions = ar.hreg
	r.o.OnAnswerError = func(_ human.ID, err error) { ar.errs <- err }
	var tsvc tools.Service
	must(0, must(r.o.Owner.Inject([]string{tools.Key.Name()}, func(c *cordis.Context) (err error) {
		tsvc, err = tools.Key.Get(c)
		return err
	})).Wait())
	must(approval.Key.Provide(r.o.Owner, approval.New(approval.Config{Registry: ar.hreg, Sessions: r.svc})))
	r.o.ClientTools = on
	r.o.Tools = func() tools.Service { return tsvc }
	ar.srv = r.server()
	return ar
}

func toolInit(decls ...protocol.ToolDeclaration) protocol.InitializeParams {
	return protocol.InitializeParams{
		ProtocolVersions: []int{protocol.Version}, ClientInfo: protocol.Implementation{Name: "test", Version: "0"},
		Capabilities: protocol.ClientCapabilities{Approvals: true, Questions: true, Tools: decls},
	}
}

// toolConnect is a connection served over pipes whose initialize declared decls.
func toolConnect(t *testing.T, srv *sdkserver.Server, decls ...protocol.ToolDeclaration) (*client, protocol.InitializeResult) {
	t.Helper()
	c := must(srv.Connect())
	t.Cleanup(func() { _ = c.Close(context.Background()) })
	cl := &client{t: t, peer: servePeerWith(t, c, jsonrpc.Options{}, nil)}
	var init protocol.InitializeResult
	cl.call("initialize", toolInit(decls...), &init)
	return cl, init
}

func (c *client) prompt(id, s string) {
	c.t.Helper()
	if r := c.roundTrip("session/prompt", protocol.SessionPromptParams{SessionID: id, Content: text(s)}); r.Error != nil {
		c.t.Fatalf("session/prompt: %v", r.Error)
	}
}

// promptFor prompts session id and returns the first host request, which must
// be for method. The prompt's response and that request race, so it reads both
// in whichever order they come.
func (c *client) promptFor(id, s, method string) *jsonrpc.Request {
	c.t.Helper()
	pid := c.id()
	c.peer.Request(pid, "session/prompt", protocol.SessionPromptParams{SessionID: id, Content: text(s)})
	var req *jsonrpc.Request
	for answered := false; !answered || req == nil; {
		switch f := c.peer.Expect().(type) {
		case *jsonrpc.Notification:
		case *jsonrpc.Response:
			if f.ID != pid || f.Error != nil {
				c.t.Fatalf("session/prompt: got %+v", f)
			}
			answered = true
		case *jsonrpc.Request:
			if req != nil || f.Method != method {
				c.t.Fatalf("got a request for %s, want one for %s", f.Method, method)
			}
			req = f
		default:
			c.t.Fatalf("session/prompt: unexpected frame %T", f)
		}
	}
	return req
}

func waitRequests(t *testing.T, tr *fakemodel.Transport, n int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := tr.WaitRequests(ctx, n); err != nil {
		t.Fatalf("the model was asked %d time(s), want %d: %v", len(tr.Requests()), n, err)
	}
}

// toolResult is the payload of the first tool/result session id recorded.
func toolResult(t *testing.T, ar *ansRig, id string) string {
	t.Helper()
	a, ok := ar.reg.Get(session.ID(id))
	if !ok {
		t.Fatalf("session %s is not live", id)
	}
	for _, ev := range must(a.Session().Read(context.Background(), 0, 0)) {
		if ev.Type() == "tool/result" {
			return ev.Raw()
		}
	}
	t.Fatalf("session %s recorded no tool/result", id)
	return ""
}

func callLookup(id string) fakemodel.Turn {
	return fakemodel.Calls(fakemodel.Tool("call_1", "lookup", `{"id":"`+id+`"}`))
}

// DH-T-SDK-23: a declared tool is offered only to the sessions of the connection
// that declared it, and a call is put to approval before tool/call is sent; the
// client's reply is the result the model reads.
//
//dsh:test DH-T-SDK-23
func TestClientToolGoesThroughThePipeline(t *testing.T) {
	ar := newToolRig(t, true, callLookup("1"), fakemodel.Reply("no such tool"), callLookup("42"), fakemodel.Reply("found it"))
	_, other := ansConnect(t, ar.srv, bothCaps, "")
	cl, init := toolConnect(t, ar.srv, lookupTool)
	if !init.Capabilities.ClientTools {
		t.Fatalf("initialize = %+v, want clientTools", init.Capabilities)
	}

	// A session of another connection does not have the tool: its call is
	// unknown and no request reaches either client.
	elsewhere := other.ansCreate(protocol.SessionCreateParams{})
	other.prompt(elsewhere, "hi")
	waitRequests(t, ar.tr, 2)
	if res := toolResult(t, ar, elsewhere); !strings.Contains(res, "is not a registered tool") {
		t.Fatalf("another connection's call of lookup = %s, want it unregistered", res)
	}

	id := cl.ansCreate(protocol.SessionCreateParams{})
	// The first host request must be approval: no tool/call precedes it.
	r := cl.promptFor(id, "find record 42", sdkserver.ApprovalRequestMethod)
	if p := params[protocol.ApprovalRequest](t, r); p.ToolName != "lookup" || p.CallID != "call_1" || !strings.Contains(p.Reason, "client program") {
		t.Fatalf("approval/request = %+v, want lookup call_1 from the client", p)
	}
	cl.peer.Reply(r.ID, protocol.ApprovalResult{Outcome: "allowed-once"})

	call := cl.hostRequest(sdkserver.ToolCallMethod)
	p := params[protocol.ToolCallParams](t, call)
	if p.Name != "lookup" || p.CallID != "call_1" || p.SessionID != id || p.RootSessionID != id || string(p.Arguments) != `{"id":"42"}` {
		t.Fatalf("tool/call = %+v", p)
	}
	cl.peer.Reply(call.ID, protocol.ToolCallResult{Content: []protocol.ContentBlock{{Type: "text", Text: "record 42: Ada"}}})
	waitRequests(t, ar.tr, 4)
	if res := toolResult(t, ar, id); !strings.Contains(res, "record 42: Ada") {
		t.Fatalf("tool/result = %s, want the client's text", res)
	}
}

// DH-T-SDK-23: a client that goes away mid-call is the production lifecycle:
// Serve sees the transport end and closes the connection, which disposes the
// session. The call settles tools/outcome-unknown before the turn ends, the
// model is not asked again in that life, and the session, resumed, goes on from
// that result: the model's next request carries it.
//
//dsh:test DH-T-SDK-23
func TestClientToolDisconnectSettlesOutcomeUnknown(t *testing.T) {
	ar := newToolRig(t, true, callLookup("7"), fakemodel.Reply("it may have run"))
	cl, _ := toolConnect(t, ar.srv, lookupTool)
	id := cl.ansCreate(protocol.SessionCreateParams{})
	cl.peer.Reply(cl.promptFor(id, "find record 7", sdkserver.ApprovalRequestMethod).ID, protocol.ApprovalResult{Outcome: "allowed-once"})
	cl.hostRequest(sdkserver.ToolCallMethod)

	p := cl.peer.(*pipePeer)
	_ = p.w.(io.Closer).Close()
	select {
	case <-p.served:
	case <-time.After(jsonrpctest.Timeout):
		t.Fatal("Serve did not return after the client went away")
	}
	if p.serveErr != nil {
		t.Fatalf("Serve = %v, want a clean end", p.serveErr)
	}
	if n := len(ar.tr.Requests()); n != 1 {
		t.Fatalf("the model was asked %d time(s) before the session was resumed, want 1", n)
	}

	again, _ := toolConnect(t, ar.srv)
	var resumed protocol.SessionResumeResult
	again.call("session/resume", protocol.SessionResumeParams{SessionID: id}, &resumed)
	res := toolResult(t, ar, id)
	if !strings.Contains(res, string(tools.CodeOutcomeUnknown)) || !strings.Contains(res, "connection to the client was lost") {
		t.Fatalf("tool/result = %s, want %s for the lost connection", res, tools.CodeOutcomeUnknown)
	}
	if got := typesAfter(t, ar, id, "tool/result"); !slices.Equal(got, []string{"step/end", "turn/end"}) {
		t.Fatalf("after the tool/result the log has %v, want the step's and the turn's end", got)
	}
	if end := lastTurnEnd(t, ar, id); end.Kind != event.ReasonAborted || end.Cause != string(agent.CauseDisposed) {
		t.Fatalf("the turn ended %+v, want aborted by the teardown (cause %s)", end, agent.CauseDisposed)
	}

	again.prompt(id, "go on")
	waitRequests(t, ar.tr, 2)
	if use, res := lookupExchange(ar.sent.at(t, 0)); use != nil || res != nil {
		t.Fatalf("the first request already carries the call: %+v %+v", use, res)
	}
	use, res2 := lookupExchange(ar.sent.at(t, 1))
	if use == nil || use.ID != "call_1" || string(use.Args) != `{"id":"7"}` {
		t.Fatalf("the resumed request's tool use = %+v, want lookup call_1 {\"id\":\"7\"}", use)
	}
	if res2 == nil || !res2.IsError || !strings.Contains(partsText(res2.Parts), string(tools.CodeOutcomeUnknown)) {
		t.Fatalf("the resumed request's result of call_1 = %+v, want an error carrying %s", res2, tools.CodeOutcomeUnknown)
	}
}

// DH-T-SDK-23: a turn cancelled while its tool/call is pending, on a connection
// that stays up, withdraws the call with $/cancel and settles it
// tools/outcome-unknown at once, without waiting for a teardown that is not
// coming: session/cancel answers, the turn ends, and the connection serves the
// next prompt, whose model request carries that result.
//
//dsh:test DH-T-SDK-23
func TestClientToolTurnCancelSettlesOutcomeUnknown(t *testing.T) {
	ar := newToolRig(t, true, callLookup("5"), fakemodel.Reply("it may have run"))
	cl, _ := toolConnect(t, ar.srv, lookupTool)
	id := cl.ansCreate(protocol.SessionCreateParams{})
	cl.peer.Reply(cl.promptFor(id, "find record 5", sdkserver.ApprovalRequestMethod).ID, protocol.ApprovalResult{Outcome: "allowed-once"})
	call := cl.hostRequest(sdkserver.ToolCallMethod)

	cid := cl.id()
	cl.peer.Request(cid, "session/cancel", protocol.SessionCancelParams{SessionID: id, Scope: "turn", Inbox: "keep"})
	var withdrawn, replied bool
	for !withdrawn || !replied {
		switch f := cl.peer.Expect().(type) {
		case *jsonrpc.Notification:
			if f.Method == jsonrpc.CancelMethod {
				var c struct {
					ID json.RawMessage `json:"id"`
				}
				_ = json.Unmarshal(f.Params, &c)
				withdrawn = withdrawn || string(c.ID) == call.ID.String()
			}
		case *jsonrpc.Response:
			if f.ID != cid || f.Error != nil {
				t.Fatalf("session/cancel = %+v", f)
			}
			replied = true
		default:
			t.Fatalf("unexpected frame %T during the cancel", f)
		}
	}

	res := toolResult(t, ar, id)
	if !strings.Contains(res, string(tools.CodeOutcomeUnknown)) || !strings.Contains(res, "withdrawn") {
		t.Fatalf("tool/result = %s, want %s for the withdrawn call", res, tools.CodeOutcomeUnknown)
	}
	if got := typesAfter(t, ar, id, "tool/result"); !slices.Contains(got, "turn/end") {
		t.Fatalf("after the tool/result the log has %v, want the turn's end", got)
	}
	if end := lastTurnEnd(t, ar, id); end.Kind != event.ReasonAborted || end.Cause != string(agent.CauseUser) {
		t.Fatalf("the turn ended %+v, want aborted by the user (cause %s)", end, agent.CauseUser)
	}
	if n := len(ar.tr.Requests()); n != 1 {
		t.Fatalf("the model was asked %d time(s) in the cancelled turn, want 1", n)
	}

	cl.prompt(id, "go on")
	waitRequests(t, ar.tr, 2)
	use, res2 := lookupExchange(ar.sent.at(t, 1))
	if use == nil || use.ID != "call_1" || res2 == nil || !res2.IsError || !strings.Contains(partsText(res2.Parts), string(tools.CodeOutcomeUnknown)) {
		t.Fatalf("the next request's call_1 = %+v -> %+v, want an error carrying %s", use, res2, tools.CodeOutcomeUnknown)
	}
	select {
	case <-cl.peer.(*pipePeer).served:
		t.Fatal("the connection ended after a turn cancel withdrew a tool/call")
	default:
	}
}

// lookupExchange is the lookup tool use in msgs and the tool result answering
// it, in a later message; nil where there is none.
func lookupExchange(msgs []vocab.Message) (*vocab.ToolUse, *vocab.ToolResult) {
	var use *vocab.ToolUse
	for _, m := range msgs {
		for _, b := range m.Blocks() {
			switch {
			case b.Kind == vocab.KindToolUse && b.ToolUse.Name == "lookup":
				use = b.ToolUse
			case b.Kind == vocab.KindToolResult && use != nil && b.ToolResult.CallID == use.ID:
				return use, b.ToolResult
			}
		}
	}
	return use, nil
}

// partsText is the text of a tool result's parts.
func partsText(parts []vocab.Part) string {
	var sb strings.Builder
	for _, p := range parts {
		if p.Text != nil {
			sb.WriteString(p.Text.Text)
		}
	}
	return sb.String()
}

// DH-T-SDK-23: a result that does not decode, on a connection that stays up, is
// a failed call settled at once: the turn goes on to the model without waiting
// for a teardown or the tool's deadline, and the connection keeps serving.
//
//dsh:test DH-T-SDK-23
func TestClientToolMalformedResultFailsPromptly(t *testing.T) {
	ar := newToolRig(t, true, callLookup("9"), fakemodel.Reply("the tool failed"))
	cl, _ := toolConnect(t, ar.srv, lookupTool)
	id := cl.ansCreate(protocol.SessionCreateParams{})
	cl.peer.Reply(cl.promptFor(id, "find record 9", sdkserver.ApprovalRequestMethod).ID, protocol.ApprovalResult{Outcome: "allowed-once"})
	call := cl.hostRequest(sdkserver.ToolCallMethod)
	cl.peer.Reply(call.ID, json.RawMessage(`{"content":"invalid"}`))

	waitRequests(t, ar.tr, 2)
	res := toolResult(t, ar, id)
	if !strings.Contains(res, string(tools.CodeFailed)) || !strings.Contains(res, "could not be read") {
		t.Fatalf("tool/result = %s, want %s for the malformed result", res, tools.CodeFailed)
	}
	select {
	case <-cl.peer.(*pipePeer).served:
		t.Fatal("the connection ended after a malformed tool result")
	default:
	}
}

// DH-T-SDK-23: a client that reports failure, either as a result with isError
// (how the Python SDK reports a tool's exception) or as a JSON-RPC error reply
// (jsonrpc/busy past its handler bound), settles the call tools/failed with the
// client's text: the model reads an error, not a successful result, the turn
// goes on, and the connection keeps serving.
//
//dsh:test DH-T-SDK-23
func TestClientToolReportedFailureIsToolsFailed(t *testing.T) {
	for name, tc := range map[string]struct {
		reply func(cl *client, id jsonrpc.ID)
		want  string
	}{
		"isError": {
			reply: func(cl *client, id jsonrpc.ID) {
				cl.peer.Reply(id, protocol.ToolCallResult{IsError: true, Content: []protocol.ContentBlock{{Type: "text", Text: "ValueError: x"}}})
			},
			want: "ValueError: x",
		},
		"error reply": {
			reply: func(cl *client, id jsonrpc.ID) {
				cl.peer.ReplyError(id, &jsonrpc.Error{Code: jsonrpc.CodeApplication, Reason: jsonrpc.ReasonBusy, Message: "64 requests are already in flight"})
			},
			want: "the client replied jsonrpc/busy: 64 requests are already in flight",
		},
	} {
		t.Run(name, func(t *testing.T) {
			ar := newToolRig(t, true, callLookup("3"), fakemodel.Reply("the tool failed"))
			cl, _ := toolConnect(t, ar.srv, lookupTool)
			id := cl.ansCreate(protocol.SessionCreateParams{})
			cl.peer.Reply(cl.promptFor(id, "find record 3", sdkserver.ApprovalRequestMethod).ID, protocol.ApprovalResult{Outcome: "allowed-once"})
			tc.reply(cl, cl.hostRequest(sdkserver.ToolCallMethod).ID)

			waitRequests(t, ar.tr, 2)
			res := toolResult(t, ar, id)
			if !strings.Contains(res, string(tools.CodeFailed)) || !strings.Contains(res, tc.want) {
				t.Fatalf("tool/result = %s, want %s with %q", res, tools.CodeFailed, tc.want)
			}
			use, res2 := lookupExchange(ar.sent.at(t, 1))
			if use == nil || use.ID != "call_1" || res2 == nil || !res2.IsError || !strings.Contains(partsText(res2.Parts), tc.want) {
				t.Fatalf("the model's next request has call_1 = %+v -> %+v, want an error carrying %q", use, res2, tc.want)
			}
			select {
			case <-cl.peer.(*pipePeer).served:
				t.Fatal("the connection ended after the client reported a failed tool call")
			default:
			}
		})
	}
}

// typesAfter is the event types session id recorded after its first event of type.
func typesAfter(t *testing.T, ar *ansRig, id, typ string) []string {
	t.Helper()
	a, ok := ar.reg.Get(session.ID(id))
	if !ok {
		t.Fatalf("session %s is not live", id)
	}
	var out []string
	seen := false
	for _, ev := range must(a.Session().Read(context.Background(), 0, 0)) {
		if seen {
			out = append(out, ev.Type())
		}
		seen = seen || ev.Type() == typ
	}
	return out
}

// lastTurnEnd is the reason of the last turn/end session id recorded.
func lastTurnEnd(t *testing.T, ar *ansRig, id string) event.Reason {
	t.Helper()
	a, ok := ar.reg.Get(session.ID(id))
	if !ok {
		t.Fatalf("session %s is not live", id)
	}
	var reason event.Reason
	found := false
	for _, ev := range must(a.Session().Read(context.Background(), 0, 0)) {
		if ev.Type() == event.TurnEndType.Name() {
			reason, found = must(event.TurnEndType.Decode(ev.Record())).Reason, true
		}
	}
	if !found {
		t.Fatalf("session %s recorded no turn/end", id)
	}
	return reason
}

// DH-T-SDK-23: a declaration outside the model-facing subset, or a name declared
// twice, fails initialize naming the tool; with the switch off initialize
// answers clientTools false and nothing is offered.
func TestClientToolDeclarationsAtInitialize(t *testing.T) {
	ar := newToolRig(t, true)
	bad := lookupTool
	bad.InputSchema = json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"additionalProperties":{"type":"string"}}`)
	for name, decls := range map[string][]protocol.ToolDeclaration{
		"schema":    {bad},
		"duplicate": {lookupTool, lookupTool},
	} {
		c := must(ar.srv.Connect())
		t.Cleanup(func() { _ = c.Close(context.Background()) })
		cl := &client{t: t, peer: servePeerWith(t, c, jsonrpc.Options{}, nil)}
		r := cl.respond("initialize", toolInit(decls...))
		if r.Error == nil || r.Error.Reason != jsonrpc.ReasonInvalidParams || !strings.Contains(r.Error.Message, "capabilities.tools[") {
			t.Fatalf("%s: initialize = %+v, want invalid-params naming the declaration", name, r)
		}
	}

	off := newToolRig(t, false, callLookup("1"), fakemodel.Reply("no such tool"))
	cl, init := toolConnect(t, off.srv, lookupTool)
	if init.Capabilities.ClientTools {
		t.Fatal("clientTools offered with the switch off")
	}
	id := cl.ansCreate(protocol.SessionCreateParams{})
	cl.prompt(id, "hi")
	waitRequests(t, off.tr, 2)
	if res := toolResult(t, off, id); !strings.Contains(res, "is not a registered tool") {
		t.Fatalf("a call of lookup with the switch off = %s, want it unregistered", res)
	}
}
