package tools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/boot/catalog"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/workflow"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	htools "github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// The member tool's names.
const (
	AgentName     = "workflow.agent"
	AgentToolName = "workflow_agent"
)

// AgentIn is workflow_agent's arguments.
type AgentIn struct {
	Prompt string `json:"prompt" dsh:"required" jsonschema:"the member's task"`
	Label  string `json:"label,omitempty" jsonschema:"a short name for the member in the run's record"`
	Phase  string `json:"phase,omitempty" jsonschema:"the meta phase the member belongs to"`
	// Schema is the JSON Schema the member's answer must satisfy.
	Schema json.RawMessage `json:"schema,omitempty" jsonschema:"a JSON Schema the member's final answer must satisfy; the answer is then returned as structured"`
}

// AgentOut is a settled member's answer.
type AgentOut struct {
	Text       string          `json:"text,omitempty"`
	Structured json.RawMessage `json:"structured,omitempty"`
	Child      string          `json:"child"`
	Seq        int             `json:"seq"`
}

// Member is the member tool over a workflow service and the subagent runtime;
// its children are owned by owner, the component's scope.
type Member struct {
	svc   workflow.Service
	rt    subagent.Runtime
	owner *cordis.Context
}

// NewMember is workflow_agent's body.
func NewMember(svc workflow.Service, rt subagent.Runtime, owner *cordis.Context) *Member {
	return &Member{svc: svc, rt: rt, owner: owner}
}

// Declaration is workflow_agent: callable only from a script, parallel-safe,
// with no deadline of its own: the run's budget ends it through Stopping.
func (m *Member) Declaration() *htools.Declaration {
	return htools.Define(htools.Spec[AgentIn, AgentOut]{
		Name: AgentToolName,
		Description: "Start one subagent as a member of the workflow run this script belongs to and wait for its answer." +
			" Only a workflow script can call it.",
		Run:             m.Run,
		Overlap:         func(AgentIn) htools.Overlap { return htools.Free },
		Timeout:         htools.NoDeadline,
		BoundsOwnOutput: true,
		Reach:           htools.ReachScript,
		Effects:         []htools.Effect{htools.EffectSession},
	})
}

// Run admits a member into the run hosting the call, starts its child as the
// run owner's, under the hosting call, and returns its settled answer. The
// child is disposed and the member ended on every path.
func (m *Member) Run(ctx context.Context, in AgentIn, run htools.Run) (AgentOut, error) {
	if run.Parent == "" {
		return AgentOut{}, fail(workflow.CodeNoRun, "workflow_agent runs only inside a workflow script")
	}
	if strings.TrimSpace(in.Prompt) == "" {
		return AgentOut{}, fail(workflow.CodeChildStartFailed, "a prompt is required")
	}
	slot, err := m.svc.Admit(ctx, run.Agent, run.Parent, workflow.MemberSpec{Call: run.CallID, Label: in.Label, Phase: in.Phase})
	if err != nil {
		return AgentOut{}, asFail(err)
	}
	outcome := workflow.MemberCancelled
	ended := false
	defer func() {
		if !ended {
			_ = slot.Ended(outcome)
		}
	}()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-slot.Stopping():
			cancel()
		case <-ctx.Done():
		}
	}()
	// Membership is durable before the child exists: its id is minted here and
	// member-start flushed before Start sends the prompt.
	out := AgentOut{Child: mintChild(), Seq: slot.Seq()}
	if err := slot.Started(ctx, out.Child); err != nil {
		return AgentOut{}, asFail(err)
	}
	act, err := m.rt.Start(m.owner, subagent.Spec{Session: session.ID(out.Child), Creator: slot.Owner(), Prompt: in.Prompt,
		ToolCall: slot.Hosting(), OutputSchema: in.Schema})
	if err != nil {
		outcome = workflow.MemberFailed
		return AgentOut{}, fail(workflow.CodeChildStartFailed, err.Error())
	}
	res, err := act.Result(ctx)
	if err != nil {
		if derr := act.Dispose(context.WithoutCancel(ctx)); derr != nil {
			err = errors.Join(err, derr)
		}
		return AgentOut{}, fail(workflow.CodeCancelled, fmt.Sprintf("member %d (child %s): %v", out.Seq, out.Child, err))
	}
	switch res.Stop {
	case subagent.StopCompleted:
		outcome = workflow.MemberCompleted
	case subagent.StopAborted:
		return AgentOut{}, fail(workflow.CodeCancelled, fmt.Sprintf("member %d (child %s) was stopped: %s", out.Seq, out.Child, res.Diagnostic))
	default:
		outcome = workflow.MemberFailed
		return AgentOut{}, fail(workflow.CodeChildFailed, fmt.Sprintf("member %d (child %s) ended %s: %s", out.Seq, out.Child, res.Stop, res.Diagnostic))
	}
	if len(in.Schema) > 0 && json.Valid([]byte(res.Output)) {
		out.Structured = json.RawMessage(res.Output)
	} else {
		out.Text = res.Output
	}
	ended = true
	if err := slot.Ended(outcome); err != nil {
		// The answer is not reported as settled when its end is not on record.
		return AgentOut{}, asFail(err)
	}
	return out, nil
}

// mintChild is a fresh child session id in the subagent manager's form.
func mintChild() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "sub_" + hex.EncodeToString(b)
}

// asFail is a workflow error as the body error of its code.
func asFail(err error) error {
	if we := (*workflow.Error)(nil); errors.As(err, &we) {
		return fail(we.Code, strings.TrimPrefix(we.Error(), string(we.Code)+": "))
	}
	return err
}

// AgentComponent is workflow.agent: it registers workflow_agent and owns the
// members' children. It needs the opt-in subagent runtime, so a layer that
// turns delegation on mounts it beside workflow.tools.
var AgentComponent = cordis.Define(AgentName, func(ctx *cordis.Context, _ struct{}) error {
	svc, err := workflow.Key.Get(ctx)
	if err != nil {
		return err
	}
	rt, err := subagent.Key.Get(ctx)
	if err != nil {
		return err
	}
	tr, err := htools.Key.Get(ctx)
	if err != nil {
		return err
	}
	_, err = tr.Register(ctx, NewMember(svc, rt, ctx).Declaration())
	return err
}, cordis.WithInject(workflow.Key.Name(), subagent.Key.Name(), htools.Key.Name()))

// AgentItem is the workflow.agent catalogue item.
func AgentItem() catalog.Item {
	return catalog.Item{Name: AgentName, Component: AgentComponent, Config: reflect.TypeFor[struct{}]()}
}
