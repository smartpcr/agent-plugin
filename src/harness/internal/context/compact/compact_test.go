package compact_test

import (
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
)

func msg(t *testing.T, role vocab.Role, b vocab.Block) vocab.Message {
	t.Helper()
	m, err := vocab.NewMessage(role, b)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// DH-T-CONTEXT-11 (25.3): the threshold is floor(min(W × 0.8, W − O − B)) and
// the span never splits a tool call from its result.
//
//dsh:test DH-T-CONTEXT-11
func TestThresholdAndBalancedSpan(t *testing.T) {
	c := compact.Default()
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := c.Threshold(8000, 0); got != 6400 {
		t.Errorf("threshold(8000, 0) = %d, want 6400", got)
	}
	if got := c.Threshold(8000, 2000); got != 4400 {
		t.Errorf("threshold(8000, 2000) = %d, want 4400 (W − O − B)", got)
	}
	if got := c.Retain(8000, 0); got != 1280 {
		t.Errorf("retain(8000, 0) = %d, want 1280", got)
	}

	sys := msg(t, vocab.RoleSystem, vocab.TextBlock("sys"))
	user := msg(t, vocab.RoleUser, vocab.TextBlock("u"))
	call := msg(t, vocab.RoleAssistant, vocab.ToolUseBlock("c1", "read", []byte(`{}`)))
	result := msg(t, vocab.RoleTool, vocab.ToolResultBlock("c1", false, vocab.Part{Text: &vocab.Text{Text: "r"}}))
	nodes := []compact.Node{{1, sys, 10}, {2, user, 100}, {3, call, 100}, {4, result, 10}, {5, user, 10}}
	// A retain of 20 would start the tail at the tool result: the cut moves
	// back so the call stays with its result.
	if p := compact.PlanSpan(nodes, 20); p != (compact.Plan{Start: 1, End: 2}) {
		t.Errorf("plan %+v, want [1, 2): no system node, the call kept with its result", p)
	}
	if p := compact.PlanSpan(nodes, 1000); !p.Empty() {
		t.Errorf("plan %+v, want empty when everything fits the tail", p)
	}
}
