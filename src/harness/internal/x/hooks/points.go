package hooks

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/delegate/subagent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// By names this component in refusals; CodeDenied is the code of a call a hook
// denied.
const (
	By                    = "x.hooks"
	CodeDenied tools.Code = "hooks/denied"
)

// The defaults of Options.
const (
	DefaultMaxContext           = 16 << 10
	DefaultStderrSummary        = 500
	DefaultMaxStopContinuations = 3
)

// Event is what happened at a point; a field another point owns is zero.
type Event struct {
	Point Point
	// Session is the session the point concerns, for a subagent point the root.
	Session session.ID
	Turn    int
	// Resume is SessionStart's source: a stored session, not a new one.
	Resume bool
	// Prompt is UserPromptSubmit's text.
	Prompt string
	// Call and Outcome are the tool points'.
	Call    tools.Call
	Outcome tools.Outcome
	// StopActive says at Stop that a hook already kept this turn open.
	StopActive bool
	// Started and Settled are the subagent points'.
	Started subagent.Started
	Settled subagent.Settled
}

// Recorder writes the audit events; session.Service is one.
type Recorder interface {
	RecordLogOnly(ctx context.Context, id session.ID, drafts []event.Draft, o session.LogOnlyOptions) (session.LogOnlyOutcome, error)
}

// Agents finds a live agent; agent.Registry is one.
type Agents interface {
	Get(id session.ID) (agent.Agent, bool)
}

// Options are what Mount attaches the hooks with. Zero bounds take the defaults.
type Options struct {
	Runner *Runner
	// Select returns the hooks that match an event, in file order, each with its
	// input encoded.
	Select   func(Event) []Hook
	Tools    tools.Service
	Sessions Recorder
	Agents   Agents

	MaxParallel          int
	MaxContext           int
	StderrSummary        int
	MaxStopContinuations int
}

// live is what the points keep of one live session.
type live struct {
	turn int
	// stops counts the continuations in a row Stop hooks forced in stopTurn.
	stops, stopTurn int
	// waiting is start context the next step delivers.
	waiting []vocab.Message
	// noted is PreToolUse context by call id, delivered with the call's result.
	noted map[string]string
	// denied holds the calls a hook denied: their bodies never ran.
	denied map[string]bool
}

type engine struct {
	Options
	// base ends when the component unloads; background runs end with it.
	base context.Context
	wg   sync.WaitGroup

	mu       sync.Mutex
	sessions map[session.ID]*live
	runs     map[string]*childRun
}

// childRun is a subagent run whose start was seen; ran closes when its
// SubagentStart hooks are done, so its stop never overtakes them.
type childRun struct {
	started subagent.Started
	ran     chan struct{}
}

// Mount attaches the hooks to the nine points as effects of ctx.
func Mount(ctx *cordis.Context, o Options) error {
	if o.MaxContext <= 0 {
		o.MaxContext = DefaultMaxContext
	}
	if o.StderrSummary <= 0 {
		o.StderrSummary = DefaultStderrSummary
	}
	if o.MaxStopContinuations <= 0 {
		o.MaxStopContinuations = DefaultMaxStopContinuations
	}
	base, cancel := context.WithCancel(context.Background())
	e := &engine{Options: o, base: base, sessions: map[session.ID]*live{}, runs: map[string]*childRun{}}
	for _, on := range []func() (*cordis.EffectHandle, error){
		func() (*cordis.EffectHandle, error) {
			return ctx.Effect("x.hooks.background", func() (cordis.Disposer, error) {
				return func() error { cancel(); e.wg.Wait(); return nil }, nil
			})
		},
		func() (*cordis.EffectHandle, error) { return agent.Created.On(ctx, e.created) },
		func() (*cordis.EffectHandle, error) { return agent.PreStep.On(ctx, e.preStep) },
		func() (*cordis.EffectHandle, error) { return o.Tools.Decide(ctx, By, e.decide) },
		func() (*cordis.EffectHandle, error) { return o.Tools.Shape(ctx, By, e.shape) },
		func() (*cordis.EffectHandle, error) { return agent.OnTurnStopping(ctx, e.stopping) },
		func() (*cordis.EffectHandle, error) { return session.Committed.On(ctx, e.committed) },
		func() (*cordis.EffectHandle, error) { return agent.Disposed.On(ctx, e.disposed) },
	} {
		if _, err := on(); err != nil {
			cancel()
			return err
		}
	}
	return nil
}

// with runs fn on id's state under the lock.
func (e *engine) with(id session.ID, fn func(*live)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	l := e.sessions[id]
	if l == nil {
		l = &live{noted: map[string]string{}, denied: map[string]bool{}}
		e.sessions[id] = l
	}
	fn(l)
}

// fire runs the hooks that match ev and merges their answers; every run is
// recorded in ev.Session.
func (e *engine) fire(ctx context.Context, ev Event) Answer {
	hs := e.Select(ev)
	if len(hs) == 0 {
		return Answer{}
	}
	a := Merge(ev.Point, e.Runner.Fire(ctx, ev.Point, hs, e.MaxParallel, &audit{e: e, ev: ev, ids: map[string]string{}}), e.MaxContext)
	if a.Halt && a.HaltReason == "" {
		a.HaltReason = "a hook stopped the turn"
	}
	return a
}

// audit records the runs of one event.
type audit struct {
	e   *engine
	ev  Event
	mu  sync.Mutex
	ids map[string]string
}

func (a *audit) Started(h Hook) {
	id, confine := rand.Text(), "session"
	if h.Command.Unconfined {
		confine = "none"
	}
	a.mu.Lock()
	a.ids[h.key()] = id
	a.mu.Unlock()
	d, err := InvokedType.Draft(Invoked{Run: id, Handler: h.Name, Source: h.Source, Point: a.ev.Point,
		Dialect: h.Dialect, Matcher: h.Matcher, Turn: a.ev.Turn, Confine: confine})
	a.record(d, err)
}

func (a *audit) Settled(h Hook, o Output, took time.Duration) {
	a.mu.Lock()
	id := a.ids[h.key()]
	a.mu.Unlock()
	eff := Answered{Hook: h.Name, OnFailure: h.OnFailure, Output: o}.settled(a.ev.Point)
	if o.Failure != "" {
		slog.Warn("a hook could not answer", "session", a.ev.Session, "point", a.ev.Point, "hook", h.Name, "failure", o.Failure, "decision", eff.Decision)
	}
	d, err := ResultType.Draft(Result{Run: id, Handler: h.Name, Decision: eff.Decision.String(), ExitCode: o.Exit,
		Failure: o.Failure, DurationMs: took.Milliseconds(), StderrSummary: cut(o.Stderr, a.e.StderrSummary),
		Notice: o.Notice, Halt: o.Halt, HaltReason: o.HaltReason, Detail: cut(o.Detail, a.e.StderrSummary)})
	a.record(d, err)
}

// record writes d whatever became of the event's context: a cancelled turn's
// hooks ran too.
func (a *audit) record(d event.Draft, err error) {
	if err == nil {
		_, err = a.e.Sessions.RecordLogOnly(context.Background(), a.ev.Session, []event.Draft{d}, session.LogOnlyOptions{})
	}
	if err != nil {
		slog.Error("a hook run was not recorded", "session", a.ev.Session, "point", a.ev.Point, "err", err)
	}
}

// halt ends id's running turn for a hook's continue:false.
func (e *engine) halt(id session.ID) {
	a, ok := e.Agents.Get(id)
	if !ok {
		return
	}
	if err := agent.Cancel(a, agent.CauseExtension, agent.CancelOptions{Scope: agent.ScopeTurn, Inbox: agent.InboxKeep}); err != nil {
		slog.Error("a hook could not stop the turn", "session", id, "err", err)
	}
}

// message is text as a logged message whose source is this component.
func message(p Point, text string) (vocab.Message, error) {
	m, err := vocab.NewMessage(vocab.RoleUser, vocab.TextBlock(text))
	if err != nil {
		return m, err
	}
	data, err := json.Marshal(map[string]Point{"point": p})
	if err != nil {
		return m, err
	}
	return m.WithSource(vocab.Source{Kind: "hook", Producers: []string{By}, Data: data})
}

// wait keeps start context for id's next step.
func (e *engine) wait(id session.ID, p Point, text string) {
	if text == "" {
		return
	}
	m, err := message(p, text)
	if err != nil {
		slog.Error("hook context was not delivered", "session", id, "point", p, "err", err)
		return
	}
	e.with(id, func(l *live) { l.waiting = append(l.waiting, m) })
}

// created fires SessionStart. It never fails: a hook cannot veto an agent.
func (e *engine) created(_ *cordis.Context, n agent.CreatedNotice) error {
	id := n.Agent.Ref().Session
	e.wait(id, SessionStart, e.fire(e.base, Event{Point: SessionStart, Session: id, Resume: n.Resume}).Context)
	return nil
}

// prompt is the text of the messages in batch this component did not write, and
// whether there are any.
func prompt(batch []vocab.Message) (string, bool) {
	var texts []string
	found := false
	for _, m := range batch {
		if s, ok := m.Source(); m.Role() != vocab.RoleUser || ok && s.Kind == "hook" {
			continue
		}
		found = true
		for _, b := range m.Blocks() {
			if b.Text != nil {
				texts = append(texts, b.Text.Text)
			}
		}
	}
	return strings.Join(texts, "\n"), found
}

// preStep fires UserPromptSubmit for a batch with a prompt and delivers the
// context hooks gave.
func (e *engine) preStep(_ *cordis.Context, req agent.PreStepRequest, next func(agent.PreStepRequest) (agent.PreStepDecision, error)) (agent.PreStepDecision, error) {
	d, err := next(req)
	enter, ok := d.(agent.Enter)
	if err != nil || !ok {
		return d, err
	}
	id := req.Agent.Session
	e.with(id, func(l *live) { l.turn = req.Turn })
	var added []vocab.Message
	if text, ok := prompt(req.Messages); ok {
		a := e.fire(req.Ctx, Event{Point: UserPromptSubmit, Session: id, Turn: req.Turn, Prompt: text})
		switch {
		case a.Decision == Deny:
			return agent.Reject{By: By, Reason: a.Reason}, nil
		case a.Halt:
			// Rejecting ends the turn before a request; a cancel alone would
			// leave the refused prompt in the model's history.
			return agent.Reject{By: By, Reason: a.HaltReason}, nil
		case a.Context != "":
			m, err := message(UserPromptSubmit, a.Context)
			if err != nil {
				return d, err
			}
			added = append(added, m)
		}
	}
	e.with(id, func(l *live) { added, l.waiting = append(l.waiting, added...), nil })
	enter.Messages = append(slices.Clone(enter.Messages), added...)
	return enter, nil
}

// decide fires PreToolUse. The pipeline takes the strictest policy answer, so
// allowing here changes no other one.
func (e *engine) decide(ctx context.Context, c tools.Call) tools.Decision {
	id := c.Agent().Session
	ev := Event{Point: PreToolUse, Session: id, Call: c}
	e.with(id, func(l *live) { ev.Turn = l.turn })
	a := e.fire(ctx, ev)
	e.with(id, func(l *live) {
		if a.Context != "" {
			l.noted[c.ID()] = a.Context
		}
		if a.Decision == Deny || a.Halt {
			l.denied[c.ID()] = true
		}
	})
	if a.Halt {
		e.halt(id)
	}
	switch {
	case a.Decision == Deny:
		return tools.Deny(CodeDenied, a.Reason)
	case a.Halt:
		return tools.Cancel(a.HaltReason)
	case a.Decision == Ask:
		return tools.Ask(a.Reason, "")
	}
	return tools.Allow()
}

// ran reports whether a call that ended with code got as far as its body.
func ran(o tools.Outcome) bool {
	switch o.Code {
	case tools.CodeNotStarted, tools.CodeInvalidArguments, tools.CodeArgumentsTooLarge, tools.CodeDenied,
		tools.CodeAbortedBeforeStart, tools.CodeApprovalRejected, tools.CodeApprovalCancelled,
		tools.CodeApprovalUnavailable, tools.CodeUnknownTool, tools.CodeBusy, tools.CodeLimit:
		return !o.IsError
	}
	return true
}

// shape fires PostToolUse or PostToolUseFailure for a call that ran, and
// delivers the context of its PreToolUse hooks with its result.
func (e *engine) shape(c tools.Call, o tools.Outcome) tools.PostDecision {
	id := c.Agent().Session
	ev := Event{Point: PostToolUse, Session: id, Call: c, Outcome: o}
	if o.IsError {
		ev.Point = PostToolUseFailure
	}
	var note string
	var denied bool
	e.with(id, func(l *live) {
		ev.Turn, note, denied = l.turn, l.noted[c.ID()], l.denied[c.ID()]
		delete(l.noted, c.ID())
		delete(l.denied, c.ID())
	})
	var a Answer
	if !denied && ran(o) {
		a = e.fire(e.base, ev)
	}
	if a.Halt {
		e.halt(id)
	}
	text := []string{note, a.Context}
	if a.Decision == Deny {
		text = append([]string{a.Reason}, text...)
	}
	all := strings.Join(slices.DeleteFunc(text, func(s string) bool { return s == "" }), "\n")
	switch {
	case all == "":
		return tools.Accept()
	case a.Decision == Deny && !o.IsError:
		return tools.Block(all)
	}
	return tools.AppendNotice(all)
}

// stopping fires Stop; a block keeps the turn open at most
// MaxStopContinuations times in a row.
func (e *engine) stopping(_ *cordis.Context, req agent.StopRequest) (agent.StopDecision, error) {
	id := req.Agent.Session
	var stops int
	e.with(id, func(l *live) {
		if l.stopTurn != req.Turn {
			l.stops, l.stopTurn = 0, req.Turn
		}
		stops = l.stops
	})
	a := e.fire(req.Ctx, Event{Point: Stop, Session: id, Turn: req.Turn, StopActive: stops > 0})
	if a.Decision != Deny || a.Halt || stops >= e.MaxStopContinuations {
		if a.Decision == Deny {
			slog.Warn("a Stop hook's block was not applied", "session", id, "turn", req.Turn, "continuations", stops, "halt", a.Halt)
		}
		if a.Decision != Deny {
			e.with(id, func(l *live) { l.stops = 0 })
		}
		return agent.AllowStop{}, nil
	}
	m, err := message(Stop, a.Reason)
	if err != nil {
		return nil, err
	}
	e.with(id, func(l *live) { l.stops++ })
	return agent.KeepOpen{Messages: []vocab.Message{m}, Reason: a.Reason}, nil
}

// committed fires the subagent points off the root's ledger, in the background:
// they only observe, and the listener runs on the session's delivery loop.
func (e *engine) committed(_ *cordis.Context, a session.CommittedArgs) error {
	root := a.Session.ID()
	switch a.Event.Type() {
	case subagent.StartedType.Name():
		p, err := subagent.StartedType.As(a.Event)
		if err != nil {
			return err
		}
		r := &childRun{started: p, ran: make(chan struct{})}
		e.mu.Lock()
		e.runs[p.Run] = r
		e.mu.Unlock()
		e.wg.Go(func() {
			defer close(r.ran)
			a := e.fire(e.base, Event{Point: SubagentStart, Session: root, Started: p})
			if p.Provider == subagent.ProviderLocal {
				e.wait(p.Child, SubagentStart, a.Context)
			}
		})
	case subagent.SettledType.Name():
		p, err := subagent.SettledType.As(a.Event)
		if err != nil {
			return err
		}
		e.mu.Lock()
		r := e.runs[p.Run]
		delete(e.runs, p.Run)
		e.mu.Unlock()
		e.wg.Go(func() {
			ev := Event{Point: SubagentStop, Session: root, Settled: p}
			if r != nil {
				<-r.ran
				ev.Started = r.started
			}
			e.fire(e.base, ev)
		})
	}
	return nil
}

// disposed fires SessionEnd and forgets the session.
func (e *engine) disposed(_ *cordis.Context, n agent.DisposedNotice) error {
	e.fire(e.base, Event{Point: SessionEnd, Session: n.Ref.Session})
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.sessions, n.Ref.Session)
	return nil
}
