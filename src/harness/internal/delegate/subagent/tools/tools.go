// Package subagenttools is delegate/subagent/tools (DH-D-SUBAGENT-6, C124):
// one delegation tool per configured target (tool.subagent) and the four
// control tools over a tree (subagent.tools: send_message, wait_agent,
// interrupt_agent, list_agents). Every tool is registered with the default
// reach, so a workflow script calls it through the tool endpoint (`dsh tool
// call`, DH-ADR-8) with the same owner and lineage as the model does.
package subagenttools

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/storage/spill"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// CodeRouteRefused refuses a catalogued route the target does not authorise.
const CodeRouteRefused subagent.Code = "subagent/route-unauthorised"

// Config is one target, tool.subagent's configuration.
type Config struct {
	// Instance names the tool: "" is "subagent", "reviewer" is
	// "subagent_reviewer".
	Instance    string `json:"instance,omitempty"`
	Description string `json:"description,omitempty"`
	// Fork begins the child from its creator's conversation; otherwise it is
	// spawned with an empty log.
	Fork bool `json:"fork,omitempty"`
	// Preset is the preset a child is composed from, "" for none.
	Preset string `json:"preset,omitempty"`
	// Presets are the agent_preset values the model may choose.
	Presets []string `json:"presets,omitempty"`
	// Routes are the catalogue ids the model may route a child to; with none,
	// a child keeps the default route.
	Routes []vocab.RouteID `json:"routes,omitempty"`
	// NoticeMaxBytes bounds the answer a wait returns.
	NoticeMaxBytes int `json:"noticeMaxBytes,omitempty"`
	// Runner names the external provider the target's children run as
	// ("codex", "claude-code": the name a subagent.codex or
	// subagent.claude-code entry publishes), looked up at each call; "" runs
	// them in process. Such a target takes no fork, and a preset, presets or
	// routes only when the runner declares the Preset or ModelOptions
	// capability (a foreign product such as Claude Code or Codex does not).
	Runner string `json:"runner,omitempty"`
	// Isolation is where the target's children work: "none", the default, is
	// the creator's directory, and "worktree" a Git worktree and branch of the
	// child's own, which nothing merges; it needs x.worktree.service and a Git
	// repository. The model cannot set it.
	Isolation string `json:"isolation,omitempty"`
}

// Validate refuses a configuration whose calls could never succeed. caps are
// the declared capabilities of the runner c names, nil when c names none or
// it is not published yet (its calls are then checked as they start).
func (c Config) Validate(caps *subagent.Capabilities) error {
	if err := subagent.ValidIsolation(c.Isolation); err != nil {
		return fmt.Errorf("subagent tools: %w", err)
	}
	if c.Runner == "" {
		return nil
	}
	if c.Fork {
		return fmt.Errorf("subagent tools: a target with runner %q takes no fork", c.Runner)
	}
	if caps == nil {
		return nil
	}
	if (c.Preset != "" || len(c.Presets) > 0) && !caps.Preset {
		return fmt.Errorf("subagent tools: runner %q takes no harness preset, so its target takes no preset or presets", c.Runner)
	}
	if len(c.Routes) > 0 && !caps.ModelOptions {
		return fmt.Errorf("subagent tools: runner %q takes no per-call model, so its target takes no routes", c.Runner)
	}
	return nil
}

var instanceRE = regexp.MustCompile(`^[a-z0-9]+(?:[-_][a-z0-9]+)*$`)

// ToolName is the model-facing name of the target's tool.
func (c Config) ToolName() (string, error) {
	if c.Instance == "" {
		return "subagent", nil
	}
	if !instanceRE.MatchString(c.Instance) || len(c.Instance) > 54 {
		return "", fmt.Errorf("subagent tools: instance %q is not a lower-case name of at most 54 bytes", c.Instance)
	}
	return "subagent_" + strings.ReplaceAll(c.Instance, "-", "_"), nil
}

// Catalogue is the C87 model catalogue as of a call; nil when none is mounted.
type Catalogue func() *llm.Catalogue

// Target is one target's delegation tool.
type Target struct {
	rt     subagent.Runtime
	owner  *cordis.Context
	cfg    Config
	cat    Catalogue
	prep   subagent.Preparer
	spills func() spill.Store
	runner func(provider string) subagent.Runner
}

// WithRunners is t whose external provider, Config.Runner, is the runner r
// returns for it as of the call (nil when none is published).
func (t *Target) WithRunners(r func(provider string) subagent.Runner) *Target {
	t.runner = r
	return t
}

// WithSpill is t whose cut answers are saved whole through the spill store s
// returns as of the call (nil when none is mounted), owned by the caller.
func (t *Target) WithSpill(s func() spill.Store) *Target {
	t.spills = s
	return t
}

// NewTarget is the tool of target cfg: its children are started through rt,
// owned by owner and prepared by prep.
func NewTarget(rt subagent.Runtime, owner *cordis.Context, cfg Config, cat Catalogue, prep subagent.Preparer) *Target {
	if cfg.NoticeMaxBytes <= 0 {
		cfg.NoticeMaxBytes = subagent.DefaultNoticeMaxBytes
	}
	return &Target{rt: rt, owner: owner, cfg: cfg, cat: cat, prep: prep}
}

// DelegateIn is a delegation tool's input. An empty model field is absent.
type DelegateIn struct {
	Description     string `json:"description"`
	Prompt          string `json:"prompt"`
	Name            string `json:"name,omitempty"`
	Provider        string `json:"provider,omitempty"`
	Model           string `json:"model,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	AgentPreset     string `json:"agent_preset,omitempty"`
	Wait            bool   `json:"wait,omitempty"`
}

// DelegateOut is {kind: activation, name} without wait, and the settled run
// with it.
type DelegateOut struct {
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Stop       string `json:"stop,omitempty"`
	Diagnostic string `json:"diagnostic,omitempty"`
	// Confined is how the host confined an external run (subagent.Confined):
	// by-product means that it ran outside the host's sandbox. Without wait
	// the settlement notice says it.
	Confined  string `json:"confined,omitempty"`
	Answer    string `json:"answer,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	// Spill is the locator of the whole answer when it was cut
	// (DH-ADR-SUBAGENT-9); SpillError says why there is none.
	Spill      *event.Spill `json:"spill,omitempty"`
	SpillError string       `json:"spill_error,omitempty"`
	// Worktree is what a child of an isolated target left.
	Worktree *subagent.Worktree `json:"worktree,omitempty"`
}

// CitedSpill makes the save the tool/result's spill citation
// (tools.SpillCiter), so the session store keeps the answer while the result
// that cites it is live.
func (o DelegateOut) CitedSpill() *event.Spill { return o.Spill }

// route is the child's model selection: nil for the default, otherwise a
// catalogued route (llm/unknown-route when it is not one, byte for byte) the
// target authorises. It runs before the start, so a refusal creates nothing.
func (t *Target) route(in DelegateIn) (*agent.ModelSelection, error) {
	if in.Provider == "" && in.Model == "" {
		if in.ReasoningEffort != "" {
			return nil, &subagent.Error{Code: subagent.CodeInvalid, Msg: "reasoning_effort needs a provider"}
		}
		return nil, nil
	}
	id, model := vocab.RouteID(in.Provider), in.Model
	if id == "" {
		id, model = vocab.RouteID(in.Model), ""
	}
	var cat *llm.Catalogue
	if t.cat != nil {
		cat = t.cat()
	}
	if cat == nil {
		return nil, &llm.UnknownRouteError{ID: id}
	}
	e, err := cat.Lookup(id)
	if err != nil {
		return nil, err
	}
	if model != "" && model != e.Model {
		return nil, &llm.UnknownRouteError{ID: id}
	}
	if !slices.Contains(t.cfg.Routes, e.ID) {
		return nil, &subagent.Error{Code: CodeRouteRefused, Msg: fmt.Sprintf("target %q may not route a child to %q", t.cfg.Instance, e.ID)}
	}
	return &agent.ModelSelection{Route: e.Route, Model: e.Model, Controls: vocab.Controls{Effort: in.ReasoningEffort}}, nil
}

// Delegate is the tool's body: it checks the route and the preset, then
// starts a child whose creator is the calling agent. With wait it returns the
// settled run, and cancelling the call disposes the child.
func (t *Target) Delegate(ctx context.Context, in DelegateIn, run tools.Run) (DelegateOut, error) {
	if strings.TrimSpace(in.Prompt) == "" {
		return DelegateOut{}, &subagent.Error{Code: subagent.CodeInvalid, Msg: "a prompt is required"}
	}
	model, err := t.route(in)
	if err != nil {
		return DelegateOut{}, err
	}
	preset := t.cfg.Preset
	if in.AgentPreset != "" {
		if !slices.Contains(t.cfg.Presets, in.AgentPreset) {
			return DelegateOut{}, &subagent.Error{Code: subagent.CodeInvalid, Msg: fmt.Sprintf("agent_preset %q is not one this target allows", in.AgentPreset)}
		}
		preset = in.AgentPreset
	}
	spec := subagent.Spec{
		Name: in.Name, Preset: preset, Creator: run.Agent, Prompt: in.Prompt, Model: model,
		ToolCall: run.CallID, Provider: t.prep, Notify: !in.Wait, Isolation: t.cfg.Isolation,
	}
	if t.cfg.Runner != "" {
		var r subagent.Runner
		if t.runner != nil {
			r = t.runner(t.cfg.Runner)
		}
		if r == nil {
			return DelegateOut{}, &subagent.Error{Code: subagent.CodeUnavailable,
				Msg: fmt.Sprintf("provider %q is not loaded (no layer mounts it, or --safe turned it off)", t.cfg.Runner)}
		}
		spec.Runner, spec.Provider = r, nil
	}
	act, err := t.rt.Start(t.owner, spec)
	if err != nil {
		return DelegateOut{}, err
	}
	out := DelegateOut{Kind: "activation", Name: act.Name()}
	if !in.Wait {
		return out, nil
	}
	r, err := act.Result(ctx)
	if err != nil {
		if derr := act.Dispose(context.WithoutCancel(ctx)); derr != nil {
			err = errors.Join(err, derr)
		}
		return DelegateOut{}, err
	}
	out.Kind, out.Stop, out.Diagnostic = "settled", string(r.Stop), r.Diagnostic
	out.Confined, out.Worktree = string(r.Confined), r.Worktree
	out.Answer, out.Truncated = cut(r.Output, t.cfg.NoticeMaxBytes)
	if out.Truncated {
		out.Spill, out.SpillError = t.save(ctx, run.Agent.Session, act.Name(), r.Output)
	}
	return out, nil
}

// save keeps the whole answer in the spill store, owned by the calling
// session so it may read it back; a failure is reported, not fatal.
func (t *Target) save(ctx context.Context, owner session.ID, name, answer string) (*event.Spill, string) {
	var st spill.Store
	if t.spills != nil {
		st = t.spills()
	}
	if st == nil {
		return nil, "no spill store is mounted; the rest of the answer was not saved"
	}
	_, ref, err := spill.Save(ctx, st, string(owner), name+"-answer.txt", []byte(answer), 0)
	if err != nil {
		return nil, "the rest of the answer was not saved: " + err.Error()
	}
	return ref, ""
}

// cut is s cut to at most n bytes on a rune boundary.
func cut(s string, n int) (string, bool) {
	if len(s) <= n {
		return s, false
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n], true
}

// Declaration is the target's tool.
func (t *Target) Declaration() (*tools.Declaration, error) {
	var caps *subagent.Capabilities
	if t.cfg.Runner != "" && t.runner != nil {
		if r := t.runner(t.cfg.Runner); r != nil {
			c := r.Capabilities()
			caps = &c
		}
	}
	if err := t.cfg.Validate(caps); err != nil {
		return nil, err
	}
	name, err := t.cfg.ToolName()
	if err != nil {
		return nil, err
	}
	desc := t.cfg.Description
	if desc == "" {
		desc = "Delegate a task to a child agent."
	}
	return tools.Define(tools.Spec[DelegateIn, DelegateOut]{Name: name,
		Description: desc + " Give a description and a prompt. Without wait you are told when the child settles; " +
			"with wait the call returns its answer.",
		Run: t.Delegate, Timeout: tools.NoDeadline, BoundsOwnOutput: true,
		Effects: []tools.Effect{tools.EffectSession}}), nil
}

// The control tools' bounds (subagent-team.md sec. 4).
const (
	DefaultMaxMessageBytes = 32768
	DefaultWait            = 30 * time.Second
	MinWait                = 10 * time.Second
	MaxWait                = time.Hour
	DefaultListLimit       = 50
	MaxListLimit           = 200
)

// Control is the four control tools over one runtime, for agents owned by
// owner.
type Control struct {
	rt       subagent.Runtime
	owner    *cordis.Context
	maxBytes int

	mu   sync.Mutex
	last map[agent.Ref]event.Seq // the position wait_agent last reported, per caller
}

// NewControl is the control tools over rt; maxBytes <= 0 is the default.
func NewControl(rt subagent.Runtime, owner *cordis.Context, maxBytes int) *Control {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxMessageBytes
	}
	return &Control{rt: rt, owner: owner, maxBytes: maxBytes, last: map[agent.Ref]event.Seq{}}
}

// member resolves agent in caller's tree: "lead" is the root, otherwise a
// session id or a path of names from the root ("reviewer/checker", an
// optional "lead/" in front). A bare name is the path of a root's child only,
// so equal names in two branches never select the wrong agent.
func (c *Control) member(ctx context.Context, caller agent.Ref, ref string) (subagent.Member, bool, error) {
	tree, err := c.rt.Tree(ctx, caller.Session)
	if err != nil {
		return subagent.Member{}, false, err
	}
	if ref == "lead" && len(tree) > 0 {
		return tree[0], true, nil
	}
	for _, m := range tree {
		if string(m.Session) == ref {
			return m, true, nil
		}
	}
	want := strings.TrimPrefix(ref, "lead/")
	ps := paths(tree)
	var found []subagent.Member
	for _, m := range tree {
		if m.Depth > 0 && ps[m.Session] == want {
			found = append(found, m)
		}
	}
	switch len(found) {
	case 0:
		return subagent.Member{}, false, nil
	case 1:
		return found[0], true, nil
	}
	return subagent.Member{}, false, &subagent.Error{Code: subagent.CodeInvalid, Msg: fmt.Sprintf("%q names %d agents; use a session id", ref, len(found))}
}

// paths is every member's path: "lead" for the root, otherwise its creator's
// path (without "lead") and its own name joined by "/".
func paths(tree []subagent.Member) map[session.ID]string {
	by := make(map[session.ID]subagent.Member, len(tree))
	for _, m := range tree {
		by[m.Session] = m
	}
	out := make(map[session.ID]string, len(tree))
	var path func(m subagent.Member, hops int) string
	path = func(m subagent.Member, hops int) string {
		if p, ok := out[m.Session]; ok {
			return p
		}
		p := label(m)
		if m.Depth > 0 {
			if c, ok := by[m.Creator]; ok && c.Depth > 0 && hops < len(tree) {
				p = path(c, hops+1) + "/" + p
			}
		}
		out[m.Session] = p
		return p
	}
	for _, m := range tree {
		path(m, 0)
	}
	return out
}

// SendIn is send_message's input.
type SendIn struct {
	Agent   string `json:"agent"`
	Message string `json:"message"`
}

// SendOut is send_message's receipt.
type SendOut struct {
	MessageID string `json:"messageId"`
}

// Send is send_message: it steers message to agent. The message id is the
// sender's session and the call id, so a replayed call is delivered once
// while senders (or turns of a provider that reuses call ids such as
// "call_0") never collide in the target's inbox, which dedupes by id.
func (c *Control) Send(ctx context.Context, in SendIn, run tools.Run) (SendOut, error) {
	if len(in.Message) > c.maxBytes {
		return SendOut{}, &subagent.Error{Code: subagent.CodeInvalid, Msg: fmt.Sprintf("the message is over %d bytes", c.maxBytes)}
	}
	m, ok, err := c.member(ctx, run.Agent, in.Agent)
	if err != nil {
		return SendOut{}, err
	}
	if !ok {
		return SendOut{}, &subagent.Error{Code: subagent.CodeNotInTree, Msg: fmt.Sprintf("no agent %q in your tree", in.Agent)}
	}
	r, err := c.rt.Send(c.owner, run.Agent, m.Session, subagent.Message{ID: MessageID(run), Text: in.Message, ToolCall: run.CallID})
	if err != nil {
		return SendOut{}, err
	}
	return SendOut{MessageID: r.MessageID}, nil
}

// MessageID is the inbox id of the message run's send_message call sends;
// an empty call id leaves the runtime to mint a fresh one.
func MessageID(run tools.Run) string {
	if run.CallID == "" {
		return ""
	}
	return "am_" + string(run.Agent.Session) + "_" + run.CallID
}

// WaitIn is wait_agent's input.
type WaitIn struct {
	TimeoutMs int `json:"timeout_ms,omitempty"`
}

// WaitOut is wait_agent's result.
type WaitOut struct {
	TimedOut bool `json:"timedOut"`
}

// WaitFor is the wait a call asks for: the default for 0, otherwise clamped
// to MinWait..MaxWait.
func WaitFor(in WaitIn) time.Duration {
	if in.TimeoutMs <= 0 {
		return DefaultWait
	}
	return min(max(time.Duration(in.TimeoutMs)*time.Millisecond, MinWait), MaxWait)
}

// Wait is wait_agent: it blocks until the caller's own next-step inbox holds
// input newer than the position the caller's last wait reported.
func (c *Control) Wait(ctx context.Context, in WaitIn, run tools.Run) (WaitOut, error) {
	c.mu.Lock()
	after := c.last[run.Agent]
	c.mu.Unlock()
	wctx, cancel := context.WithTimeout(ctx, WaitFor(in))
	defer cancel()
	r, err := c.rt.Wait(wctx, run.Agent, after)
	if err != nil {
		return WaitOut{}, err
	}
	if !r.TimedOut {
		c.mu.Lock()
		if r.At > c.last[run.Agent] {
			c.last[run.Agent] = r.At
		}
		c.mu.Unlock()
	}
	return WaitOut{TimedOut: r.TimedOut}, nil
}

// InterruptIn is interrupt_agent's input.
type InterruptIn struct {
	Agent string `json:"agent"`
}

// InterruptOut is interrupt_agent's one line.
type InterruptOut struct {
	Result string `json:"result"`
}

// Interrupt is interrupt_agent: a descendant stops its current work; an
// absent target is an accepted no-op.
func (c *Control) Interrupt(ctx context.Context, in InterruptIn, run tools.Run) (InterruptOut, error) {
	m, ok, err := c.member(ctx, run.Agent, in.Agent)
	if err != nil {
		return InterruptOut{}, err
	}
	if !ok {
		return InterruptOut{Result: fmt.Sprintf("no agent %q; nothing to interrupt", in.Agent)}, nil
	}
	if err := c.rt.Interrupt(run.Agent, m.Session); err != nil {
		return InterruptOut{}, err
	}
	return InterruptOut{Result: "interrupted " + label(m)}, nil
}

// ListIn is list_agents' input. IncludeDismissed is accepted; no member is
// dismissed yet.
type ListIn struct {
	Cursor           string `json:"cursor,omitempty"`
	Limit            int    `json:"limit,omitempty"`
	IncludeDismissed bool   `json:"include_dismissed,omitempty"`
}

// Row is one member as list_agents shows it.
type Row struct {
	Name    string `json:"name"`
	Session string `json:"session"`
	Status  string `json:"status"`
	Creator string `json:"creator,omitempty"`
}

// ListOut is a page of the tree and the cursor of the next one.
type ListOut struct {
	Agents []Row  `json:"agents"`
	Cursor string `json:"cursor,omitempty"`
}

// List is list_agents: the caller's tree, root first, a page at a time.
func (c *Control) List(ctx context.Context, in ListIn, run tools.Run) (ListOut, error) {
	limit := in.Limit
	if limit <= 0 {
		limit = DefaultListLimit
	}
	limit = min(limit, MaxListLimit)
	from := 0
	if in.Cursor != "" {
		n, err := strconv.Atoi(in.Cursor)
		if err != nil || n < 0 {
			return ListOut{}, &subagent.Error{Code: subagent.CodeInvalid, Msg: fmt.Sprintf("cursor %q is not one list_agents gave", in.Cursor)}
		}
		from = n
	}
	tree, err := c.rt.Tree(ctx, run.Agent.Session)
	if err != nil {
		return ListOut{}, err
	}
	out, ps := ListOut{Agents: []Row{}}, paths(tree)
	for i := from; i < len(tree) && len(out.Agents) < limit; i++ {
		m := tree[i]
		out.Agents = append(out.Agents, Row{Name: ps[m.Session], Session: string(m.Session), Status: string(m.Status), Creator: string(m.Creator)})
	}
	if next := from + len(out.Agents); next < len(tree) {
		out.Cursor = strconv.Itoa(next)
	}
	return out, nil
}

// label is the name a member is shown by: "lead" for a root.
func label(m subagent.Member) string {
	switch {
	case m.Depth == 0:
		return "lead"
	case m.Name != "":
		return m.Name
	}
	return string(m.Session)
}

// ContextName is the identity and communication runtime context.
const ContextName = "subagent-identity"

// Identity is the identity and communication guidance of agent self
// (DH-ADR-SUBAGENT-8): who it is in its tree and how it talks to the other
// members. It is derived from the live tree at every assembly, so it is right
// after a fork (a new root) and after a resume, and no inherited history
// carries a stale one.
func (c *Control) Identity(ctx context.Context, self session.ID) (string, bool, error) {
	tree, err := c.rt.Tree(ctx, self)
	if err != nil {
		return "", false, err
	}
	i := slices.IndexFunc(tree, func(m subagent.Member) bool { return m.Session == self })
	if i < 0 {
		return "", false, nil
	}
	me, ps := tree[i], paths(tree)
	var b strings.Builder
	if me.Depth == 0 {
		b.WriteString(`You are agent "lead", the root of your agent tree.`)
	} else {
		creator := "lead"
		if p, ok := ps[me.Creator]; ok {
			creator = p
		}
		fmt.Fprintf(&b, "You are a subagent delegated by agent %q. Your name is %q. Your final answer is returned to %q.", creator, ps[self], creator)
	}
	fmt.Fprintf(&b, "\nYour tree has %d agent(s). Name an agent by its path from the root (\"lead\" is the root). "+
		"Use %s to steer an agent of your tree, %s to wait for a message to you, %s to list the agents and their status, "+
		"and %s to stop the work of an agent you created.", len(tree), SendName, WaitName, ListName, InterruptName)
	return b.String(), true, nil
}

// The control tools' names.
const (
	SendName      = "send_message"
	WaitName      = "wait_agent"
	InterruptName = "interrupt_agent"
	ListName      = "list_agents"
)

// Declarations are the four control tools; list_agents overlaps with
// anything.
func (c *Control) Declarations() []*tools.Declaration {
	return []*tools.Declaration{
		tools.Define(tools.Spec[SendIn, SendOut]{Name: SendName,
			Description: "Send a message to an agent of your tree (its name, lead, or its session id); it steers that agent.",
			Run:         c.Send, Effects: []tools.Effect{tools.EffectSession}}),
		tools.Define(tools.Spec[WaitIn, WaitOut]{Name: WaitName,
			Description: "Wait until a message reaches you, or timeout_ms (10000 to 3600000, default 30000) passes.",
			Run:         c.Wait, Timeout: MaxWait + time.Minute, Effects: []tools.Effect{tools.EffectNone}}),
		tools.Define(tools.Spec[InterruptIn, InterruptOut]{Name: InterruptName,
			Description: "Ask an agent you created, directly or not, to stop its current work.",
			Run:         c.Interrupt, Effects: []tools.Effect{tools.EffectSession}}),
		tools.Define(tools.Spec[ListIn, ListOut]{Name: ListName,
			Description: "List the agents of your tree: name, status (running, inactive, settled, missing).",
			Run:         c.List, Overlap: func(ListIn) tools.Overlap { return tools.Free },
			Effects: []tools.Effect{tools.EffectNone}}),
	}
}
