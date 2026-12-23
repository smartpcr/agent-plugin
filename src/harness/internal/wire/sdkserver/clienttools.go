package sdkserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/sdk/jsonrpc"
	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

// This file is the host side of client-declared tools (DH-D-SDK-7, DH-ADR-PYSDK-8):
// a client declares tools (name, description, input JSON Schema) in initialize; the
// host checks each against the model-facing subset there, and registers them in the
// scope of every session the connection creates or resumes, so only that
// connection's sessions see them. A tool's body is the host request tool/call: the
// call has passed every pipeline stage (validation, policy, guards, approval)
// before the request is sent. The function runs in the client program, outside the
// sandbox, so every call is put to approval (ClientToolsPolicy), as the MCP and
// plugin bridges do for tools whose effects the host cannot know.
//
// A call whose request was sent and never answered (the transport closed, or the
// turn was cancelled and $/cancel sent) settles tools/outcome-unknown: the client
// may have run it. A lost transport settles it with the connection's teardown,
// which disposes the session's agent; the session resumes from that result. The
// tools leave with the session's agent.
//
// Client tools are off unless Options.ClientTools is set (wire.sdk's clientTools,
// off in every shipped profile); a host with them off answers initialize with
// clientTools false and registers nothing.

// ToolCallMethod is the host request that runs a client-declared tool.
const ToolCallMethod = "tool/call"

// ClientToolsOrigin prefixes the origin of every client-declared tool; the rest
// is the connection's name.
const ClientToolsOrigin = "sdk-client:"

// ClientToolsPolicy is the id of the policy listener that puts each call of a
// client-declared tool to approval.
const ClientToolsPolicy = "sdk.client-tools"

// toolService is the tool service client tools register in, nil when the host
// offers none: the switch is off or no tool service is mounted.
func (s *Server) toolService() tools.Service {
	if !s.o.ClientTools || s.o.Tools == nil {
		return nil
	}
	return s.o.Tools()
}

// declareClientTools derives the declarations of what the client declared, nil
// when it declared none or the host offers no client tools. A declaration that
// cannot be registered (a bad name, a blank description, a schema outside the
// model-facing subset) or a name declared twice is jsonrpc/invalid-params naming
// the tool and every issue, and the connection is not initialized.
func (c *Conn) declareClientTools(ds []protocol.ToolDeclaration) ([]*tools.Declaration, error) {
	if len(ds) == 0 || c.s.toolService() == nil {
		return nil, nil
	}
	out := make([]*tools.Declaration, 0, len(ds))
	seen := map[string]bool{}
	for i, d := range ds {
		if seen[d.Name] {
			return nil, invalidParams(fmt.Sprintf("capabilities.tools[%d]: the tool %q is declared twice", i, d.Name))
		}
		seen[d.Name] = true
		decl := tools.Dynamic(tools.DynamicSpec{
			Name: d.Name, Description: d.Description, Origin: ClientToolsOrigin + c.name,
			Schema: d.InputSchema, Reach: tools.ReachDirect,
			Run: c.callClientTool(d.Name),
		})
		if err := decl.Err(); err != nil {
			return nil, invalidParams(fmt.Sprintf("capabilities.tools[%d]: %v", i, err))
		}
		out = append(out, decl)
	}
	return out, nil
}

// offerTools registers the connection's client tools, and the policy asking for
// each call, in a's scope for as long as a lives; a no-op when it has none.
func (c *Conn) offerTools(a agent.Agent) error {
	c.mu.Lock()
	ds := c.declared
	c.mu.Unlock()
	if len(ds) == 0 {
		return nil
	}
	svc := c.s.toolService()
	if svc == nil {
		return fail(protocol.ReasonShuttingDown, "the host's tool service is gone")
	}
	if _, err := svc.Decide(a.Scope(), ClientToolsPolicy, askClientTools); err != nil {
		return fmt.Errorf("sdkserver: the client tools policy of session %q: %w", a.Ref().Session, err)
	}
	if _, err := svc.RegisterSet(a.Scope(), ds); err != nil {
		return wire(fmt.Errorf("sdkserver: register the client tools of session %q: %w", a.Ref().Session, err))
	}
	return nil
}

// askClientTools puts every call of a client-declared tool to approval; other
// tools are not its concern.
func askClientTools(_ context.Context, call tools.Call) tools.Decision {
	d := call.Tool()
	if d == nil || !strings.HasPrefix(d.Origin(), ClientToolsOrigin) {
		return tools.Allow()
	}
	return tools.Ask(fmt.Sprintf("the client's tool %s runs in the client program, outside the sandbox", call.Name()), "")
}

// callClientTool is the body of the client tool name: tool/call to the client,
// whose reply is the result. An error reply or isError is tools/failed; a call
// that cannot be sent is tools/not-started; one sent and never answered is
// tools/outcome-unknown.
func (c *Conn) callClientTool(name string) func(context.Context, json.RawMessage, tools.Run) (json.RawMessage, error) {
	return func(ctx context.Context, args json.RawMessage, run tools.Run) (json.RawMessage, error) {
		caps, call := c.answering()
		if call == nil || len(caps.Tools) == 0 {
			return nil, &tools.Error{Code: tools.CodeNotStarted, Tool: name, Msg: "the client that declared it is no longer connected"}
		}
		root := run.Agent.Session
		if _, r := c.s.ownerOf(root); r != "" {
			root = r
		}
		if len(args) == 0 {
			args = json.RawMessage(`{}`)
		}
		var res protocol.ToolCallResult
		err := call.Call(ctx, ToolCallMethod, protocol.ToolCallParams{
			CallID: run.CallID, SessionID: string(run.Agent.Session), RootSessionID: string(root), Name: name, Arguments: args,
		}, &res)
		if err != nil {
			return nil, c.clientToolError(ctx, name, err)
		}
		text := renderToolResult(res.Content)
		if res.IsError {
			return nil, &tools.Error{Code: tools.CodeFailed, Tool: name, Msg: text}
		}
		return json.Marshal(text)
	}
}

// clientToolError is the outcome of a tool/call that got no result: an error the
// client replied, or a result that does not decode, is tools/failed; a request
// the turn's end or a lost transport (jsonrpc/closed, jsonrpc/write-stalled) left
// unanswered is tools/outcome-unknown, since the client may have run it.
//
// A lost transport is settled with the connection's teardown, not before it:
// the transport ends before Serve closes the connection, which disposes the
// session's agent and so cancels its turn. Returning at once would let the turn
// race that disposal into a model request; holding the body until the turn is
// cancelled (or Close has finished, for a session Close does not dispose) makes
// the record always the same: this call's tools/outcome-unknown, then the
// turn's end. The session stays resumable and goes on from that record.
func (c *Conn) clientToolError(ctx context.Context, name string, err error) error {
	c.mu.Lock()
	lost := c.closed
	c.mu.Unlock()
	if ctx.Err() != nil && !lost {
		return &tools.Error{Code: tools.CodeOutcomeUnknown, Tool: name, Msg: "the call was withdrawn before the client answered; it may have run"}
	}
	je, ok := errors.AsType[*jsonrpc.Error](err)
	switch {
	case !ok && ctx.Err() == nil:
		// The client answered, the transport is still up, but its result does
		// not decode (jsonrpc.Conn.Call's decoding error): a failed call, settled
		// now rather than held for a teardown that is not coming.
		return &tools.Error{Code: tools.CodeFailed, Tool: name, Msg: "the client's result could not be read: " + err.Error()}
	case !ok:
	case je.Reason == jsonrpc.ReasonClosed, je.Reason == jsonrpc.ReasonWriteStalled:
	case je.Reason == jsonrpc.ReasonTooManyPending:
		return &tools.Error{Code: tools.CodeNotStarted, Tool: name, Msg: "the call was not sent: " + je.Error()}
	default:
		return &tools.Error{Code: tools.CodeFailed, Tool: name, Msg: "the client replied " + je.Error()}
	}
	select {
	case <-ctx.Done():
	case <-c.gone:
	}
	return &tools.Error{Code: tools.CodeOutcomeUnknown, Tool: name, Msg: "the connection to the client was lost before it answered; it may have run: " + err.Error()}
}

// renderToolResult is a client tool's content as the model reads it: text blocks
// as they are, any other block as a line naming its type and size.
func renderToolResult(blocks []protocol.ContentBlock) string {
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		if b.Type == "text" {
			parts = append(parts, b.Text)
			continue
		}
		parts = append(parts, fmt.Sprintf("[%s content, %d base64 bytes, not shown]", b.Type, len(b.Data)))
	}
	return strings.Join(parts, "\n")
}
