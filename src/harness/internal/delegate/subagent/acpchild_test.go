package subagent_test

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent/acp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/approval"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/claudestandin/standin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/codexstandin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/dshbin"
	"github.com/smartpcr/agent-plugin/src/harness/internal/testkit/stubacp"
	"github.com/smartpcr/agent-plugin/src/harness/internal/wire/acpwire"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox/sandboxtest"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/subprocess/subprocesstest"
)

// TestMain serves the stub ACP agent, the Codex stand-in or the Claude Code
// stand-in when re-executed as one; otherwise it runs the tests through
// dshbin, which builds the real dsh some of them start.
func TestMain(m *testing.M) {
	if _, ok := os.LookupEnv(stubacp.Env); ok {
		stubacp.Main(m)
	}
	if _, ok := os.LookupEnv(codexstandin.Env); ok {
		codexstandin.Main(m)
	}
	if standin.Selected() {
		os.Exit(standin.Main())
	}
	dshbin.Main(m)
}

// approver settles every approval it is shown with outcome.
type approver struct {
	reg     human.Registry
	outcome human.Outcome
	seen    chan human.Item
}

func (a *approver) Deliver(_ context.Context, it human.Item) error {
	a.seen <- it
	go func() {
		_ = a.reg.Answer(bg, human.Actor{Channel: "ui", Name: "op"}, it.ID, human.Answer{Outcome: a.outcome})
	}()
	return nil
}

func (a *approver) Withdraw(human.ID, human.Reason) {}

// stubRunner is the acp provider over a stubacp child serving s.
func stubRunner(t *testing.T, s stubacp.Script, perm acp.Permission) *acp.Runner {
	t.Helper()
	raw := must(json.Marshal(s))
	return must(acp.New(acp.Options{
		Config: acp.Config{Command: must(os.Executable()), Env: []string{stubacp.Env + "=" + string(raw)}, Permission: perm},
		Prepare: func(context.Context, subagent.RunRequest, []string) (sandbox.Launch, error) {
			return subprocesstest.Launch, nil
		},
	}))
}

// DH-D-SUBAGENT-4 for an external child, scenario "Child sandbox capped by
// parent": the child's process is planned at most at its creator's mode. A
// read-only creator's child that asks for workspace-write, or for nothing, is
// launched read-only; a narrower mode than the creator's is kept.
func TestExternalChildLaunchIsCappedAtItsCreatorsMode(t *testing.T) {
	raw := must(json.Marshal(stubacp.Script{Replies: []string{"done"}}))
	for _, tc := range []struct {
		name              string
		creator, asks, at sandbox.Mode
	}{
		{"wider is clamped", sandbox.ReadOnly, sandbox.WorkspaceWrite, sandbox.ReadOnly},
		{"none is the creator's", sandbox.ReadOnly, "", sandbox.ReadOnly},
		{"narrower is kept", sandbox.WorkspaceWrite, sandbox.ReadOnly, sandbox.ReadOnly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.with(subagent.Config{}, subagent.WithSandbox(&sandboxtest.Resolver{Default: tc.creator}))
			lead := e.rootAgent("lead")
			_, c := e.component("C")
			planned := make(chan sandbox.Mode, 2)
			r := must(acp.New(acp.Options{
				Config: acp.Config{Command: must(os.Executable()), Env: []string{stubacp.Env + "=" + string(raw)}},
				Prepare: func(_ context.Context, q subagent.RunRequest, _ []string) (sandbox.Launch, error) {
					planned <- q.Sandbox
					return subprocesstest.Launch, nil
				},
			}))
			s := e.childOf("x", lead)
			s.Model, s.Runner, s.Sandbox = nil, r, tc.asks
			if res := settledSoon(t, must(e.rt.Start(c, s))); res.Stop != subagent.StopCompleted {
				t.Fatalf("result %+v", res)
			}
			if len(planned) != 1 {
				t.Fatalf("the launch was planned %d times, want 1", len(planned))
			}
			if m := <-planned; m != tc.at {
				t.Fatalf("the launch was planned at %q, want %q", m, tc.at)
			}
		})
	}
}

// DH-D-SUBAGENT-7, the acp provider: under permission ask the ACP child's
// session/request_permission reaches the answerer of its tree root exactly
// once, as an approval of the child's session, and the answer reaches the
// child. Under reject (the default) nobody is asked and the child is refused.
func TestACPChildPermissionIsAskedOfTheRoot(t *testing.T) {
	script := stubacp.Script{Replies: []string{"done"}, Approval: &acpwire.Permission{ToolCallID: "call-1", Title: "write a file",
		Options: []acpwire.PermissionOption{{ID: "yes", Name: "Allow", Kind: acpwire.AllowOnce}, {ID: "no", Name: "Reject", Kind: acpwire.RejectOnce}}}}
	// An agent that offers only allow_always gets no one-time allow widened.
	always := *script.Approval
	always.Options = []acpwire.PermissionOption{{ID: "ever", Name: "Always", Kind: acpwire.AllowAlways}, {ID: "no", Name: "Reject", Kind: acpwire.RejectOnce}}
	for _, tc := range []struct {
		name    string
		perm    acp.Permission
		outcome human.Outcome
		asked   int
		want    string
		only    bool
	}{
		{"ask-allowed", acp.PermissionAsk, human.OutcomeAllowedOnce, 1, "done", false},
		{"ask-denied", acp.PermissionAsk, human.OutcomeDenied, 1, stubacp.Rejected, false},
		{"reject", "", human.OutcomeAllowedOnce, 0, stubacp.Rejected, false},
		{"once-not-widened", acp.PermissionAsk, human.OutcomeAllowedOnce, 1, stubacp.Rejected, true},
		{"session-takes-always", acp.PermissionAsk, human.OutcomeAllowedSession, 1, "done", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script := script
			if tc.only {
				script.Approval = &always
			}
			e := newEnv(t)
			hr := human.New()
			e.with(subagent.Config{}, subagent.WithInteractions(hr))
			lead := e.rootAgent("lead")
			ans := &approver{reg: hr, outcome: tc.outcome, seen: make(chan human.Item, 4)}
			must(hr.RegisterAnswerer(e.root, "ui", ans))
			must(hr.Bind(e.root, lead, human.Binding{Channel: "ui"}))
			_, c := e.component("C")
			r := stubRunner(t, script, tc.perm)
			if got := r.Capabilities().CanAsk; got != (tc.perm == acp.PermissionAsk) {
				t.Fatalf("CanAsk = %v", got)
			}
			s := e.childOf("x", lead)
			s.Model, s.Runner = nil, r
			res := settledSoon(t, must(e.rt.Start(c, s)))
			if res.Stop != subagent.StopCompleted || res.Output != tc.want {
				t.Fatalf("result %+v, want %q", res, tc.want)
			}
			if len(ans.seen) != tc.asked {
				t.Fatalf("the root was asked %d times, want %d", len(ans.seen), tc.asked)
			}
			if tc.asked == 1 {
				it := <-ans.seen
				p, _ := it.Payload.(approval.Prompt)
				if it.Kind != human.KindApproval || it.Session != "x" || it.To.Agent.Session != "x" || it.Call != "call-1" || p.Display != "write a file" {
					t.Fatalf("asked %+v", it)
				}
			}
			if run := e.ledgerOf("lead").Runs[0]; run.Provider != "acp" || !run.Settled {
				t.Fatalf("ledger run %+v", run)
			}
		})
	}
}
