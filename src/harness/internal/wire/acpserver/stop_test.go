package acpserver

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpwire"
)

// TestStopReasonMapping pins sdk-acp-typert.md §6.2: only a user cancel is
// cancelled; blocked and other aborts end the turn; error and unknown fail.
func TestStopReasonMapping(t *testing.T) {
	ok := []struct {
		name string
		r    event.Reason
		want acpwire.StopReason
	}{
		{"completed", event.Reason{Kind: event.ReasonCompleted}, acpwire.EndTurn},
		{"stop", event.Reason{Kind: event.ReasonStop}, acpwire.EndTurn},
		{"max-tokens", event.Reason{Kind: event.ReasonMaxTokens}, acpwire.MaxTokens},
		{"budget", event.Reason{Kind: event.ReasonBudget}, acpwire.MaxTurnRequests},
		{"refusal", event.Reason{Kind: event.ReasonRefusal}, acpwire.Refusal},
		{"user cancel", event.Reason{Kind: event.ReasonAborted, Cause: string(agent.CauseUser)}, acpwire.Cancelled},
		{"parent abort", event.Reason{Kind: event.ReasonAborted, Cause: string(agent.CauseParent)}, acpwire.EndTurn},
		{"extension abort", event.Reason{Kind: event.ReasonAborted, Cause: string(agent.CauseExtension)}, acpwire.EndTurn},
		{"disposed abort", event.Reason{Kind: event.ReasonAborted, Cause: string(agent.CauseDisposed)}, acpwire.EndTurn},
		{"budget abort", event.Reason{Kind: event.ReasonAborted, Cause: string(agent.CauseBudget)}, acpwire.EndTurn},
		{"blocked", event.Reason{Kind: event.ReasonBlocked, By: "policy", Detail: "no"}, acpwire.EndTurn},
		{"interrupted", event.Reason{Kind: event.ReasonInterrupted}, acpwire.EndTurn},
	}
	for _, c := range ok {
		got, err := stopReason(c.r)
		if err != nil || got != c.want {
			t.Errorf("%s: stopReason = %q, %v; want %q", c.name, got, err, c.want)
		}
	}
	failed := event.Reason{Kind: event.ReasonError, Failure: &vocab.Failure{Code: vocab.CodeAuth, Class: vocab.Permanent, Message: "bad key"}}
	for _, c := range []struct {
		r    event.Reason
		code string
	}{{failed, "llm/auth"}, {event.Reason{Kind: event.ReasonError}, string(CodeTurnFailed)}} {
		if _, err := stopReason(c.r); herr.Kind(err) != herr.Reason(c.code) {
			t.Errorf("%+v: stopReason error %v; want reason %s", c.r, err, c.code)
		}
	}
	for _, kind := range []string{event.ReasonError, "mystery"} {
		if got, err := stopReason(event.Reason{Kind: kind}); err == nil {
			t.Errorf("%s: stopReason = %q, nil; want an error", kind, got)
		}
	}
}
