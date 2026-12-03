// Package basic is the built-in compaction engine of DH-D-CONTEXT-5 (C103):
// when a step's estimated request crosses its route's threshold it summarises
// the oldest span of the surface once, through one auxiliary model call, and
// commits the summary as one append-only group (context-compaction-skill.md
// §6.2). It implements request.Considerer.
package basic

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/smartpcr/agent-plugin/src/harness/internal/agent"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact/imageoffload"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/compact/prune"
	"github.com/smartpcr/agent-plugin/src/harness/internal/context/request"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/meter"
	"github.com/smartpcr/agent-plugin/src/harness/internal/llm/vocab"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/event"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/surface"
	"github.com/smartpcr/agent-plugin/src/harness/internal/session/views"
	"github.com/smartpcr/agent-plugin/src/harness/internal/util/herr"
)

// Producer is the producer the checkpoint's source names.
const Producer = "compact.basic"

// Instruction is the one message appended to the replayed prefix.
const Instruction = "Summarise the conversation above so that work can continue from the summary alone. " +
	"Keep goals, decisions, file paths, identifiers, open tasks and unresolved errors; drop pleasantries. " +
	"Do not call tools. Answer with the summary only."

// Reply is the settled summariser call.
type Reply struct {
	Text   string
	Digest string
	Usage  *vocab.Usage
}

// Model makes the one summariser call of a compaction on model, the selected
// model of the request's route ("" is its default).
type Model interface {
	Summarize(ctx context.Context, model string, req session.Request) (Reply, error)
}

// Options are the engine's dependencies.
type Options struct {
	Config compact.Config
	// Sessions is the live session of an agent.
	Sessions func(agent.Ref) (session.Session, error)
	// Window is the context window of the selected model (its route and model
	// name) and its reserved output tokens; a window of 0 is unknown and the
	// step is not measured.
	Window func(agent.ModelSelection) (window, output int, err error)
	// Images is how many images a request to the selected model may carry,
	// when its catalogue entry declares that budget; nil or undeclared leaves
	// offloading to the provider's rejection.
	Images func(agent.ModelSelection) (keep int, declared bool)
	Model  Model
	// Efforts are the reasoning-effort levels the summary route's selected model
	// accepts, lowest first; with Config.SummaryEffort unset the summary asks for
	// the first (DH-ADR-CONTEXT-5), so a higher route default never applies. Nil
	// or none leaves the effort to the route.
	Efforts func(route vocab.RouteID, model string) []string
	// Views is the fold registry the compaction.state fold is read from; nil
	// is a private one.
	Views *views.Registry
	// Count estimates one message; nil is meter.EstimateMessage.
	Count func(vocab.Message) int
	// CountHeader estimates the request header; nil is meter.EstimateHeader.
	CountHeader func(surface.RequestHeader) int
}

// Engine is the basic compaction engine.
// Its failure count is not kept in memory: it is the session's compaction.state
// fold, so one session's failures never stop another's compaction and a
// restarted host keeps the backoff.
type Engine struct {
	o     Options
	state views.Handle[compact.State]

	mu   sync.Mutex
	busy map[session.ID]*held
	// repaired is the step each session's Repair last retried, so a step is
	// repaired once.
	repaired map[session.ID]repairedStep
}

// held is one session's compaction lock and the callers holding or waiting.
type held struct {
	mu sync.Mutex
	n  int
}

// lock serialises the engine's work on one session: two compactions of it
// never overlap, whatever goroutine asks (DH-ADR-CONTEXT-4). Other sessions
// are not held up.
func (e *Engine) lock(id session.ID) func() {
	e.mu.Lock()
	h := e.busy[id]
	if h == nil {
		h = &held{}
		e.busy[id] = h
	}
	h.n++
	e.mu.Unlock()
	h.mu.Lock()
	return func() {
		h.mu.Unlock()
		e.mu.Lock()
		if h.n--; h.n == 0 {
			delete(e.busy, id)
		}
		e.mu.Unlock()
	}
}

var (
	_ request.Considerer      = (*Engine)(nil)
	_ request.PendingAdmitter = (*Engine)(nil)
)

// AdmitPending is the hook that records, in the admission group of the step's
// batch, an image/offload of the batch's oldest images beyond the selected
// model's declared image budget (DH-ADR-CONTEXT-6): the admitted messages are
// logged whole and the typed rewrite turns the excess into placeholders before
// the first dispatch. It is nil without a declared budget, where a refusal is
// Repair's.
func (e *Engine) AdmitPending(sel agent.ModelSelection) func([]event.NodeView) ([]event.Draft, error) {
	if e.o.Images == nil {
		return nil
	}
	keep, ok := e.o.Images(sel)
	if !ok {
		return nil
	}
	return func(batch []event.NodeView) ([]event.Draft, error) {
		d, ok, err := imageoffload.Admitted(batch, keep, imageoffload.ReasonBudget)
		if err != nil || !ok {
			return nil, err
		}
		return []event.Draft{d}, nil
	}
}

// unlogged is the messages of pending whose ids are not on h: a kept-open
// turn's batch is inserted before its step, so its images are already on the
// history an offload plans over and must not be reserved a second time.
func unlogged(h event.Nodes, pending []vocab.Message) []vocab.Message {
	if len(pending) == 0 {
		return nil
	}
	ids := make(map[string]bool, len(h))
	for _, n := range h {
		if id := n.Message.ID(); id != "" {
			ids[id] = true
		}
	}
	out := make([]vocab.Message, 0, len(pending))
	for _, m := range pending {
		if id := m.ID(); id == "" || !ids[id] {
			out = append(out, m)
		}
	}
	return out
}

// New is the engine over o.
func New(o Options) (*Engine, error) {
	if err := o.Config.Validate(); err != nil {
		return nil, err
	}
	if o.Sessions == nil || o.Window == nil || o.Model == nil {
		return nil, errors.New("compact/basic: sessions, window and model are required")
	}
	if o.Count == nil {
		o.Count = meter.EstimateMessage
	}
	if o.CountHeader == nil {
		o.CountHeader = meter.EstimateHeader
	}
	if p := o.Config.PruneChars; p != 0 && p < prune.MinBudget {
		return nil, fmt.Errorf("compact/basic: pruneChars %d is below %d", p, prune.MinBudget)
	}
	if o.Views == nil {
		o.Views = views.New()
	}
	h, err := views.Ensure(o.Views, compact.StateView())
	if err != nil {
		return nil, err
	}
	return &Engine{o: o, state: h, busy: map[session.ID]*held{}, repaired: map[session.ID]repairedStep{}}, nil
}

// Consider first offloads the oldest images over the selected model's declared
// image budget, then measures the agent's surface against the threshold of the
// trigger's route. When it is crossed it reduces without a model first, pruning
// oversized tool results, and summarises the planned span once only when the
// request still does not fit. It returns nil with no compaction logged when the
// surface is under the threshold, nothing can be reduced, auto compaction is
// off, or the route failed too often and the history has not shrunk since.
func (e *Engine) Consider(ctx context.Context, a agent.Ref, t request.Trigger) (*request.Result, error) {
	route := t.Selection.Route
	sess, err := e.o.Sessions(a)
	if err != nil {
		return nil, err
	}
	defer e.lock(sess.ID())()
	st, err := e.recover(ctx, sess)
	if err != nil {
		return nil, err
	}
	if e.o.Images != nil {
		// Planned before dispatch (DH-ADR-CONTEXT-6): the request never
		// carries more images than the model's entry declares. The step's
		// pending batch enters the history after this check and its images
		// are the newest, so they are reserved first and history keeps the
		// rest; AdmitPending offloads the batch's own excess in its group.
		// A kept-open batch is already logged, so the history scan counts it.
		if keep, ok := e.o.Images(t.Selection); ok {
			h, err := imageoffload.View(sess.History())
			if err != nil {
				return nil, err
			}
			keep = max(keep-imageoffload.Count(unlogged(h, t.Pending)), 0)
			if _, err := imageoffload.Session(ctx, sess, keep, imageoffload.ReasonBudget); err != nil {
				return nil, err
			}
		}
	}
	if t.Kind == request.TriggerPressure && !e.o.Config.Auto {
		return nil, nil
	}
	w, o, err := e.o.Window(t.Selection)
	if err != nil {
		return nil, err
	}
	if w <= 0 {
		// A route without a known window (one the catalogue does not list)
		// is never measured.
		return nil, nil
	}
	nodes, pressure, err := e.measure(sess)
	if err != nil {
		return nil, err
	}
	threshold := e.o.Config.Threshold(w, o)
	forced := t.Kind == request.TriggerManual || t.Kind == request.TriggerOverflow
	if pressure < threshold && !forced {
		return nil, nil
	}
	if t.Kind == request.TriggerPressure && st.Backoff(route, pressure, e.o.Config.MaxConsecutiveFailures) {
		return nil, nil
	}
	prunable := e.prunable(nodes)
	if !prunable && compact.PlanSpan(nodes, e.o.Config.Retain(w, o)).Empty() {
		return nil, nil
	}
	id := fmt.Sprintf("compaction-%d", sess.Len())
	if _, err := sess.Append(ctx, must(compact.StartType.Draft(compact.Start{
		ID: id, Trigger: string(t.Kind), Turn: t.Turn, Step: t.Step, Route: route, Pressure: pressure, Threshold: threshold,
	}))); err != nil {
		return nil, err
	}
	res, err := e.reduce(ctx, sess, id, t.Selection, nodes, budget{w: w, o: o, threshold: threshold, pressure: pressure, prune: prunable, manual: t.Kind == request.TriggerManual})
	var done *committed
	if errors.As(err, &done) {
		// The compaction's end is stored; only its flush failed.
		return nil, err
	}
	if err != nil {
		outcome := compact.OutcomeFailed
		switch {
		case ctx.Err() != nil:
			outcome = compact.OutcomeCancelled
		case herr.Has(err, compact.CodeChanged):
			outcome = compact.OutcomeChanged
		}
		// The end is appended detached from ctx so that a cancelled turn still
		// closes the compaction it opened. A close that cannot be stored is
		// returned with the failure: the bracket stays open, and the next
		// Consider closes it as interrupted.
		if _, aerr := sess.Append(context.WithoutCancel(ctx), must(compact.EndType.Draft(compact.End{ID: id, Outcome: outcome, Failure: err.Error()}))); aerr != nil {
			return nil, errors.Join(err, fmt.Errorf("compact: closing %s: %w", id, aerr))
		}
		return nil, err
	}
	return res, nil
}

// recover reads the session's compaction.state and closes a bracket a host
// that died inside a compaction left open as interrupted (§7): the first
// Consider on a resumed session, before any step's request is built, so the
// surface is the one before the lost call. Under the engine's lock no live
// compaction of the session can be the open one.
func (e *Engine) recover(ctx context.Context, sess session.Session) (compact.State, error) {
	snap, err := e.o.Views.Read(ctx, sess, compact.StateKey)
	if err != nil {
		return compact.State{}, err
	}
	st, err := e.state.Get(snap)
	if err != nil || st.Open == "" {
		return st, err
	}
	if _, err := sess.Append(ctx, must(compact.EndType.Draft(compact.End{
		ID: st.Open, Outcome: compact.OutcomeInterrupted, Failure: "the host stopped inside the compaction",
	}))); err != nil {
		return compact.State{}, err
	}
	st.Open, st.OpenRoute, st.OpenPressure = "", "", 0
	return st, nil
}

// budget is what Consider measured: the window w, the reserved output o, the
// threshold, the pressure, whether a tool result is over the prune limit, and
// whether a /compact asked, which a prune alone never satisfies. An overflow
// qualifies regardless of pressure, but a prune that brings it under the
// threshold is enough: the retry then needs no summariser.
type budget struct {
	w, o, threshold, pressure int
	prune, manual             bool
}

// prunable reports whether a tool result on the surface is longer than the
// prune limit: the pure plan of step 2.
func (e *Engine) prunable(nodes []compact.Node) bool {
	if e.o.Config.PruneChars == 0 {
		return false
	}
	for _, n := range nodes {
		if n.Message.Role() == vocab.RoleTool && prune.Measure(n.Message.Blocks()) > e.o.Config.PruneChars {
			return true
		}
	}
	return false
}

// reduce is the compaction after compaction/start: the model-free prune, then,
// when the request still does not fit, the summary of the span planned on the
// pruned surface. A prune that is enough, or after which nothing is left to
// summarise, closes the compaction as reduced with no model call.
func (e *Engine) reduce(ctx context.Context, sess session.Session, id string, sel agent.ModelSelection, nodes []compact.Node, b budget) (*request.Result, error) {
	if b.prune {
		if _, err := prune.Session(ctx, sess, e.o.Config.PruneChars); err != nil {
			return nil, err
		}
		after, now, err := e.measure(sess)
		if err != nil {
			return nil, err
		}
		if (now < b.threshold && !b.manual) || compact.PlanSpan(after, e.o.Config.Retain(b.w, b.o)).Empty() {
			if _, err := sess.Append(ctx, must(compact.EndType.Draft(compact.End{ID: id, Outcome: compact.OutcomeReduced}))); err != nil {
				return nil, err
			}
			if err := flush(ctx, sess, id); err != nil {
				return nil, err
			}
			return &request.Result{ID: id, Freed: b.pressure - now, Outcome: compact.OutcomeReduced}, nil
		}
		nodes = after
	}
	plan := compact.PlanSpan(nodes, e.o.Config.Retain(b.w, b.o))
	return e.run(ctx, sess, id, sel, nodes[plan.Start:plan.End])
}

func (e *Engine) measure(sess session.Session) ([]compact.Node, int, error) {
	h := sess.History()
	nodes := make([]compact.Node, h.Len())
	total := 0
	if hdr, ok := sess.RequestHeader(); ok {
		total += e.o.CountHeader(hdr)
	}
	for i := range h.Len() {
		n := h.At(i)
		m, err := n.Message()
		if err != nil {
			return nil, 0, err
		}
		nodes[i] = compact.Node{Seq: n.Seq(), Message: m, Tokens: e.o.Count(m)}
		total += nodes[i].Tokens
	}
	return nodes, total, nil
}

// run is the transaction after compaction/start: the logged and flushed
// request, the one model call, its attempt record, the validation and the
// committed group, on the selected model sel.
func (e *Engine) run(ctx context.Context, sess session.Session, id string, sel agent.ModelSelection, span []compact.Node) (*request.Result, error) {
	route := sel.Route
	seqs := make([]event.Seq, len(span))
	freed := 0
	for i, n := range span {
		seqs[i] = n.Seq
		freed += n.Tokens
	}
	effort := e.o.Config.SummaryEffort
	if effort == "" && e.o.Efforts != nil {
		if l := e.o.Efforts(route, sel.Model); len(l) > 0 {
			effort = l[0]
		}
	}
	rc, err := sess.Append(ctx, must(compact.RequestType.Draft(compact.Request{
		ID: id, Route: route, Model: sel.Model, Instruction: Instruction, Span: seqs, Effort: effort, MaxOutputTokens: e.o.Config.SummaryMaxTokens,
	})))
	if err != nil {
		return nil, err
	}
	if _, err := sess.Flush(ctx); err != nil {
		return nil, err
	}
	req, err := sess.RequestFrom(rc.Seq)
	if err != nil {
		return nil, err
	}
	reply, callErr := e.o.Model.Summarize(ctx, sel.Model, req)
	text := strings.TrimSpace(reply.Text)
	att := compact.Attempt{ID: id, RequestSeq: rc.Seq, Outcome: compact.OutcomeSucceeded, RequestDigest: reply.Digest, Usage: reply.Usage}
	if callErr == nil && text == "" {
		callErr = herr.New(compact.CodeSummaryFailed, "compact: the summariser returned no text")
	}
	if callErr != nil {
		att.Outcome, att.Failure = compact.OutcomeFailed, callErr.Error()
	}
	if _, err := sess.Append(context.WithoutCancel(ctx), must(compact.AttemptType.Draft(att))); err != nil {
		return nil, errors.Join(callErr, err)
	}
	if callErr != nil {
		return nil, callErr
	}
	if err := unchanged(sess.History(), span); err != nil {
		return nil, err
	}
	body := text + compact.Footer(id, len(span))
	cp, err := vocab.RestoreMessage(id+"-checkpoint", vocab.RoleUser, &vocab.Source{Kind: compact.CheckpointKind, Producers: []string{Producer}, Data: []byte(fmt.Sprintf(`{"id":%q}`, id))}, vocab.TextBlock(body))
	if err != nil {
		return nil, err
	}
	tokens := e.o.Count(cp)
	if tokens >= freed {
		return nil, herr.Newf(compact.CodeSummaryFailed, "compact: the summary (%d tokens) is not smaller than its span (%d)", tokens, freed)
	}
	sum, err := compact.SummaryType.Draft(compact.Summary{ID: id, Text: text, Shadowed: seqs, Tokens: tokens, Freed: freed - tokens, Route: route})
	if err != nil {
		return nil, err
	}
	msg, err := event.UserMessage.Draft(event.Replace(seqs[0], seqs[len(seqs)-1]), event.UserMessagePayload{Message: cp}, seqs...)
	if err != nil {
		return nil, err
	}
	end := must(compact.EndType.Draft(compact.End{ID: id, Outcome: compact.OutcomeSummarized}))
	rcs, err := sess.AppendGroup(ctx, []event.Draft{sum, msg, end})
	if err != nil {
		return nil, err
	}
	if err := flush(ctx, sess, id); err != nil {
		return nil, err
	}
	return &request.Result{ID: id, Summary: rcs[0].Seq, Checkpoint: rcs[1].Seq, Shadowed: seqs, Freed: freed - tokens, Outcome: compact.OutcomeSummarized}, nil
}

// committed is the failure to make durable a compaction whose end is already
// appended: the bracket is closed, so Consider appends no second end, and the
// caller (a /compact, a step) learns that the result is not yet on disk.
type committed struct {
	id  string
	err error // compact/persistence around the flush's own error
}

func (c *committed) Error() string { return c.err.Error() }

func (c *committed) Unwrap() error { return c.err }

// flush is the barrier after a compaction's closing append ("commit as one
// group, then flush"): success is reported only once the group is durable.
func flush(ctx context.Context, sess session.Session, id string) error {
	if _, err := sess.Flush(ctx); err != nil {
		return &committed{id: id, err: herr.Wrap(compact.CodePersistence, err, fmt.Sprintf("%s is stored but not flushed", id))}
	}
	return nil
}

// unchanged checks that the span's nodes are still the surface's, in order,
// at the revisions summarised.
func unchanged(h surface.History, span []compact.Node) error {
	cur := h.Seqs()
	i := slices.Index(cur, span[0].Seq)
	if i < 0 || i+len(span) > len(cur) {
		return herr.New(compact.CodeChanged, "compact: the summarised span left the surface")
	}
	for j, n := range span {
		if cur[i+j] != n.Seq {
			return herr.New(compact.CodeChanged, "compact: the summarised span changed")
		}
	}
	return nil
}

// must panics on a draft error of a payload this package built: those
// validators cannot fail on what it passes.
func must(d event.Draft, err error) event.Draft {
	if err != nil {
		panic(err)
	}
	return d
}

// errOnce ends Complete after its first attempt: a summary has one attempt.
var errOnce = errors.New("compact/basic: one attempt per summary")

type runtimeModel struct{ rt *llm.Runtime }

// RuntimeModel is the Model over the llm runtime.
func RuntimeModel(rt *llm.Runtime) Model { return runtimeModel{rt: rt} }

func (m runtimeModel) Summarize(ctx context.Context, model string, req session.Request) (Reply, error) {
	var rec *llm.Attempt
	_, err := m.rt.CompleteModel(ctx, model, req, llm.AttemptSinkFunc(func(a llm.Attempt) error {
		rec = &a
		if !a.Succeeded() {
			return errOnce
		}
		return nil
	}))
	if rec == nil {
		if err == nil {
			err = errors.New("compact/basic: the summariser made no attempt")
		}
		return Reply{}, err
	}
	r := Reply{Digest: rec.RequestDigest, Usage: rec.Usage}
	if !rec.Succeeded() {
		msg := string(rec.Finish.Reason)
		if rec.Finish.Failure != nil {
			msg = fmt.Sprint(rec.Finish.Failure)
		}
		return r, herr.Newf(compact.CodeSummaryFailed, "compact: the summariser failed: %s", msg)
	}
	for _, b := range rec.Message.Blocks() {
		if b.Text != nil {
			r.Text += b.Text.Text
		}
	}
	return r, nil
}
