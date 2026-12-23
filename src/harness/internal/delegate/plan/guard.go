package plan

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/human/question/tool"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools/items/todo"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
	"github.com/smartpcr/agent-plugin/src/harness/internal/world/sandbox"
)

// GuardID is the plan guard's id in the tool pipeline.
const GuardID = "plan.mode"

// CodeReadOnly is a call plan mode refused.
const CodeReadOnly tools.Code = "plan/read-only"

// ExitTool is the tool the model leaves plan mode through.
const ExitTool = "exit_plan_mode"

// The enforcements.
const (
	EnforceReadOnly = "read-only"
	EnforceGuidance = "guidance"
)

// Config is plan.Config (UP-CFG-dsh-plan-mode).
type Config struct {
	// Section is the prompt section shown while plan mode is active.
	Section string `json:"section"`
	// Enforcement is read-only (the guard and the ceiling) or guidance (the
	// section only).
	Enforcement string `json:"enforcement"`
	// AllowTools are tools plan mode admits besides the reads.
	AllowTools []string `json:"allowTools,omitempty"`
	// MaxPlanBytes bounds the plan exit_plan_mode submits.
	MaxPlanBytes int `json:"maxPlanBytes"`
}

// DefaultConfig is the shipped configuration.
func DefaultConfig() Config {
	return Config{
		Section: "Plan mode is active: explore and read, change nothing. When the plan is ready, " +
			"submit it with " + ExitTool + " for review.",
		Enforcement: EnforceReadOnly, MaxPlanBytes: 262144,
	}
}

// Validate checks c.
func (c Config) Validate() error {
	switch {
	case c.Section == "":
		return fmt.Errorf("plan: section must not be empty")
	case c.Enforcement != EnforceReadOnly && c.Enforcement != EnforceGuidance:
		return fmt.Errorf("plan: enforcement %q is not read-only or guidance", c.Enforcement)
	case c.MaxPlanBytes <= 0:
		return fmt.Errorf("plan: maxPlanBytes must be positive")
	}
	return nil
}

// conversational are the tools that change only the conversation.
var conversational = []string{ExitTool, todo.ToolName, tool.Name}

// Guard is the plan guard: deny-only, global, over every origin (the model,
// a person's call, a script's through the tool command line). It reads the
// state captured when the agent's step was proposed; a call outside a step
// (or a person's call, which no step captures) reads the logged state.
type Guard struct {
	cfg    Config
	state  func(context.Context, session.ID) (State, error)
	capper sandbox.Clamper
	// Describe, when set, reports the plan state the last request header of a
	// session described (Controller.Described); Capture adds the transition
	// notice from it.
	Describe func(session.ID) (active bool, at event.Seq, ok bool)

	mu    sync.Mutex
	steps map[agent.Ref]stepState
	caps  map[session.ID]func()
}

type stepState struct {
	st  State
	err error
}

// NewGuard is the guard over state; capper, if not nil, clamps a session's
// commands to read-only while plan mode is active, and without it commands
// are denied.
func NewGuard(cfg Config, state func(context.Context, session.ID) (State, error), capper sandbox.Clamper) (*Guard, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &Guard{cfg: cfg, state: state, capper: capper, steps: map[agent.Ref]stepState{}, caps: map[session.ID]func(){}}, nil
}

// Capture is the PreStep listener: the plan state of the step being
// proposed, read once, which the step's calls, its section and its transition
// notice all read, so a change after capture reaches the next step only.
func (g *Guard) Capture(_ *cordis.Context, req agent.PreStepRequest,
	next func(agent.PreStepRequest) (agent.PreStepDecision, error)) (agent.PreStepDecision, error) {
	st, err := g.state(req.Ctx, req.Agent.Session)
	g.mu.Lock()
	g.steps[req.Agent] = stepState{st: st, err: err}
	g.mu.Unlock()
	if err == nil {
		m, ok, err := g.notice(req.Agent.Session, st)
		if err != nil {
			return nil, err
		}
		if ok {
			req.Messages = append(req.Messages, m)
		}
	}
	return next(req)
}

// Forget drops ref's captured state.
func (g *Guard) Forget(ref agent.Ref) {
	g.mu.Lock()
	delete(g.steps, ref)
	g.mu.Unlock()
}

// Check is the tools.Guard.
func (g *Guard) Check(ctx context.Context, c tools.Call) *tools.Denial {
	ref := c.Agent()
	if ref.Session == "" {
		return nil
	}
	st, ok := g.stateOf(ctx, ref, c.Origin() == tools.OriginUser)
	if !ok {
		return nil
	}
	if !st.Active {
		g.uncap(ref.Session)
		return nil
	}
	effects := callEffects(c)
	if g.cfg.Enforcement == EnforceGuidance || g.admits(c, effects) {
		return nil
	}
	if sandboxed(effects) {
		// A command: the sandbox it runs in bounds what it writes, so it runs
		// under the read-only clamp or not at all.
		if err := g.capRead(ref.Session); err != nil {
			return &tools.Denial{Code: CodeReadOnly, Reason: fmt.Sprintf(
				"plan mode runs commands only under a read-only sandbox, which cannot be applied (%v); leave plan mode with %s", err, ExitTool)}
		}
		return nil
	}
	return &tools.Denial{Code: CodeReadOnly, Reason: fmt.Sprintf(
		"plan mode is active: %s may change state; submit the plan with %s to leave plan mode", c.Name(), ExitTool)}
}

// boundedBySandbox are the effects the session sandbox, and so the read-only
// clamp, bounds: a session or config change happens outside it.
var boundedBySandbox = []tools.Effect{tools.EffectFiles, tools.EffectProcess, tools.EffectNetwork}

// callEffects is the effects of c (tools.Declaration.EffectsOf), nil for a call
// refused at resolve.
func callEffects(c tools.Call) []tools.Effect {
	d := c.Tool()
	if d == nil {
		return nil
	}
	return d.EffectsOf(c.Arguments())
}

// sandboxed reports whether a call with effects is a command the session
// sandbox wholly bounds: it starts a process, and every effect it declares is
// one the clamp governs. A call that also changes the session (attaching a
// plugin, whose process runs under its own confinement) is not one.
func sandboxed(effects []tools.Effect) bool {
	if !slices.Contains(effects, tools.EffectProcess) {
		return false
	}
	for _, e := range effects {
		if !slices.Contains(boundedBySandbox, e) {
			return false
		}
	}
	return true
}

// stateOf is the plan state of ref's step: the captured one, or with none
// captured (or live) the logged one; ok false for a session not live here. A
// state that cannot be read is plan mode: fail closed.
func (g *Guard) stateOf(ctx context.Context, ref agent.Ref, live bool) (State, bool) {
	g.mu.Lock()
	cap, ok := g.steps[ref]
	g.mu.Unlock()
	if !ok || live {
		cap.st, cap.err = g.state(ctx, ref.Session)
	}
	if herr.Has(cap.err, CodeNoSession) {
		return State{}, false
	}
	if cap.err != nil {
		return State{Active: true}, true
	}
	return cap.st, true
}

// Section is the plan section of ref's step: Config.Section while the step's
// state is plan mode, under either enforcement, and "" otherwise.
func (g *Guard) Section(ctx context.Context, ref agent.Ref) string {
	if st, ok := g.stateOf(ctx, ref, false); ok && st.Active {
		return g.cfg.Section
	}
	return ""
}

func (g *Guard) admits(c tools.Call, effects []tools.Effect) bool {
	if slices.Contains(conversational, c.Name()) || slices.Contains(g.cfg.AllowTools, c.Name()) {
		return true
	}
	return slices.Equal(effects, []tools.Effect{tools.EffectNone})
}

// capRead clamps session s to read-only until plan mode is left.
func (g *Guard) capRead(s session.ID) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.caps[s]; ok {
		return nil
	}
	if g.capper == nil {
		return fmt.Errorf("the sandbox resolver cannot clamp a session")
	}
	release, err := g.capper.Clamp(s, sandbox.ReadOnly)
	if err != nil {
		return err
	}
	g.caps[s] = release
	return nil
}

// Changed follows a plan mode change of session s: leaving plan mode lifts the
// clamp at once.
func (g *Guard) Changed(s session.ID, st State) {
	if !st.Active {
		g.uncap(s)
	}
}

func (g *Guard) uncap(s session.ID) {
	g.mu.Lock()
	release := g.caps[s]
	delete(g.caps, s)
	g.mu.Unlock()
	if release != nil {
		release()
	}
}

// Close releases every cap.
func (g *Guard) Close() error {
	g.mu.Lock()
	caps := g.caps
	g.caps = map[session.ID]func(){}
	g.mu.Unlock()
	for _, release := range caps {
		release()
	}
	return nil
}
