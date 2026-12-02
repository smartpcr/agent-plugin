package acpserver

import (
	"context"
	"fmt"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpwire"
)

// CodeTurnFailed is the data.code of a prompt whose turn ended in error with no
// failure of its own recorded.
const CodeTurnFailed herr.Reason = "acp/turn-failed"

// forwardPage bounds one read of the log by a forwarder.
const forwardPage = 256

// forwarder is the update forwarder of one prompt (DH-D-SDK-9, the log-tailing
// reader of DH-ADR-SDK-7): a session.Committed of its session only wakes it, and
// it reads the log from its cursor in pages, so session/update is a pure
// function of committed events, in seq order, and a slow client leaves the
// backlog in storage. It also reads the turn's stop reason from turn/end.
type forwarder struct {
	rs     session.ReadSession
	cursor session.Offset
	emit   func(acpwire.Update) error
	window func(vocab.RouteID) int64
	wake   chan struct{}

	route vocab.RouteID
	stop  acpwire.StopReason
	ended bool
}

func newForwarder(rs session.ReadSession, emit func(acpwire.Update) error, window func(vocab.RouteID) int64) *forwarder {
	return &forwarder{rs: rs, cursor: rs.Len(), emit: emit, window: window, wake: make(chan struct{}, 1), stop: acpwire.EndTurn}
}

func (f *forwarder) poke() {
	select {
	case f.wake <- struct{}{}:
	default:
	}
}

// run pumps on every wake until ctx ends.
func (f *forwarder) run(ctx context.Context) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-f.wake:
		}
		if err := f.pump(ctx); err != nil && ctx.Err() == nil {
			return err
		}
	}
}

// pump forwards every event committed past the cursor.
func (f *forwarder) pump(ctx context.Context) error {
	for {
		evs, err := f.rs.Read(ctx, f.cursor, forwardPage)
		if err != nil {
			return err
		}
		for _, e := range evs {
			if err := f.forward(e); err != nil {
				return err
			}
			f.cursor++
		}
		if len(evs) < forwardPage {
			return nil
		}
	}
}

// forward emits the updates of one event and notes its turn/end.
func (f *forwarder) forward(e event.Event) error {
	switch e.Type() {
	case event.RequestHeader.Name():
		p, err := event.RequestHeader.As(e)
		if err != nil {
			return err
		}
		f.route = p.Route
	case event.AssistantMessage.Name():
		p, err := event.AssistantMessage.As(e)
		if err != nil {
			return err
		}
		for _, b := range p.Message.Blocks() {
			switch {
			case b.Kind == vocab.KindText && b.Text != nil && b.Text.Text != "":
				err = f.emit(acpwire.Update{Kind: acpwire.UpdateText, Text: b.Text.Text})
			case b.Kind == vocab.KindReasoning && b.Reasoning != nil && b.Reasoning.Text != "":
				err = f.emit(acpwire.Update{Kind: acpwire.UpdateThought, Text: b.Reasoning.Text})
			}
			if err != nil {
				return err
			}
		}
		if u := p.Usage; u != nil {
			up := acpwire.Update{Kind: acpwire.UpdateUsage, Used: int64(u.Input + u.CacheRead + u.CacheWrite + u.Output)}
			if f.window != nil && f.route != "" {
				up.Size = f.window(f.route)
			}
			return f.emit(up)
		}
	case event.ToolCall.Name():
		p, err := event.ToolCall.As(e)
		if err != nil {
			return err
		}
		return f.emit(acpwire.Update{Kind: acpwire.UpdateToolCall, ToolCallID: p.CallID, ToolName: p.Name, Text: p.Arguments})
	case event.ToolResult.Name():
		p, err := event.ToolResult.As(e)
		if err != nil {
			return err
		}
		up := acpwire.Update{Kind: acpwire.UpdateToolResult, ToolCallID: p.CallID, Failed: p.IsError}
		for _, b := range p.Message.Blocks() {
			if b.ToolResult == nil {
				continue
			}
			for _, part := range b.ToolResult.Parts {
				if part.Text != nil {
					up.Text += part.Text.Text
				}
			}
		}
		return f.emit(up)
	case event.TurnEndType.Name():
		p, err := event.TurnEndType.As(e)
		if err != nil {
			return err
		}
		stop, err := stopReason(p.Reason)
		if err != nil {
			return err
		}
		f.stop, f.ended = stop, true
	}
	return nil
}

// stopReason maps a turn/end reason onto ACP's stop reasons; a turn that failed
// or was blocked is an error, not a stop, and so is a kind this table does not
// know.
func stopReason(r event.Reason) (acpwire.StopReason, error) {
	switch r.Kind {
	case event.ReasonCompleted, event.ReasonStop:
		return acpwire.EndTurn, nil
	case event.ReasonMaxTokens:
		return acpwire.MaxTokens, nil
	case event.ReasonBudget:
		return acpwire.MaxTurnRequests, nil
	case event.ReasonRefusal:
		return acpwire.Refusal, nil
	case event.ReasonAborted:
		// Only a user cancel (session/cancel) is ACP's cancelled; an abort by a
		// parent, an extension, disposal or a budget is a normal end.
		if r.Cause == string(agent.CauseUser) {
			return acpwire.Cancelled, nil
		}
		return acpwire.EndTurn, nil
	case event.ReasonBlocked, event.ReasonInterrupted:
		return acpwire.EndTurn, nil
	case event.ReasonError:
		// A JSON-RPC error with data.code: the failure's own code, or ours when the
		// turn recorded none (sdk-acp-typert.md §6.2 stop reasons).
		if r.Failure != nil && herr.Reason(r.Failure.Code).Valid() {
			return "", herr.New(herr.Reason(r.Failure.Code), "acpserver: the turn failed: "+r.Failure.Message)
		}
		return "", herr.New(CodeTurnFailed, "acpserver: the turn failed")
	}
	return "", fmt.Errorf("acpserver: the turn ended with the unknown reason %q", r.Kind)
}
