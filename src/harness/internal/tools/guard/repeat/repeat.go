// Package repeat is tools.repeat-guard (DH-D-TOOLS-7, DH-ADR-TOOLS-9): it counts
// a session's chain of identical model tool calls, injects a reminder into the
// result of the call that reaches a threshold, may deny a call at a count, and,
// once a chain reaches the stop count, refuses every further call of the turn
// uncounted (the same or another) and ends the turn with "loop-detected" before
// the next step. An enforcing guard (blockAt or stopAt set) that cannot read or
// record the chain refuses the call, and stops the turn, with "repeat-guard
// unavailable" rather than let it run uncounted.
//
// The chain is the tools.repeat fold over tool/repeat, a durable log-only event
// the guard appends for each counted call, so it survives a reopen. A user
// message (a human message, a steering message, or the replacement a compaction
// writes) resets it. Nested calls (a parent call) and calls that are not the
// model's are not counted and do not reset the chain; nor are excluded names.
package repeat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"sync"

	"github.com/smartpcr/agent-plugin/src/go/cordis"
	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/tools"
)

// FoldKey is the key of the chain fold.
const FoldKey = "tools.repeat"

// By is the Reject.By of a turn the guard stops.
const By = "tools.repeat-guard"

// LoopDetected prefixes the reason of a stopped turn and of a denied call.
const LoopDetected = "loop-detected"

// Unavailable prefixes the reason of a call denied, or a turn stopped, because
// an enforcing guard could not read or record the chain.
const Unavailable = "repeat-guard unavailable"

// RepeatPayload is tool/repeat: one counted call.
type RepeatPayload struct {
	CallID string `json:"call_id"`
	Tool   string `json:"tool"`
	// Key is the hex SHA-256 of the tool name and its canonical arguments.
	Key string `json:"key"`
	// Preview is the canonical arguments, cut at Config.ArgumentsPreviewChars.
	Preview string `json:"preview,omitempty"`
}

// RepeatType is the durable, log-only event of one counted call.
var RepeatType = event.MustDefine(event.Default(), event.Spec[RepeatPayload]{Name: "tool/repeat", Version: 1,
	Validate: func(p RepeatPayload) error {
		if p.CallID == "" || p.Tool == "" || p.Key == "" {
			return fmt.Errorf("tool/repeat: call_id, tool and key are required")
		}
		return nil
	}})

// Chain is the fold's state: the last counted call and how many identical calls
// end the log, and the longest chain since the last user message (its Peak
// count and tool), so a stop reached once holds until a user message even when
// a different call follows it.
type Chain struct {
	Key      string `json:"key,omitempty"`
	Tool     string `json:"tool,omitempty"`
	Preview  string `json:"preview,omitempty"`
	Count    int    `json:"count,omitempty"`
	Peak     int    `json:"peak,omitempty"`
	PeakTool string `json:"peak_tool,omitempty"`
}

// FoldView is the tools.repeat fold.
func FoldView() views.Definition[Chain] {
	return views.Definition[Chain]{
		Key: FoldKey, Version: 2, Stored: true,
		Types: []string{RepeatType.Name(), event.UserMessage.Name()},
		Init:  func(session.Header) Chain { return Chain{} },
		Apply: func(c Chain, ev event.Event) (Chain, bool) {
			p, err := RepeatType.As(ev)
			if err != nil {
				return Chain{}, c.Count != 0
			}
			if p.Key == c.Key {
				c.Count++
			} else {
				c.Key, c.Tool, c.Preview, c.Count = p.Key, p.Tool, p.Preview, 1
			}
			if c.Count > c.Peak {
				c.Peak, c.PeakTool = c.Count, c.Tool
			}
			return c, true
		},
	}
}

// Config configures the guard (tools.md §4, tools.repeat-guard).
type Config struct {
	// Thresholds are the counts that inject a reminder; nil is [3, 5, 8].
	Thresholds []int `json:"thresholds,omitempty"`
	// RepeatEvery reminds every that many calls after the last threshold; nil
	// is 5 and 0 is off.
	RepeatEvery *int `json:"repeatEvery,omitempty"`
	// BlockAt denies the call that reaches it; 0 is off.
	BlockAt int `json:"blockAt,omitempty"`
	// StopAt ends the turn blocked ("loop-detected") before the next step once
	// the chain reaches it; 0 is off.
	StopAt int `json:"stopAt,omitempty"`
	// Include and Exclude are tool-name globs (path.Match); an empty Include is
	// every name. A name they leave out is neither counted nor resets the chain.
	Include []string `json:"include,omitempty"`
	Exclude []string `json:"exclude,omitempty"`
	// ArgumentsPreviewChars bounds the argument preview of a reminder; 0 is 500.
	ArgumentsPreviewChars int `json:"argumentsPreviewChars,omitempty"`
}

func (c Config) resolved() (Config, error) {
	if c.Thresholds == nil {
		c.Thresholds = []int{3, 5, 8}
	}
	if c.RepeatEvery == nil {
		five := 5
		c.RepeatEvery = &five
	}
	if c.ArgumentsPreviewChars == 0 {
		c.ArgumentsPreviewChars = 500
	}
	c.Thresholds = slices.Clone(c.Thresholds)
	slices.Sort(c.Thresholds)
	for i, t := range c.Thresholds {
		if t < 2 || (i > 0 && t == c.Thresholds[i-1]) {
			return c, fmt.Errorf("repeat-guard: thresholds %v must be distinct counts of at least 2", c.Thresholds)
		}
	}
	switch {
	case *c.RepeatEvery < 0 || c.ArgumentsPreviewChars < 0:
		return c, fmt.Errorf("repeat-guard: repeatEvery and argumentsPreviewChars must not be negative")
	case c.BlockAt == 1 || c.BlockAt < 0 || c.StopAt == 1 || c.StopAt < 0:
		return c, fmt.Errorf("repeat-guard: blockAt and stopAt must be 0 (off) or at least 2")
	}
	for _, g := range append(slices.Clone(c.Include), c.Exclude...) {
		if _, err := path.Match(g, ""); err != nil {
			return c, fmt.Errorf("repeat-guard: glob %q: %w", g, err)
		}
	}
	return c, nil
}

// Sessions finds the live session of a call; session.Service is one.
type Sessions interface {
	Get(id session.ID) (session.Session, bool)
}

// Guard is the service.
type Guard struct {
	cfg      Config
	reg      *views.Registry
	h        views.Handle[Chain]
	sessions Sessions
	// locksMu guards locks, the per-session locks that serialise the guard's
	// read, check and append of one session's chain; sessions do not contend.
	locksMu sync.Mutex
	locks   map[session.ID]*sessionLock
	// pending carries a counted call's chain from the guard to its shaper.
	pending sync.Map
}

// New validates cfg and registers the fold on reg.
func New(reg *views.Registry, sessions Sessions, cfg Config) (*Guard, error) {
	cfg, err := cfg.resolved()
	if err != nil {
		return nil, err
	}
	h, err := views.Ensure(reg, FoldView())
	if err != nil {
		return nil, err
	}
	return &Guard{cfg: cfg, reg: reg, h: h, sessions: sessions, locks: map[session.ID]*sessionLock{}}, nil
}

// sessionLock is one session's lock and the number of calls holding or
// waiting for it; the entry is dropped when that number reaches zero.
type sessionLock struct {
	mu   sync.Mutex
	refs int
}

// lock takes the lock of session id and returns its release.
func (g *Guard) lock(id session.ID) func() {
	g.locksMu.Lock()
	l := g.locks[id]
	if l == nil {
		l = &sessionLock{}
		g.locks[id] = l
	}
	l.refs++
	g.locksMu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		g.locksMu.Lock()
		if l.refs--; l.refs == 0 {
			delete(g.locks, id)
		}
		g.locksMu.Unlock()
	}
}

// Mount registers the guard and the shaper on svc and the PreStep listener, all
// effects of ctx.
func (g *Guard) Mount(ctx *cordis.Context, svc tools.Service) error {
	if _, err := svc.Guard(ctx, By, g.guard); err != nil {
		return err
	}
	if _, err := svc.Shape(ctx, By, g.shape); err != nil {
		return err
	}
	_, err := agent.PreStep.On(ctx, g.preStep)
	return err
}

// Chain is the chain of the live session id.
func (g *Guard) Chain(ctx context.Context, id session.ID) (Chain, error) {
	sess, ok := g.sessions.Get(id)
	if !ok {
		return Chain{}, fmt.Errorf("repeat-guard: session %s is not live", id)
	}
	snap, err := g.reg.Read(ctx, sess, FoldKey)
	if err != nil {
		return Chain{}, err
	}
	return g.h.Get(snap)
}

func (g *Guard) counted(name string) bool {
	match := func(globs []string) bool {
		return slices.ContainsFunc(globs, func(p string) bool { ok, _ := path.Match(p, name); return ok })
	}
	return (len(g.cfg.Include) == 0 || match(g.cfg.Include)) && !match(g.cfg.Exclude)
}

func pendingKey(c tools.Call) string { return string(c.Agent().Session) + "\x00" + c.ID() }

func (g *Guard) guard(ctx context.Context, c tools.Call) *tools.Denial {
	if c.Origin() != tools.OriginModel || c.Parent() != "" || !g.counted(c.Name()) {
		return nil
	}
	sess, ok := g.sessions.Get(c.Agent().Session)
	if !ok {
		return g.unavailable(c, fmt.Errorf("session %s is not live", c.Agent().Session))
	}
	args := canonical(c.Arguments())
	sum := sha256.Sum256([]byte(c.Name() + "\x00" + args))
	p := RepeatPayload{CallID: c.ID(), Tool: c.Name(), Key: hex.EncodeToString(sum[:]), Preview: cut(args, g.cfg.ArgumentsPreviewChars)}
	// The calls of one batch are admitted one at a time, so each sees the
	// chain its predecessors left; only calls of the same session wait.
	defer g.lock(sess.ID())()
	ch, err := g.Chain(ctx, sess.ID())
	if err != nil {
		return g.unavailable(c, err)
	}
	if g.stopped(ch) {
		// A chain reached the stop count: every later call of the turn, the
		// same or another, is refused uncounted and the turn ends before the
		// next step.
		return &tools.Denial{Code: tools.CodeDenied, Reason: fmt.Sprintf("%s: %s was called %d times in a row with the same arguments; the turn stops", LoopDetected, ch.PeakTool, ch.Peak)}
	}
	d, err := RepeatType.Draft(p)
	if err == nil {
		_, err = sess.Append(ctx, d)
	}
	if err == nil {
		ch, err = g.Chain(ctx, sess.ID())
	}
	if err != nil {
		return g.unavailable(c, err)
	}
	g.pending.Store(pendingKey(c), ch)
	if g.cfg.BlockAt > 0 && ch.Count >= g.cfg.BlockAt {
		return &tools.Denial{Code: tools.CodeDenied, Reason: fmt.Sprintf("%s: %s was called %d times in a row with the same arguments", LoopDetected, ch.Tool, ch.Count)}
	}
	return nil
}

// enforcing is whether the guard denies calls or stops turns.
func (g *Guard) enforcing() bool { return g.cfg.StopAt > 0 || g.cfg.BlockAt > 0 }

// stopped is whether ch reached the stop count since the last user message.
func (g *Guard) stopped(ch Chain) bool { return g.cfg.StopAt > 0 && ch.Peak >= g.cfg.StopAt }

// unavailable is the guard's answer to a call it cannot count: a guard that
// only reminds lets it go on uncounted; one that denies or stops refuses it,
// since it can no longer tell whether the call is a loop it must stop.
// unavailable is the guard's answer when it cannot count call c: an enforcing
// guard refuses the call; a reminder-only guard lets it run and its shaper
// tells the model, in the logged result, that the call went uncounted.
func (g *Guard) unavailable(c tools.Call, err error) *tools.Denial {
	if !g.enforcing() {
		g.pending.Store(pendingKey(c), err)
		return nil
	}
	return &tools.Denial{Code: tools.CodeDenied, Reason: Unavailable + ": " + err.Error()}
}

func (g *Guard) shape(c tools.Call, _ tools.Outcome) tools.PostDecision {
	v, ok := g.pending.LoadAndDelete(pendingKey(c))
	if !ok {
		return tools.Accept()
	}
	if err, ok := v.(error); ok {
		return tools.AppendNotice(fmt.Sprintf("<system-reminder>%s: this call was not counted for loop detection (%v).</system-reminder>", Unavailable, err))
	}
	ch, ok := v.(Chain)
	if !ok {
		return tools.Accept()
	}
	r := g.Reminder(ch)
	if r == "" {
		return tools.Accept()
	}
	return tools.AppendNotice(r)
}

// Reminder is the text injected into the result of the call that brought the
// chain to ch.Count; "" when the count is not a reminder count.
func (g *Guard) Reminder(ch Chain) string {
	th := g.cfg.Thresholds
	switch {
	case len(th) == 0 || ch.Count < th[0]:
		return ""
	case ch.Count == th[0]:
		return fmt.Sprintf("<system-reminder>This is the same tool call as the previous %d. If it is not making progress, try a different approach.</system-reminder>", ch.Count-1)
	}
	last, every := th[len(th)-1], *g.cfg.RepeatEvery
	if !slices.Contains(th, ch.Count) && (ch.Count < last || every == 0 || (ch.Count-last)%every != 0) {
		return ""
	}
	return fmt.Sprintf("<system-reminder>You have called %s %d times in a row with the same arguments (%s) and it is not making progress. Stop repeating it: change the arguments, use another tool, or answer with what you have.</system-reminder>", ch.Tool, ch.Count, ch.Preview)
}

func (g *Guard) preStep(_ *cordis.Context, req agent.PreStepRequest, next func(agent.PreStepRequest) (agent.PreStepDecision, error)) (agent.PreStepDecision, error) {
	if g.cfg.StopAt > 0 {
		ctx := req.Ctx
		if ctx == nil {
			ctx = context.Background()
		}
		ch, err := g.Chain(ctx, req.Agent.Session)
		if err != nil {
			// A guard that cannot read the chain cannot tell a loop: the turn
			// stops rather than run unguarded.
			return agent.Reject{By: By, Reason: Unavailable + ": " + err.Error()}, nil
		}
		if g.stopped(ch) {
			return agent.Reject{By: By, Reason: fmt.Sprintf("%s: %s was called %d times in a row with the same arguments", LoopDetected, ch.PeakTool, ch.Peak)}, nil
		}
	}
	return next(req)
}

// canonical is the arguments as JSON with sorted keys; arguments that do not
// decode are compared as they are.
func canonical(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return string(raw)
	}
	return string(b)
}

func cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
