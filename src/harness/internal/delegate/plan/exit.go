package plan

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/question"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/question/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// IntentReview is the question intent of a plan review (interaction-credentials.md §6.2).
const IntentReview = "plan-review"

// The review's three settlements, offered as the question's choices; any other
// answer is keep planning with the answer as its feedback.
const (
	ChoiceApprove = "approve"
	ChoiceKeep    = "keep planning"
	ChoiceDismiss = "dismiss"
)

// The exit codes.
const (
	CodeRevisionRequested herr.Reason = "plan/revision-requested"
	CodeNoReviewer        herr.Reason = "plan/no-reviewer"
	CodeReviewInterrupted herr.Reason = "plan/review-interrupted"
	// CodeNotActive is an exit outside plan mode.
	CodeNotActive herr.Reason = "plan/not-active"
	// CodeInherited is an exit by a subagent: its plan reaches the person
	// only through its parent.
	CodeInherited herr.Reason = "plan/inherited"
)

// ByPlan is the step rejection of a dismissed review: the turn ends
// blocked{by: plan}.
const ByPlan = "plan"

// ExitIn is exit_plan_mode's input.
type ExitIn struct {
	// Plan is the Markdown plan; it starts with a heading.
	Plan string `json:"plan"`
}

// ExitOut is exit_plan_mode's result.
type ExitOut struct {
	Approved bool `json:"approved"`
}

// Exit is exit_plan_mode: the model's one way out of plan mode, through a
// review a person settles.
type Exit struct {
	cfg     Config
	c       *Controller
	qs      func() *question.Service
	resolve tool.Resolver

	mu        sync.Mutex
	dismissed map[agent.Ref]bool
}

// NewExit is the tool over c; qs finds the question service at call time and
// resolve the caller's log and inbox.
func NewExit(cfg Config, c *Controller, qs func() *question.Service, resolve tool.Resolver) *Exit {
	return &Exit{cfg: cfg, c: c, qs: qs, resolve: resolve, dismissed: map[agent.Ref]bool{}}
}

// Declaration is the tool's declaration.
func (x *Exit) Declaration() *tools.Declaration {
	return tools.Define(tools.Spec[ExitIn, ExitOut]{
		Name: ExitTool,
		Description: "Submit the plan for review to leave plan mode. The plan is Markdown starting with a heading. " +
			"Approved: plan mode ends. Keep planning: the call fails with the reviewer's feedback. Dismissed: stop.",
		Run:     x.Run,
		When:    x.Offered,
		Effects: []tools.Effect{tools.EffectSession},
	})
}

// Offered is the tool's When: offered once the session's plan mode has been
// active, and never to a subagent whose plan mode is inherited (its plan
// reaches the person through its parent). A state that cannot be read offers
// nothing; the guard still holds the session in plan mode.
func (x *Exit) Offered(t tools.Target) (bool, error) {
	if t.Agent.Session == "" {
		return false, nil
	}
	st, err := x.c.State(context.Background(), t.Agent.Session)
	if err != nil {
		return false, nil
	}
	return st.EverActive && st.By != ByInherited, nil
}

// Run is the tool's body.
func (x *Exit) Run(ctx context.Context, in ExitIn, run tools.Run) (ExitOut, error) {
	if err := x.validate(in.Plan); err != nil {
		return ExitOut{}, err
	}
	st, err := x.c.State(ctx, run.Agent.Session)
	switch {
	case err != nil:
		return ExitOut{}, err
	case !st.Active:
		return ExitOut{}, herr.New(CodeNotActive, "plan mode is not active")
	case st.By == ByInherited:
		return ExitOut{}, herr.New(CodeInherited, "a subagent cannot open a plan review: its plan reaches the person through its parent")
	}
	var qs *question.Service
	if x.qs != nil {
		qs = x.qs()
	}
	if qs == nil || x.resolve == nil {
		return ExitOut{}, herr.New(CodeNoReviewer, "no question service is mounted to review the plan")
	}
	log, inbox, err := x.resolve(run.Agent)
	if err != nil {
		return ExitOut{}, herr.Wrap(CodeNoReviewer, err, "the plan review cannot be asked")
	}
	r, err := qs.Ask(ctx, log, inbox, question.Question{Agent: run.Agent, Call: run.CallID, Text: in.Plan,
		Choices: []string{ChoiceApprove, ChoiceKeep, ChoiceDismiss}, Wait: true, Timeout: math.MaxInt64, Intent: IntentReview, Owned: true})
	if err != nil {
		return ExitOut{}, err
	}
	switch r.Outcome {
	case question.OutcomeNoAnswerer:
		return ExitOut{}, herr.New(CodeNoReviewer, "nobody can review the plan; plan mode stays on")
	case question.OutcomePending, question.OutcomeWithdrawn:
		return ExitOut{}, herr.New(CodeReviewInterrupted, "the plan review was interrupted; plan mode stays on")
	case question.OutcomeDeclined:
		return x.dismiss(run.Agent), nil
	}
	answer := strings.TrimSpace(r.Text)
	switch strings.ToLower(answer) {
	case ChoiceApprove:
		if _, err := x.c.Set(ctx, run.Agent.Session, Mode{Active: false, By: ByReview, Call: run.CallID}); err != nil {
			return ExitOut{}, err
		}
		return ExitOut{Approved: true}, nil
	case ChoiceDismiss:
		return x.dismiss(run.Agent), nil
	}
	feedback := answer
	if p := prefixOf(answer, ChoiceKeep); p != "" {
		feedback = strings.TrimSpace(strings.TrimPrefix(answer[len(p):], ":"))
	}
	if feedback == "" {
		feedback = "keep planning"
	}
	return ExitOut{}, herr.Newf(CodeRevisionRequested, "the reviewer asks for changes: %s", feedback)
}

func prefixOf(s, p string) string {
	if len(s) >= len(p) && strings.EqualFold(s[:len(p)], p) {
		return s[:len(p)]
	}
	return ""
}

func (x *Exit) validate(plan string) error {
	switch {
	case len(plan) > x.cfg.MaxPlanBytes:
		return herr.Newf(CodeInvalid, "the plan is %d bytes, more than maxPlanBytes %d", len(plan), x.cfg.MaxPlanBytes)
	case !strings.HasPrefix(strings.TrimSpace(plan), "#"):
		return herr.New(CodeInvalid, "the plan is Markdown that starts with a heading")
	}
	return nil
}

func (x *Exit) dismiss(ref agent.Ref) ExitOut {
	x.mu.Lock()
	x.dismissed[ref] = true
	x.mu.Unlock()
	return ExitOut{}
}

// Fence is the PreStep listener: after a dismissed review the turn's next step
// is rejected, so the turn ends blocked{by: plan}.
func (x *Exit) Fence(_ *cordis.Context, req agent.PreStepRequest,
	next func(agent.PreStepRequest) (agent.PreStepDecision, error)) (agent.PreStepDecision, error) {
	x.mu.Lock()
	dismissed := x.dismissed[req.Agent]
	delete(x.dismissed, req.Agent)
	x.mu.Unlock()
	if dismissed {
		return agent.Reject{By: ByPlan, Reason: fmt.Sprintf("the plan review was dismissed; plan mode stays on (%s)", ExitTool)}, nil
	}
	return next(req)
}

// Forget drops ref's pending dismissal.
func (x *Exit) Forget(ref agent.Ref) {
	x.mu.Lock()
	delete(x.dismissed, ref)
	x.mu.Unlock()
}
