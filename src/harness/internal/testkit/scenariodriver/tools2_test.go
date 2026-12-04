//go:build testhook && e2e

package scenariodriver

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/smartpcr/agent-plugin/src/sdk/protocol"
)

func tools2Answer(mode, call string) string {
	var p atomic.Pointer[string]
	p.Store(&mode)
	return tools2Answerer(&p)(context.Background(), protocol.ApprovalRequest{CallID: call}).Outcome
}

func TestTools2OuterAnswererRejectsTheNestedWrite(t *testing.T) {
	if got := tools2Answer(Tools2Outer, Tools2CallID+":sub:2"); got != "rejected" {
		t.Fatalf("outer answered the nested call %q, want rejected", got)
	}
}

func TestTools2OuterAnswererAllowsTheShellCall(t *testing.T) {
	if got := tools2Answer(Tools2Outer, Tools2CallID); got != "allowed-once" {
		t.Fatalf("outer answered the shell call %q, want allowed-once", got)
	}
}

func TestTools2NestedAnswererAllowsTheNestedWrite(t *testing.T) {
	if got := tools2Answer(Tools2Nested, Tools2CallID+":sub:2"); got != "allowed-once" {
		t.Fatalf("nested answered the nested call %q, want allowed-once", got)
	}
}

func TestTools2ScriptNeverPrintsTheToken(t *testing.T) {
	for _, l := range strings.Split(tools2ScriptText(), "\n") {
		if strings.Contains(l, "DSH_TOOL_TOKEN") && !strings.Contains(l, tools2TokenName) {
			t.Fatalf("the script uses the token other than to save it: %s", l)
		}
	}
}
